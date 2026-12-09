package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vegaload/vegaload/internal/coord"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/threshold"
)

// defaultCoordinatorListen is loopback, so a coordinator started by hand is
// not reachable from other machines until -listen says so.
const defaultCoordinatorListen = "127.0.0.1:7090"

// failureLinger is how long a failed coordinator keeps answering, so every
// worker reads the stop on its next progress message.
var failureLinger = 3 * coord.ProgressInterval

// coordinateConfig is everything `vegaload coordinate` needs.
type coordinateConfig struct {
	Workers       int
	Listen        string
	JoinTimeout   time.Duration
	Silence       time.Duration
	Token         string
	Thresholds    []threshold.Threshold
	AbortOnBreach bool
	AbortGrace    time.Duration
	AbortGraceSet bool
	OutPath       string
	ReportPath    string
	JUnitPath     string
	OutputMode    string
}

func parseCoordinateArgs(args []string) (*coordinateConfig, error) {
	fs := flag.NewFlagSet("coordinate", flag.ContinueOnError)
	cfg := &coordinateConfig{}
	var exprs repeatedFlags
	var thresholdsFile string
	fs.IntVar(&cfg.Workers, "workers", 0, "how many workers (`vegaload run -coordinator URL`) send the test together. The run starts when all of them have joined")
	fs.StringVar(&cfg.Listen, "listen", defaultCoordinatorListen, "address to listen on for workers. The default is loopback; use :7090 to reach it from other machines or pods")
	fs.DurationVar(&cfg.JoinTimeout, "join-timeout", coord.DefaultJoinTimeout, "how long to wait for every worker to join before the run fails")
	fs.DurationVar(&cfg.Silence, "worker-silence", coord.DefaultSilence, "a running worker that sends nothing for this long fails the run, and the others are stopped")
	fs.Var(&exprs, "threshold", "pass/fail threshold on the merged numbers of every worker, with the same syntax as run's -threshold (repeatable). A breach exits 3")
	fs.StringVar(&thresholdsFile, "thresholds", "", "JSON file of thresholds, the same format as run's -thresholds")
	fs.BoolVar(&cfg.AbortOnBreach, "abort-on-breach", false, "stop every worker as soon as a threshold is broken beyond recovery on the merged numbers, and exit 3. Works like run's -abort-on-breach")
	fs.DurationVar(&cfg.AbortGrace, "abort-grace", 0, "with -abort-on-breach: the warm-up in which statistics are not judged (default: 5s, or a quarter of the run if shorter)")
	fs.StringVar(&cfg.OutPath, "out", "", "write the merged JSON report to this path")
	fs.StringVar(&cfg.ReportPath, "report", "", "also write a self-contained HTML report of the merged result to this path")
	fs.StringVar(&cfg.JUnitPath, "junit", "", "also write a JUnit XML file of the merged result to this path")
	fs.StringVar(&cfg.OutputMode, "output", "text", "output mode: text or json")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: vegaload coordinate -workers N [flags]")
		fmt.Fprintln(fs.Output(), "")
		fmt.Fprintln(fs.Output(), "Run one load test from N workers at once. Start N `vegaload run -coordinator")
		fmt.Fprintln(fs.Output(), "http://HOST:PORT ...` processes with the same scenario and load shape. The")
		fmt.Fprintln(fs.Output(), "coordinator gives each its share, starts them together, stops them all if one")
		fmt.Fprintln(fs.Output(), "fails, merges their reports and judges the thresholds on the merged numbers.")
		fmt.Fprintln(fs.Output(), "Workers and coordinator read a shared token from "+coord.TokenEnv+", if set.")
		fmt.Fprintln(fs.Output(), "Exit 0 passed, 1 the run failed, 2 usage error, 3 thresholds breached.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q: the scenario and load shape go to the workers", fs.Arg(0))
	}
	if cfg.Workers < 1 {
		return nil, fmt.Errorf("-workers %d: want 1 or more", cfg.Workers)
	}
	if cfg.OutputMode != "text" && cfg.OutputMode != "json" {
		return nil, fmt.Errorf("-output %q: want text or json", cfg.OutputMode)
	}
	if cfg.JoinTimeout <= 0 || cfg.Silence <= 0 {
		return nil, fmt.Errorf("-join-timeout and -worker-silence must be more than zero")
	}
	if thresholdsFile != "" {
		ts, err := threshold.LoadFile(thresholdsFile)
		if err != nil {
			return nil, fmt.Errorf("-thresholds: %w", err)
		}
		cfg.Thresholds = append(cfg.Thresholds, ts...)
	}
	if len(exprs) > 0 {
		ts, err := threshold.ParseAll([]string(exprs))
		if err != nil {
			return nil, fmt.Errorf("-threshold: %w", err)
		}
		cfg.Thresholds = append(cfg.Thresholds, ts...)
	}
	if cfg.AbortOnBreach && len(cfg.Thresholds) == 0 {
		return nil, fmt.Errorf("-abort-on-breach needs at least one -threshold or -thresholds")
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "abort-grace" {
			cfg.AbortGraceSet = true
		}
	})
	if cfg.AbortGraceSet && !cfg.AbortOnBreach {
		return nil, fmt.Errorf("-abort-grace needs -abort-on-breach")
	}
	if cfg.AbortGrace < 0 {
		return nil, fmt.Errorf("-abort-grace %s: want zero or more", cfg.AbortGrace)
	}
	cfg.Token = os.Getenv(coord.TokenEnv)
	return cfg, nil
}

