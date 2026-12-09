package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Defaults of FleetConfig.
const (
	DefaultReadyTimeout = 5 * time.Minute
	DefaultSilence      = 15 * time.Second
	DefaultStartDelay   = 3 * time.Second
	DefaultPoll         = time.Second
)

// ErrDetached is returned by Wait when the controller walked away from the
// run with Detach.
var ErrDetached = errors.New("the controller detached from the run, which goes on")

// lateStart is how late a worker may be started to catch up with workers
// that already run, when a controller restarted halfway through starting.
const lateStart = 5 * time.Second

// FleetConfig is the controller's settings.
type FleetConfig struct {
	// ReadyTimeout is how long to wait for every worker to be reachable and
	// ready.
	ReadyTimeout time.Duration
	// Silence is how long a running worker may be unreachable before the
	// run fails.
	Silence time.Duration
	// StartDelay is how far ahead the shared start is set, so every worker
	// has the message before the moment comes.
	StartDelay time.Duration
	// Poll is how often workers are asked for their status.
	Poll time.Duration
	// Logf, if set, receives progress lines.
	Logf func(format string, args ...any)

	now func() time.Time
}

func (c *FleetConfig) defaults() {
	if c.ReadyTimeout <= 0 {
		c.ReadyTimeout = DefaultReadyTimeout
	}
	if c.Silence <= 0 {
		c.Silence = DefaultSilence
	}
	if c.StartDelay <= 0 {
		c.StartDelay = DefaultStartDelay
	}
	if c.Poll <= 0 {
		c.Poll = DefaultPoll
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.now == nil {
		c.now = time.Now
	}
}

type member struct {
	client *Client
	addr   string

	boot     string        // the worker process this controller has seen
	offset   time.Duration // the worker's clock minus this one's
	last     Status
	seen     bool
	lastOK   time.Time
	final    json.RawMessage
	finalErr string
	fetched  bool
}

// awaitingStart is a worker that is ready and has not been given a start.
func (m *member) awaitingStart() bool {
	return m.last.Phase == PhaseReady && m.last.StartAt.IsZero()
}

// Fleet is one controller's view of N workers. It holds nothing a worker
// does not also hold, so a new Fleet over the same workers picks up where
// the last one left off.
type Fleet struct {
	cfg     FleetConfig
	members []*member

	mu        sync.Mutex
	startedAt time.Time // in this process's clock
	failure   error
	stopSent  bool
	stopAt    time.Time
	detached  bool
}

// NewFleet returns a controller for the workers at addrs.
func NewFleet(addrs []string, token string, cfg FleetConfig) (*Fleet, error) {
	cfg.defaults()
	if len(addrs) == 0 {
		return nil, errors.New("no workers")
	}
	f := &Fleet{cfg: cfg}
	seen := map[string]bool{}
	for _, a := range addrs {
		c, err := NewClient(a, token)
		if err != nil {
			return nil, err
		}
		if seen[c.Addr()] {
			return nil, fmt.Errorf("worker %s is listed twice", c.Addr())
		}
		seen[c.Addr()] = true
		f.members = append(f.members, &member{client: c, addr: c.Addr()})
	}
	return f, nil
}

// Count is the number of workers.
func (f *Fleet) Count() int { return len(f.members) }

// StartedAt is when the run started, in this process's clock. It is zero
// before the run starts.
func (f *Fleet) StartedAt() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startedAt
}

// Plan is the executor name and planned length the workers reported.
func (f *Fleet) Plan() (executor string, planned time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.members {
		if m.seen {
			return m.last.Executor, m.last.Planned
		}
	}
	return "", 0
}

// Failure is why the run failed, or nil.
func (f *Fleet) Failure() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failure
}

