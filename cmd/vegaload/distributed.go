// distributed.go splits one load test across several `vegaload run`
// processes. -segment i/N makes this process worker i of N by hand;
// -coordinator URL makes it a worker of `vegaload coordinate`, which hands
// out the segments, starts every worker at once, can stop them all, and
// merges their reports. The split itself is internal/segment; the protocol
// is internal/coord. The engine knows nothing about either.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/vegaload/vegaload/internal/coord"
	"github.com/vegaload/vegaload/internal/engine"
	"github.com/vegaload/vegaload/internal/inputs"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/segment"
)

// maxStartAhead is how far ahead -start-at may be. Further is most likely
// a typo, and a process waiting a day for it is easy to forget.
const maxStartAhead = 24 * time.Hour

// distFlags holds the raw values of the distributed-run flags.
type distFlags struct {
	segment     string
	startAt     string
	coordinator string
	workerName  string
	joinTimeout time.Duration
}

func (d *distFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&d.segment, "segment", "", "run only this worker's share of the load, as i/n (worker i of n, from 1), when n processes split one test by hand. VUs, -stages targets and -max-vus are divided so the shares add up, -rate is divided evenly, and each worker takes every n-th row of a -data file. Merge the -out reports with `vegaload merge`")
	fs.StringVar(&d.startAt, "start-at", "", "wait until this time (RFC 3339, e.g. 2026-12-01T10:00:00Z) before sending load, so workers split with -segment start together. Keep the machines' clocks in sync")
	fs.StringVar(&d.coordinator, "coordinator", "", "join the `vegaload coordinate` at this address (http://host:port) as one of its workers: it gives this worker its share, starts every worker at once, can stop them all, and judges thresholds on the merged numbers. The token is read from "+coord.TokenEnv)
	fs.StringVar(&d.workerName, "worker-name", "", "with -coordinator: this worker's name, unique in the run (default: host name and process id)")
	fs.DurationVar(&d.joinTimeout, "join-timeout", coord.DefaultJoinTimeout, "with -coordinator: how long to wait for the coordinator and the other workers before giving up")
}

// resolve checks the flags and stores them on cfg. It runs after every
// other flag is parsed, since some combinations are refused.
func (d *distFlags) resolve(cfg *runConfig) error {
	if d.segment != "" {
		seg, err := segment.Parse(d.segment)
		if err != nil {
			return fmt.Errorf("-segment %w", err)
		}
		cfg.Segment = seg
	}
	if d.startAt != "" {
		at, err := time.Parse(time.RFC3339, d.startAt)
		if err != nil {
			return fmt.Errorf("-start-at %q: want an RFC 3339 time, for example 2026-12-01T10:00:00Z", d.startAt)
		}
		now := time.Now()
		if at.Before(now.Add(-time.Second)) {
			return fmt.Errorf("-start-at %s has already passed", d.startAt)
		}
		if at.After(now.Add(maxStartAhead)) {
			return fmt.Errorf("-start-at %s is more than %s away", d.startAt, maxStartAhead)
		}
		cfg.StartAt = at
	}
	cfg.Coordinator = d.coordinator
	cfg.WorkerName = d.workerName
	cfg.JoinTimeout = d.joinTimeout
	if cfg.JoinTimeout <= 0 {
		return fmt.Errorf("-join-timeout %s: want more than zero", cfg.JoinTimeout)
	}
	if cfg.Coordinator == "" && cfg.WorkerName != "" {
		return fmt.Errorf("-worker-name needs -coordinator")
	}
	if cfg.Coordinator != "" {
		if cfg.Segment.Count > 0 {
			return fmt.Errorf("-segment and -coordinator together: the coordinator gives each worker its segment")
		}
		if !cfg.StartAt.IsZero() {
			return fmt.Errorf("-start-at and -coordinator together: the coordinator starts every worker at once")
		}
	}
	if cfg.Segment.Split() || cfg.Coordinator != "" {
		where := "vegaload merge"
		if cfg.Coordinator != "" {
			where = "vegaload coordinate"
		}
		if len(cfg.Thresholds) > 0 || cfg.AbortOnBreach {
			return fmt.Errorf("a worker of a split test sees only its part of the load, so give -threshold, -thresholds and -abort-on-breach to %s instead", where)
		}
		if cfg.BaselinePath != "" {
			return fmt.Errorf("a worker of a split test sees only its part of the load, so compare the merged report with -baseline instead (vegaload compare)")
		}
	}
	return nil
}

