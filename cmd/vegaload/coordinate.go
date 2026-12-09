package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vegaload/vegaload/internal/control"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/threshold"
)

// coordinateConfig is everything `vegaload coordinate` needs.
type coordinateConfig struct {
	Workers       []string
	ReadyTimeout  time.Duration
	Silence       time.Duration
	StartDelay    time.Duration
	Token         string
	Thresholds    []threshold.Threshold
	AbortOnBreach bool
	AbortGrace    time.Duration
	AbortGraceSet bool
	OutPath       string
	ReportPath    string
	JUnitPath     string
	OutputMode    string
	// poll is how often workers are asked for their status; tests make it short.
	poll time.Duration
}

func parseCoordinateArgs(args []string) (*coordinateConfig, error) {
	fs := flag.NewFlagSet("coordinate", flag.ContinueOnError)
	cfg := &coordinateConfig{}
	var exprs, workers repeatedFlags
	var thresholdsFile string
	fs.Var(&workers, "worker", "the address (http://host:port) of one paused worker, `vegaload run -segment i/n -paused`. Repeat it for every worker, or give a comma-separated list. Their number is the worker count")
	fs.DurationVar(&cfg.ReadyTimeout, "ready-timeout", control.DefaultReadyTimeout, "how long to wait for every worker to be reachable and ready before the run fails")
	fs.DurationVar(&cfg.Silence, "worker-silence", control.DefaultSilence, "a running worker that cannot be reached for this long fails the run, and the others are stopped")
	fs.DurationVar(&cfg.StartDelay, "start-delay", control.DefaultStartDelay, "how far ahead the shared start is set, so every worker has the message before the moment comes")
	fs.Var(&exprs, "threshold", "pass/fail threshold on the merged numbers of every worker, with the same syntax as run's -threshold (repeatable). A breach exits 3")
	fs.StringVar(&thresholdsFile, "thresholds", "", "JSON file of thresholds, the same format as run's -thresholds")
	fs.BoolVar(&cfg.AbortOnBreach, "abort-on-breach", false, "stop every worker as soon as a threshold is broken beyond recovery on the merged numbers, and exit 3. Works like run's -abort-on-breach")
	fs.DurationVar(&cfg.AbortGrace, "abort-grace", 0, "with -abort-on-breach: the warm-up in which statistics are not judged (default: 5s, or a quarter of the run if shorter)")
	fs.StringVar(&cfg.OutPath, "out", "", "write the merged JSON report to this path")
	fs.StringVar(&cfg.ReportPath, "report", "", "also write a self-contained HTML report of the merged result to this path")
	fs.StringVar(&cfg.JUnitPath, "junit", "", "also write a JUnit XML file of the merged result to this path")
	fs.StringVar(&cfg.OutputMode, "output", "text", "output mode: text or json")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: vegaload coordinate -worker URL [-worker URL ...] [flags]")
		fmt.Fprintln(fs.Output(), "")
		fmt.Fprintln(fs.Output(), "Run one load test from paused workers (`vegaload run -segment i/n -paused ...`).")
		fmt.Fprintln(fs.Output(), "The workers may start in any order, before or after this command. It waits")
		fmt.Fprintln(fs.Output(), "until every one is ready, starts them all at the same moment, stops them all")
		fmt.Fprintln(fs.Output(), "if one fails, merges their reports and judges the thresholds on the merged")
		fmt.Fprintln(fs.Output(), "numbers. It keeps no state the workers do not have: run it again and it picks")
		fmt.Fprintln(fs.Output(), "up a run already started. Workers and coordinator read a shared token from")
		fmt.Fprintln(fs.Output(), control.TokenEnv+", if set.")
		fmt.Fprintln(fs.Output(), "Exit 0 passed, 1 the run failed, 2 usage error, 3 thresholds breached.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q: the scenario and load shape go to the workers", fs.Arg(0))
	}
	for _, w := range workers {
		for _, a := range strings.Split(w, ",") {
			if a = strings.TrimSpace(a); a != "" {
				cfg.Workers = append(cfg.Workers, a)
			}
		}
	}
	if len(cfg.Workers) < 1 {
		return nil, fmt.Errorf("-worker: give the address of at least one worker")
	}
	if cfg.OutputMode != "text" && cfg.OutputMode != "json" {
		return nil, fmt.Errorf("-output %q: want text or json", cfg.OutputMode)
	}
	if cfg.ReadyTimeout <= 0 || cfg.Silence <= 0 || cfg.StartDelay <= 0 {
		return nil, fmt.Errorf("-ready-timeout, -worker-silence and -start-delay must be more than zero")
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
	cfg.Token = os.Getenv(control.TokenEnv)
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
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	return coordinate(cfg, sigs, os.Stdout, os.Stderr)
}