// poll asks every worker for its status at once and records the answers.
// A worker that cannot be reached keeps its last answer.
func (f *Fleet) poll(ctx context.Context) {
	var wg sync.WaitGroup
	for _, m := range f.members {
		wg.Add(1)
		go func(m *member) {
			defer wg.Done()
			before := f.cfg.now()
			st, err := m.client.Status(ctx)
			after := f.cfg.now()
			if err != nil {
				return
			}
			var final json.RawMessage
			var finalErr string
			var fetched bool
			f.mu.Lock()
			need := st.Phase.Terminal() && !m.fetched
			f.mu.Unlock()
			if need {
				rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				resp, ready, rerr := m.client.Report(rctx)
				cancel()
				if rerr == nil && ready {
					final, finalErr, fetched = resp.Result, resp.Error, true
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			m.last, m.seen, m.lastOK = st, true, after
			// The worker answered somewhere between before and after, so
			// the middle is the best guess of when its clock was read.
			m.offset = st.Now.Sub(before.Add(after.Sub(before) / 2))
			if fetched {
				m.final, m.finalErr, m.fetched = final, finalErr, true
			}
		}(m)
	}
	wg.Wait()
}

// Prepare waits until every worker is reachable and consistent, and learns
// where the run stands. Workers that are all ready are a fresh run. Workers
// already running are a run an earlier controller started, and Start then
// only finishes the job.
func (f *Fleet) Prepare(ctx context.Context) error {
	deadline := f.cfg.now().Add(f.cfg.ReadyTimeout)
	lastLog := time.Time{}
	for {
		f.poll(ctx)
		if err := f.check(); err != nil {
			return err
		}
		waiting := f.notReady()
		if len(waiting) == 0 {
			break
		}
		if f.cfg.now().After(deadline) {
			return fmt.Errorf("not every worker was ready within %s: %s", f.cfg.ReadyTimeout, strings.Join(waiting, "; "))
		}
		if f.cfg.now().Sub(lastLog) > 5*time.Second {
			f.cfg.Logf("waiting for %d of %d workers: %s", len(waiting), len(f.members), strings.Join(waiting, "; "))
			lastLog = f.cfg.now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.cfg.Poll):
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var earliest time.Time
	for _, m := range f.members {
		m.boot = m.last.Boot
		if !m.last.StartAt.IsZero() {
			at := m.last.StartAt.Add(-m.offset)
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
		}
		if m.last.Phase == PhaseFailed {
			return fmt.Errorf("worker %s failed: %s", m.addr, m.last.Error)
		}
	}
	f.startedAt = earliest
	if !earliest.IsZero() {
		f.cfg.Logf("found a run already started at %s: resuming", earliest.Format(time.RFC3339))
	}
	return nil
}

// notReady lists the workers that are not reachable or still setting up.
func (f *Fleet) notReady() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.members {
		switch {
		case !m.seen:
			out = append(out, m.addr+" not reachable")
		case m.last.Phase == PhaseWaiting:
			out = append(out, m.addr+" still starting")
		}
	}
	return out
}

// check verifies that the workers that answered are parts of the same test:
// the same fingerprint, the count the controller was given, and each segment
// once.
func (f *Fleet) check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var first *member
	idx := map[int]string{}
	for _, m := range f.members {
		if !m.seen {
			continue
		}
		if first == nil {
			first = m
		}
		if m.last.Count != len(f.members) {
			return fmt.Errorf("worker %s is segment %d of %d, but the controller was given %d workers", m.addr, m.last.Index, m.last.Count, len(f.members))
		}
		if m.last.Fingerprint != first.last.Fingerprint {
			return fmt.Errorf("worker %s runs a different test from worker %s: every worker needs the same scenario, data files, target and load shape", m.addr, first.addr)
		}
		if m.last.Version != first.last.Version {
			return fmt.Errorf("worker %s runs VegaLoad %s but worker %s runs %s", m.addr, m.last.Version, first.addr, first.last.Version)
		}
		if other, dup := idx[m.last.Index]; dup {
			return fmt.Errorf("workers %s and %s are both segment %d of %d", other, m.addr, m.last.Index, m.last.Count)
		}
		idx[m.last.Index] = m.addr
	}
	return nil
}

// Start tells every ready worker to begin at the same moment, and returns
// once each has accepted. It is safe to call after a restart: workers that
// already started keep their time, and the rest are started to match it.
func (f *Fleet) Start(ctx context.Context) error {
	f.mu.Lock()
	at := f.startedAt
	f.mu.Unlock()
	if at.IsZero() {
		at = f.cfg.now().Add(f.cfg.StartDelay)
	} else if f.cfg.now().Sub(at) > lateStart {
		for _, m := range f.members {
			if m.awaitingStart() {
				err := fmt.Errorf("an earlier run started at %s, but worker %s never did: too late to start it evenly", at.Format(time.RFC3339), m.addr)
				f.Fail(err)
				return err
			}
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, len(f.members))
	for i, m := range f.members {
		f.mu.Lock()
		ready := m.awaitingStart()
		off := m.offset
		f.mu.Unlock()
		if !ready {
			continue
		}
		wg.Add(1)
		go func(i int, m *member, off time.Duration) {
			defer wg.Done()
			// Retry until the moment is near: a blip must not cost the run.
			for {
				got, err := m.client.Start(ctx, at.Add(off))
				if err == nil {
					f.mu.Lock()
					m.last.StartAt = got
					f.mu.Unlock()
					return
				}
				if Refused(err) || f.cfg.now().After(at.Add(-500*time.Millisecond)) || ctx.Err() != nil {
					errs[i] = fmt.Errorf("worker %s did not accept the start: %w", m.addr, err)
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
		}(i, m, off)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			f.Fail(err)
			return err
		}
	}
	f.mu.Lock()
	f.startedAt = at
	f.mu.Unlock()
	f.cfg.Logf("all %d workers accepted the start at %s", len(f.members), at.Format(time.RFC3339Nano))
	return nil
}

// Detach walks away from the run without ending it: the workers are left
// running, and another controller can pick them up. After Detach, Fail,
// Stop and Release do nothing. It is for a controller that is being moved,
// such as a pod that is drained, not for one that is told to stop the test.
func (f *Fleet) Detach() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detached = true
}

// Detached says whether Detach was called.
func (f *Fleet) Detached() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.detached
}

// Stop tells every worker to stop and send its report. The run itself has
// not failed: this is an early end, such as a broken threshold.
func (f *Fleet) Stop(reason string) { f.stopAll(reason, false) }

// Fail ends the run as failed: every worker is told to stop, and Failure
// returns err.
func (f *Fleet) Fail(err error) {
	f.mu.Lock()
	if f.detached {
		f.mu.Unlock()
		return
	}
	if f.failure == nil {
		f.failure = err
	}
	f.mu.Unlock()
	f.stopAll(err.Error(), true)
}

func (f *Fleet) stopAll(reason string, failed bool) {
	f.mu.Lock()
	if f.stopSent || f.detached {
		f.mu.Unlock()
		return
	}
	f.stopSent = true
	f.stopAt = f.cfg.now()
	f.mu.Unlock()
	var wg sync.WaitGroup
	for _, m := range f.members {
		wg.Add(1)
		go func(m *member) {
			defer wg.Done()
			// A stop is worth a few tries: a worker that misses it keeps
			// sending load until its own limits end the run.
			for try := 0; try < 5; try++ {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := m.client.Stop(ctx, reason, failed)
				cancel()
				if err == nil || Refused(err) {
					return
				}
				time.Sleep(500 * time.Millisecond)
			}
		}(m)
	}
	wg.Wait()
}

// Snapshots is each worker's latest numbers, or its report once it has one,
// in segment order, for the workers that have any.
func (f *Fleet) Snapshots() []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	ms := f.byIndex()
	var out []json.RawMessage
	for _, m := range ms {
		switch {
		case m.final != nil:
			out = append(out, m.final)
		case len(m.last.Snapshot) > 0:
			out = append(out, m.last.Snapshot)
		}
	}
	return out
}