func cmdCoordinate(args []string) int {
	cfg, err := parseCoordinateArgs(args)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintf(os.Stderr, "vegaload coordinate: %v\n", err)
		return 2
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vegaload coordinate: -listen: %v\n", err)
		return 2
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	return coordinate(cfg, ln, sigs, os.Stdout, os.Stderr)
}

// coordinate runs one coordinated test on ln and returns the exit code. A
// signal on sigs stops every worker and ends the run as interrupted.
func coordinate(cfg *coordinateConfig, ln net.Listener, sigs <-chan os.Signal, stdout, stderr io.Writer) int {
	srv := coord.NewServer(coord.Config{
		Workers: cfg.Workers, Token: cfg.Token, JoinTimeout: cfg.JoinTimeout, Silence: cfg.Silence,
	})
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go httpSrv.Serve(ln) //nolint:errcheck // Serve returns ErrServerClosed on Shutdown below
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go srv.Watch(stopWatch)

	var sigMu sync.Mutex
	var interrupted os.Signal
	go func() {
		if sig, ok := <-sigs; ok {
			sigMu.Lock()
			interrupted = sig
			sigMu.Unlock()
			srv.Fail(errors.New("the coordinator was interrupted"))
		}
	}()
	signalCode := func(fallback int) int {
		sigMu.Lock()
		defer sigMu.Unlock()
		switch interrupted {
		case nil:
			return fallback
		case syscall.SIGTERM:
			return 143
		default:
			return 130
		}
	}

	if cfg.Token == "" {
		fmt.Fprintf(stderr, "vegaload coordinate: warning: %s is not set, so any process that can reach %s can join this run\n", coord.TokenEnv, ln.Addr())
	}
	fmt.Fprintf(stderr, "vegaload coordinate: listening on %s, waiting for %d workers\n", ln.Addr(), cfg.Workers)

	select {
	case <-srv.Started():
	case <-srv.Stopped():
		fmt.Fprintf(stderr, "vegaload coordinate: %v\n", srv.Failure())
		return signalCode(1)
	}
	executor, planned := srv.Plan()
	fmt.Fprintf(stderr, "vegaload coordinate: all %d workers joined; the run has started (%s, %s)\n", cfg.Workers, executor, planned)

	var aborted *report.AbortInfo
	abortDone := make(chan struct{})
	stopAbort := make(chan struct{})
	if cfg.AbortOnBreach {
		abortNote(stderr, cfg.Thresholds)
		grace := cfg.AbortGrace
		if !cfg.AbortGraceSet {
			grace = autoGrace(planned)
		}
		w := newSnapshotWatcher(cfg.Thresholds, func(elapsed time.Duration) *report.Result {
			return mergedSnapshot(srv.Snapshots(), executor, elapsed)
		}, srv.StartedAt(), grace)
		go func() {
			defer close(abortDone)
			aborted = w.watch(stopAbort, func() { srv.Stop("a threshold was broken beyond recovery") })
		}()
	} else {
		close(abortDone)
	}

	select {
	case <-srv.Done():
	case <-srv.Stopped():
		// After an early stop the workers send their reports, so wait for
		// them. After a failure there is no report to wait for: stay up only
		// long enough for every live worker to read that it must stop.
		wait := cfg.Silence + 5*time.Second
		if srv.Failure() != nil {
			wait = failureLinger
		}
		select {
		case <-srv.Done():
		case <-time.After(wait):
			if srv.Failure() == nil {
				srv.Fail(errors.New("not every worker sent its report after the run was stopped"))
			}
		}
	}
	close(stopAbort)
	<-abortDone

	if err := srv.Failure(); err != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: the run failed: %v\n", err)
		return signalCode(1)
	}
	results, err := decodeResults(srv.Results())
	if err != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: %v\n", err)
		return 1
	}
	merged, err := report.Merge(results)
	if err != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: merging the workers' reports: %v\n", err)
		return 1
	}
	if len(cfg.Thresholds) > 0 {
		merged.Thresholds = threshold.Evaluate(cfg.Thresholds, merged)
		passed := threshold.AllPassed(merged.Thresholds)
		merged.ThresholdsPassed = &passed
	}
	applyAbort(merged, aborted)
	return writeCoordinated(cfg, merged, stdout, stderr)
}

