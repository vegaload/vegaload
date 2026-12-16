// distributed.go splits one load test across several `vegaload run`
// processes. -segment i/N makes this process worker i of N. Started by hand
// with -start-at, the workers' reports are combined with `vegaload merge`.
// Started with -paused, a worker waits behind a small control API
// (internal/control) for `vegaload coordinate`, which starts every worker
// at once, watches them, can stop them all, and merges their reports. The
// split itself is internal/segment. The engine knows nothing about either.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/vegaload/vegaload/internal/control"
	"github.com/vegaload/vegaload/internal/engine"
	"github.com/vegaload/vegaload/internal/inputs"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/segment"
)

// maxStartAhead is how far ahead -start-at may be. Further is most likely
// a typo, and a process waiting a day for it is easy to forget.
const maxStartAhead = 24 * time.Hour

// Defaults of the paused worker.
const (
	defaultControlListen = ":7091"
	defaultStartTimeout  = 10 * time.Minute
	defaultHold          = 5 * time.Minute
)

// distFlags holds the raw values of the distributed-run flags.
type distFlags struct {
	segment      string
	startAt      string
	paused       bool
	control      string
	startTimeout time.Duration
	hold         time.Duration
}

func (d *distFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&d.segment, "segment", "", "run only this worker's share of the load, as i/n (worker i of n, from 1), when n processes split one test. VUs, -stages targets and -max-vus are divided so the shares add up, -rate is divided evenly, and each worker takes every n-th row of a -data file. Write env:NAME/n to take the 0-based index from the environment variable NAME, as in env:JOB_COMPLETION_INDEX/6 for an indexed Kubernetes Job. Merge the -out reports with `vegaload merge`, or use -paused with `vegaload coordinate`")
	fs.StringVar(&d.startAt, "start-at", "", "wait until this time (RFC 3339, e.g. 2026-12-01T10:00:00Z) before sending load, so workers split with -segment start together. Keep the machines' clocks in sync")
	fs.BoolVar(&d.paused, "paused", false, "with -segment: set up this worker, then wait for `vegaload coordinate` to start it, over the control API on -control. The coordinator starts every worker at the same moment, judges thresholds on the merged numbers and can stop them all. The token is read from "+control.TokenEnv)
	fs.StringVar(&d.control, "control", defaultControlListen, "with -paused: the address of the control API")
	fs.DurationVar(&d.startTimeout, "start-timeout", defaultStartTimeout, "with -paused: how long to wait to be started before giving up")
	fs.DurationVar(&d.hold, "hold", defaultHold, "with -paused: how long to stay up after the run for the coordinator to read the report")
}