func (f *Fleet) byIndex() []*member {
	ms := append([]*member(nil), f.members...)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].last.Index < ms[j].last.Index })
	return ms
}

// Wait watches the run until every worker has finished. It returns the
// failure if the run failed: a worker failed, restarted (so lost its part
// of the load), or could not be reached for the silence limit. It also
// returns when ctx ends, after stopping the workers.
func (f *Fleet) Wait(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			if f.Detached() {
				return ErrDetached
			}
			f.Fail(fmt.Errorf("the controller was interrupted: %w", ctx.Err()))
			return f.Failure()
		case <-time.After(f.cfg.Poll):
		}
		f.poll(ctx)
		f.judge()
		if f.allFinished() {
			return f.Failure()
		}
		f.mu.Lock()
		failed, stopAt, stopSent := f.failure != nil, f.stopAt, f.stopSent
		f.mu.Unlock()
		// After a failure the workers are told to stop. Stay only long
		// enough for them to hear it; there may be no report to wait for.
		if failed && f.cfg.now().Sub(stopAt) > 3*f.cfg.Poll+f.cfg.Poll {
			return f.Failure()
		}
		// After an early stop, the workers owe a report.
		if stopSent && !failed && f.cfg.now().Sub(stopAt) > f.cfg.Silence+5*time.Second {
			err := errors.New("not every worker sent its report after the run was stopped")
			f.Fail(err)
			return err
		}
	}
}

