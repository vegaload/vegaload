package main

import (
	"fmt"
	"io"
	"time"

	"github.com/vegaload/vegaload/internal/engine"
	"github.com/vegaload/vegaload/internal/report"
)

// newBreakpoint builds the breakpoint executor from cfg's flags. Without
// -start-vus the first step has -step-vus users, and without -max-vus the
// run climbs to -cap-vus, so it always ends at the first broken step or at
// the cap.
func newBreakpoint(cfg *runConfig) (*engine.Breakpoint, error) {
	b := &engine.Breakpoint{
		StartVUs:     cfg.StartVUs,
		StepVUs:      cfg.StepVUs,
		MaxVUs:       cfg.MaxVUs,
		StepDuration: cfg.StepDuration,
		MaxErrorRate: cfg.BreakErrorRate,
		MaxP95:       cfg.BreakP95,
	}
	if b.StartVUs == 0 {
		b.StartVUs = b.StepVUs
	}
	if b.MaxVUs == 0 {
		b.MaxVUs = cfg.Limits.MaxVUs
	}
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("-executor breakpoint: %w", err)
	}
	return b, nil
}

// applyBreakpoint records a breakpoint run's steps on its result.
func applyBreakpoint(ex engine.Executor, result *report.Result) {
	b, ok := ex.(*engine.Breakpoint)
	if !ok {
		return
	}
	out := b.Outcome()
	br := &report.BreakpointResult{MaxErrorRate: b.MaxErrorRate, MaxP95: b.MaxP95}
	if br.MaxErrorRate == 0 {
		br.MaxErrorRate = engine.DefaultBreakErrorRate
	}
	if br.MaxP95 == 0 {
		br.MaxP95 = engine.DefaultBreakP95
	}
	var requests int64
	var survived *report.BreakpointSurvived
	for _, s := range out.Steps {
		step := report.BreakpointStep(s)
		br.Steps = append(br.Steps, step)
		if s.Broken {
			cp := step
			br.Broke, br.BrokeBecause = &cp, s.Reason
			break
		}
		requests += s.Requests
		if survived == nil {
			survived = &report.BreakpointSurvived{}
		}
		survived.VUs, survived.RPS, survived.Requests = s.VUs, s.RPS, requests
		survived.PeakRPS = max(survived.PeakRPS, s.RPS)
	}
	br.Survived = survived
	result.Breakpoint = br
}

// printBreakpoint writes the breakpoint block of the text summary.
func printBreakpoint(w io.Writer, r *report.Result) {
	b := r.Breakpoint
	if b == nil {
		return
	}
	fmt.Fprintf(w, "\nbreakpoint (a step is broken above %.1f%% errors or p95 %s)\n", b.MaxErrorRate*100, b.MaxP95)
	fmt.Fprintf(w, "  %4s  %6s  %9s  %9s  %8s  %10s\n", "step", "vus", "requests", "rps", "errors", "p95")
	for _, s := range b.Steps {
		mark := ""
		if s.Broken {
			mark = "  BROKEN"
		}
		fmt.Fprintf(w, "  %4d  %6d  %9d  %9.1f  %7.2f%%  %10s%s\n", s.Step, s.VUs, s.Requests, s.RPS, s.ErrorRate*100, s.P95.Round(time.Microsecond), mark)
	}
	switch {
	case b.Survived != nil && b.Broke != nil:
		fmt.Fprintf(w, "  survived: %d VUs at %.1f RPS (peak %.1f RPS), %d requests before the break\n", b.Survived.VUs, b.Survived.RPS, b.Survived.PeakRPS, b.Survived.Requests)
		fmt.Fprintf(w, "  broke at: %d VUs, %.1f RPS: %s\n", b.Broke.VUs, b.Broke.RPS, b.BrokeBecause)
	case b.Broke != nil:
		fmt.Fprintf(w, "  broke at: %d VUs on the first step: %s\n", b.Broke.VUs, b.BrokeBecause)
	case b.Survived != nil:
		fmt.Fprintf(w, "  no breaking point found: survived %d VUs at %.1f RPS (peak %.1f RPS), %d requests. Raise -max-vus to go further\n", b.Survived.VUs, b.Survived.RPS, b.Survived.PeakRPS, b.Survived.Requests)
	default:
		fmt.Fprintln(w, "  stopped before the first step finished: no step was judged")
	}
}