// writeCoordinated prints and writes the merged result and returns the exit code.
func writeCoordinated(cfg *coordinateConfig, merged *report.Result, stdout, stderr io.Writer) int {
	switch cfg.OutputMode {
	case "json":
		if err := json.NewEncoder(stdout).Encode(merged); err != nil {
			fmt.Fprintf(stderr, "vegaload coordinate: encoding -output json: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(stdout, "merged the reports of %d workers\n", merged.MergedFrom)
		printResult(stdout, merged)
	}
	if cfg.OutPath != "" {
		if err := report.WriteJSON(cfg.OutPath, merged); err != nil {
			fmt.Fprintf(stderr, "vegaload coordinate: writing -out: %v\n", err)
			return 1
		}
	}
	if cfg.ReportPath != "" {
		if err := report.WriteHTML(cfg.ReportPath, merged); err != nil {
			fmt.Fprintf(stderr, "vegaload coordinate: warning: writing -report: %v\n", err)
		} else if cfg.OutputMode == "text" {
			fmt.Fprintf(stdout, "report: %s\n", cfg.ReportPath)
		}
	}
	if cfg.JUnitPath != "" {
		if err := report.WriteJUnit(cfg.JUnitPath, merged); err != nil {
			fmt.Fprintf(stderr, "vegaload coordinate: warning: writing -junit: %v\n", err)
		}
	}
	if failures := gateFailures(merged); len(failures) > 0 {
		fmt.Fprintf(stderr, "vegaload coordinate: %s\n", strings.Join(failures, "; "))
		return exitThresholdsBreached
	}
	return 0
}

func decodeResults(raw []json.RawMessage) ([]*report.Result, error) {
	out := make([]*report.Result, 0, len(raw))
	for i, b := range raw {
		var r report.Result
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("reading the report of worker %d: %w", i+1, err)
		}
		out = append(out, &r)
	}
	return out, nil
}

// mergedSnapshot is every worker's numbers so far, merged, or nil when
// there is nothing to judge yet. A snapshot that cannot be merged, taken in
// the middle of a write, is skipped until the next look.
func mergedSnapshot(raw []json.RawMessage, executor string, elapsed time.Duration) *report.Result {
	if len(raw) == 0 {
		return nil
	}
	results, err := decodeResults(raw)
	if err != nil {
		return nil
	}
	merged, err := report.Merge(results)
	if err != nil {
		return nil
	}
	merged.Executor = executor
	merged.Elapsed = elapsed
	return merged
}