// resolve checks the flags and stores them on cfg. It runs after every
// other flag is parsed, since some combinations are refused.
func (d *distFlags) resolve(cfg *runConfig) error {
	if d.segment != "" {
		seg, err := segment.ParseEnv(d.segment, os.Getenv)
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
	cfg.Paused = d.paused
	cfg.Control = d.control
	cfg.StartTimeout = d.startTimeout
	cfg.Hold = d.hold
	if cfg.StartTimeout <= 0 {
		return fmt.Errorf("-start-timeout %s: want more than zero", cfg.StartTimeout)
	}
	if cfg.Hold < 0 {
		return fmt.Errorf("-hold %s: want zero or more", cfg.Hold)
	}
	if cfg.Paused {
		if cfg.Segment.Count < 1 {
			return fmt.Errorf("-paused needs -segment: the worker must know its share of the test")
		}
		if !cfg.StartAt.IsZero() {
			return fmt.Errorf("-start-at and -paused together: the coordinator starts every worker at once")
		}
	}
	if cfg.Segment.Split() || cfg.Paused {
		where := "vegaload merge"
		if cfg.Paused {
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
	case "breakpoint":
		return fmt.Errorf("-executor breakpoint cannot be split over workers: each step is judged on one machine's numbers. Run it on one worker, or use -executor step with -segment")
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

// workerLink is a paused worker's side of a run: its control API, and the
// hooks the run uses to report numbers and to be stopped.
type workerLink struct {
	w    *control.Worker
	hold time.Duration
	ctx  context.Context //nolint:containedctx // the run's own lifetime: a signal ends the hold
}

// startWorker serves the control API, marks cfg's worker ready, and waits to
// be started. It returns an exit code and false when the run must not
// start: the worker was stopped, or was never started.
func startWorker(cfg *runConfig, fp string, stderr io.Writer) (int, bool) {
	info := control.Info{
		Index: cfg.Segment.Index, Count: cfg.Segment.Count, Fingerprint: fp,
		Executor: cfg.Executor, Planned: plannedDuration(cfg), Version: version,
	}
	w := control.NewWorker(os.Getenv(control.TokenEnv), info)
	ln, err := net.Listen("tcp", cfg.Control)
	if err != nil {
		fmt.Fprintf(stderr, "vegaload run: -control: %v\n", err)
		return 2, false
	}
	srv := &http.Server{Handler: w.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln) //nolint:errcheck // Serve returns ErrServerClosed on Shutdown
	if os.Getenv(control.TokenEnv) == "" {
		fmt.Fprintf(stderr, "vegaload run: warning: %s is not set, so any process that can reach %s can start and stop this worker\n", control.TokenEnv, ln.Addr())
	}
	// Ctrl-C or SIGTERM (cfg.runCtx, see signals.go) ends the worker the
	// way a controller's stop would, so the controller hears of it.
	runCtx := cfg.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		select {
		case <-runCtx.Done():
			w.Stop("the worker was interrupted", true)
		case <-quit:
		}
	}()
	w.Ready()
	cfg.worker = &workerLink{w: w, hold: cfg.Hold, ctx: runCtx}
	if cfg.OutputMode == "text" {
		fmt.Fprintf(stderr, "vegaload run: worker %s ready on %s; waiting to be started\n", cfg.Segment, ln.Addr())
	}
	ctx, cancel := context.WithTimeout(runCtx, cfg.StartTimeout)
	defer cancel()
	at, err := w.WaitStart(ctx)
	switch {
	case errors.Is(err, control.ErrStopped):
		reason, _, _ := w.Stopped()
		fmt.Fprintf(stderr, "vegaload run: the worker was stopped before it started: %s\n", reason)
		cfg.worker.finish(&runOutcome{reason: "stopped before it started"}, 1, stderr)
		return 1, false
	case err != nil:
		fmt.Fprintf(stderr, "vegaload run: nobody started this worker within %s\n", cfg.StartTimeout)
		cfg.worker.finish(&runOutcome{reason: "never started"}, 1, stderr)
		return 1, false
	}
	// The controller sent a time on this worker's clock; wait for it, unless
	// a stop arrives first.
	if d := time.Until(at); d > 0 {
		select {
		case <-time.After(d):
		case <-w.StopCh():
			reason, _, _ := w.Stopped()
			fmt.Fprintf(stderr, "vegaload run: the worker was stopped before it started: %s\n", reason)
			cfg.worker.finish(&runOutcome{reason: "stopped before it started"}, 1, stderr)
			return 1, false
		}
	}
	return 0, true
}

// follow hands the run's numbers to the control API and lets a stop cancel
// the run. The returned function detaches them.
func (l *workerLink) follow(cancel context.CancelFunc, snapshot func(time.Duration) *report.Result, start time.Time) func() {
	return l.w.Attach(func() json.RawMessage {
		res := snapshot(time.Since(start))
		// The time series is only for the final report; leaving it out
		// keeps a snapshot the same size all run long.
		res.TimeSeries = nil
		b, err := json.Marshal(res)
		if err != nil {
			return nil
		}
		return b
	}, cancel)
}

// finish records the worker's report, or why it has none, then stays up for
// the coordinator to read it. It returns the worker's exit code.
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
	l.w.Finish(body, errText)
	// After a signal the worker has little time (Kubernetes gives a pod 30
	// seconds), so it stays just long enough for the coordinator to read
	// that it failed.
	hold := l.hold
	if l.ctx.Err() != nil && hold > 5*time.Second {
		hold = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), hold)
	defer cancel()
	if !l.w.WaitRelease(ctx) && l.ctx.Err() == nil {
		fmt.Fprintf(stderr, "vegaload run: nobody released this worker within %s; exiting\n", hold)
	}
	reason, failed, ok := l.w.Stopped()
	switch {
	case failed:
		fmt.Fprintf(stderr, "vegaload run: the coordinator ended the run as failed: %s\n", reason)
		return 1
	case ok:
		fmt.Fprintf(stderr, "vegaload run: the coordinator stopped the run early: %s\n", reason)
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