// applySegment scales cfg's load shape and data files to seg's share. The
// safety caps were already checked on the whole test.
func applySegment(cfg *runConfig, seg segment.Segment) error {
	if !seg.Split() {
		cfg.Segment = seg
		return nil
	}
	need := func(what string, total int) error {
		if total < seg.Count {
			return fmt.Errorf("%s is %d, which cannot be split over %d workers: each worker needs at least one", what, total, seg.Count)
		}
		return nil
	}
	switch cfg.Executor {
	case "fixed-vus":
		if err := need("-vus", cfg.VUs); err != nil {
			return err
		}
	case "ramp", "step":
		if err := need("the peak of -stages", concurrencyHint(cfg)); err != nil {
			return err
		}
	case "constant-arrival-rate", "ramping-arrival-rate":
		if cfg.MaxVUs <= 0 {
			return fmt.Errorf("-max-vus must be at least %d for a split arrival-rate test: without it, each worker would default to one VU and change the whole test's concurrency limit", seg.Count)
		}
		if err := need("-max-vus", cfg.MaxVUs); err != nil {
			return err
		}
	}
	for _, s := range cfg.allDataSets() {
		if s.Len() < seg.Count {
			return fmt.Errorf("data file %q has %d rows, which cannot be split over %d workers: each worker needs at least one row", s.Name(), s.Len(), seg.Count)
		}
	}
	cfg.VUs = seg.Share(cfg.VUs)
	if cfg.VUs < 1 {
		cfg.VUs = 1
	}
	cfg.MaxVUs = seg.Share(cfg.MaxVUs)
	cfg.Rate = seg.Rate(cfg.Rate)
	stages := make([]engine.Stage, len(cfg.Stages))
	for i, s := range cfg.Stages {
		s.Target = seg.Share(s.Target)
		stages[i] = s
	}
	cfg.Stages = stages
	offset, stride := seg.Rows()
	for _, s := range cfg.allDataSets() {
		s.Partition(offset, stride)
	}
	cfg.Segment = seg
	return nil
}

// allDataSets is every data file the run reads, in either mode.
func (c *runConfig) allDataSets() []*inputs.Set {
	var out []*inputs.Set
	for _, s := range c.DataSets {
		out = append(out, s)
	}
	for _, s := range c.scriptSets {
		out = append(out, s)
	}
	return out
}

// fingerprint identifies the whole test a worker runs: the load shape
// before it is split, the target, the scenario file and the data files. Two
// workers with the same fingerprint run the same test.
func fingerprint(cfg *runConfig) (string, error) {
	type dataFile struct {
		Name string
		Rows int
	}
	var data []dataFile
	for _, s := range cfg.allDataSets() {
		data = append(data, dataFile{s.Name(), s.Len()})
	}
	sort.Slice(data, func(i, j int) bool { return data[i].Name < data[j].Name })
	var scenario []byte
	if cfg.ScenarioPath != "" {
		b, err := os.ReadFile(cfg.ScenarioPath)
		if err != nil {
			return "", err
		}
		scenario = b
	}
	b, err := json.Marshal(struct {
		Executor, Protocol, Target, Method string
		Body                               []byte
		Headers                            map[string]string
		Options                            map[string]string
		VUs, MaxVUs                        int
		Rate                               float64
		Duration, Timeout                  time.Duration
		Stages                             []engine.Stage
		Scenario                           []byte
		Data                               []dataFile
	}{
		cfg.Executor, cfg.Protocol, cfg.Target.URL, cfg.Target.Method,
		cfg.Target.Body, cfg.Target.Headers, cfg.Target.Options,
		cfg.VUs, cfg.MaxVUs, cfg.Rate, cfg.Duration, cfg.Timeout, cfg.Stages, scenario, data,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// defaultWorkerName is the host name and the process id, so two workers on
// one machine differ and a pod's name (its host name) shows in errors.
func defaultWorkerName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "worker"
	}
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}

// workerLink is a worker's connection to its coordinator during a run.
type workerLink struct {
	client *coord.Client

	mu     sync.Mutex
	reason string // why the coordinator stopped the run
	failed bool   // the run as a whole failed
	lost   error  // the coordinator could not be reached
}

// joinCoordinator joins cfg.Coordinator, waits for every worker, and
// applies this worker's segment to cfg. It returns an exit code and false
// when the run must not start.
func joinCoordinator(cfg *runConfig, stderr io.Writer) (int, bool) {
	fp, err := fingerprint(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "vegaload run: %v\n", err)
		return 1, false
	}
	name := cfg.WorkerName
	if name == "" {
		name = defaultWorkerName()
	}
	client, err := coord.NewClient(cfg.Coordinator, os.Getenv(coord.TokenEnv), name)
	if err != nil {
		fmt.Fprintf(stderr, "vegaload run: -coordinator: %v\n", err)
		return 2, false
	}
	if cfg.OutputMode == "text" {
		fmt.Fprintf(stderr, "vegaload run: worker %s joining %s and waiting for the other workers...\n", name, cfg.Coordinator)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.JoinTimeout)
	defer cancel()
	resp, err := client.Join(ctx, coord.JoinRequest{
		Fingerprint: fp, Executor: cfg.Executor, Planned: plannedDuration(cfg), Version: version,
	})
	if err != nil {
		fmt.Fprintf(stderr, "vegaload run: %v\n", err)
		return 1, false
	}
	link := &workerLink{client: client}
	if err := applySegment(cfg, segment.Segment{Index: resp.Index, Count: resp.Count}); err != nil {
		_ = client.Finish(context.Background(), nil, err.Error())
		fmt.Fprintf(stderr, "vegaload run: %v\n", err)
		return 2, false
	}
	cfg.worker = link
	return 0, true
}