// detachedExit says the controller left the run going, and returns the exit
// code of a process ended by SIGTERM.
func detachedExit(stderr io.Writer) int {
	fmt.Fprintln(stderr, "vegaload coordinate: received SIGTERM: leaving the workers running for another controller to pick up")
	return 143
}

// coordinate runs one coordinated test on the workers of cfg and returns the
// exit code. A signal on sigs stops every worker and ends the run as
// interrupted.
func coordinate(cfg *coordinateConfig, sigs <-chan os.Signal, stdout, stderr io.Writer) int {
	fleet, err := control.NewFleet(cfg.Workers, cfg.Token, control.FleetConfig{
		ReadyTimeout: cfg.ReadyTimeout, Silence: cfg.Silence, StartDelay: cfg.StartDelay, Poll: cfg.poll,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(stderr, "vegaload coordinate: "+format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var interrupted os.Signal
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		select {
		case sig, ok := <-sigs:
			if ok {
				interrupted = sig
				// SIGTERM is how Kubernetes moves a pod: a drain, an
				// eviction. The test must outlive the controller, so a
				// successor can pick it up. Ctrl-C (SIGINT) is a person
				// ending the test, and stops every worker.
				if sig == syscall.SIGTERM {
					fleet.Detach()
				}
				cancel()
			}
		case <-ctx.Done():
		}
	}()
	defer func() { cancel(); <-sigDone }()
	signalCode := func(fallback int) int {
		switch interrupted {
		case nil:
			return fallback
		case syscall.SIGTERM:
			return 143
		default:
			return 130
		}
	}
	// Whatever happens, let the workers go: they also leave on their own
	// after their hold time, but there is no reason to make them wait.
	defer fleet.Release()

	if cfg.Token == "" {
		fmt.Fprintf(stderr, "vegaload coordinate: warning: %s is not set, so any process that can reach a worker can start and stop it\n", control.TokenEnv)
	}
	fmt.Fprintf(stderr, "vegaload coordinate: waiting for %d workers to be ready\n", fleet.Count())
	if err := fleet.Prepare(ctx); err != nil {
		fleet.Fail(err)
		if fleet.Detached() {
			return detachedExit(stderr)
		}
		fmt.Fprintf(stderr, "vegaload coordinate: %v\n", err)
		return signalCode(1)
	}
	if err := fleet.Start(ctx); err != nil {
		if fleet.Detached() {
			return detachedExit(stderr)
		}
		fmt.Fprintf(stderr, "vegaload coordinate: the run failed: %v\n", err)
		return signalCode(1)
	}
	executor, planned := fleet.Plan()
	fmt.Fprintf(stderr, "vegaload coordinate: all %d workers are running (%s, %s)\n", fleet.Count(), executor, planned)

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
			return mergedSnapshot(fleet.Snapshots(), executor, elapsed)
		}, fleet.StartedAt(), grace)
		go func() {
			defer close(abortDone)
			aborted = w.watch(stopAbort, func() { fleet.Stop("a threshold was broken beyond recovery") })
		}()
	} else {
		close(abortDone)
	}

	waitErr := fleet.Wait(ctx)
	close(stopAbort)
	<-abortDone

	if errors.Is(waitErr, control.ErrDetached) {
		return detachedExit(stderr)
	}
	if waitErr != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: the run failed: %v\n", waitErr)
		return signalCode(1)
	}
	raw, err := fleet.Reports()
	if err != nil {
		fmt.Fprintf(stderr, "vegaload coordinate: %v\n", err)
		return 1
	}
	results, err := decodeResults(raw)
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