// judge fails the run on a worker that restarted, failed or went silent.
func (f *Fleet) judge() {
	var failure error
	f.mu.Lock()
	now := f.cfg.now()
	for _, m := range f.members {
		switch {
		case !m.seen:
		case m.last.Boot != m.boot:
			failure = fmt.Errorf("worker %s restarted during the run, so its part of the load was lost", m.addr)
		case m.last.Failed:
			// The run was ended as failed, by an earlier controller or by
			// the worker itself (it was terminated). Its workers may have
			// kept reports, but the run is not a result.
			failure = fmt.Errorf("the run was ended as failed: worker %s reports: %s", m.addr, m.last.StopReason)
		case m.last.Phase == PhaseFailed || (m.fetched && m.finalErr != ""):
			e := m.last.Error
			if e == "" {
				e = m.finalErr
			}
			failure = fmt.Errorf("worker %s failed: %s", m.addr, e)
		case !m.last.Phase.Terminal() && now.Sub(m.lastOK) > f.cfg.Silence:
			failure = fmt.Errorf("worker %s sent nothing for %s", m.addr, f.cfg.Silence)
		}
		if failure != nil {
			break
		}
	}
	f.mu.Unlock()
	if failure != nil {
		f.Fail(failure)
	}
}

func (f *Fleet) allFinished() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.members {
		if !m.seen || !m.last.Phase.Terminal() || !m.fetched {
			return false
		}
	}
	return true
}

// Reports returns every worker's report in segment order. A worker with no
// report fails the run.
func (f *Fleet) Reports() ([]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []json.RawMessage
	for _, m := range f.byIndex() {
		if !m.fetched || m.final == nil {
			return nil, fmt.Errorf("worker %s has no report: %s", m.addr, firstNonEmpty(m.finalErr, m.last.Error, "it never finished"))
		}
		out = append(out, m.final)
	}
	return out, nil
}

// Release lets every worker exit. It is best effort: a worker also exits on
// its own after its hold time.
func (f *Fleet) Release() {
	if f.Detached() {
		return
	}
	var wg sync.WaitGroup
	for _, m := range f.members {
		wg.Add(1)
		go func(m *member) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = m.client.Release(ctx)
		}(m)
	}
	wg.Wait()
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