// follow sends a snapshot of the run every coord.ProgressInterval and
// cancels the run when the coordinator says stop, or cannot be reached for
// coord.DefaultSilence: a worker never keeps sending load that no one is
// counting. The returned function stops it.
func (l *workerLink) follow(cancel context.CancelFunc, snapshot func(time.Duration) *report.Result, start time.Time) func() {
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		lastOK := time.Now()
		tick := time.NewTicker(coord.ProgressInterval)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
			}
			res := snapshot(time.Since(start))
			// The time series is only for the final report; leaving it out
			// keeps a snapshot the same size all run long.
			res.TimeSeries = nil
			b, err := json.Marshal(res)
			if err != nil {
				continue
			}
			ctx, c := context.WithTimeout(context.Background(), coord.ProgressInterval*5)
			resp, err := l.client.Progress(ctx, b)
			c()
			l.mu.Lock()
			switch {
			case err != nil && (coord.Refused(err) || time.Since(lastOK) > coord.DefaultSilence):
				l.lost = err
			case err != nil:
			default:
				lastOK = time.Now()
				if resp.Stop {
					l.reason, l.failed = resp.Reason, resp.Failed
				}
			}
			stop := l.lost != nil || l.reason != ""
			l.mu.Unlock()
			if stop {
				cancel()
				return
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}

// finish sends the worker's report, or why it has none, and returns the
// worker's exit code.
func (l *workerLink) finish(out *runOutcome, code int, stderr io.Writer) int {
	var body json.RawMessage
	errText := out.reason
	if out.result != nil {
		b, err := json.Marshal(out.result)
		if err != nil {
			errText = "encoding the report: " + err.Error()
		} else {
			body = b
		}
	}
	if errText == "" && body == nil {
		errText = fmt.Sprintf("the run ended with exit code %d and no report", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sendErr := l.client.Finish(ctx, body, errText)

	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.lost != nil:
		fmt.Fprintf(stderr, "vegaload run: lost the coordinator, so this worker stopped: %v\n", l.lost)
		return 1
	case sendErr != nil:
		fmt.Fprintf(stderr, "vegaload run: could not send the report to the coordinator: %v\n", sendErr)
		return 1
	case l.failed:
		fmt.Fprintf(stderr, "vegaload run: the coordinator stopped the run: %s\n", l.reason)
		return 1
	case l.reason != "":
		fmt.Fprintf(stderr, "vegaload run: the coordinator stopped the run early: %s\n", l.reason)
	}
	return code
}

// waitForStart sleeps until cfg.StartAt, if it is set.
func waitForStart(cfg *runConfig, stderr io.Writer) {
	if cfg.StartAt.IsZero() {
		return
	}
	if d := time.Until(cfg.StartAt); d > 0 {
		if cfg.OutputMode == "text" {
			fmt.Fprintf(stderr, "vegaload run: waiting until %s to start\n", cfg.StartAt.Format(time.RFC3339))
		}
		time.Sleep(d)
	}
}
