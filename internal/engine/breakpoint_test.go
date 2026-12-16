package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// capped fails every iteration while more than limit run at once, the way
// a server with a fixed capacity starts refusing.
func capped(limit int64) IterationFunc {
	var inflight atomic.Int64
	return func(ctx context.Context) error {
		defer inflight.Add(-1)
		if inflight.Add(1) > limit {
			time.Sleep(time.Millisecond)
			return errors.New("busy")
		}
		time.Sleep(2 * time.Millisecond)
		return nil
	}
}

func TestBreakpoint_StopsAtFirstBrokenStep(t *testing.T) {
	b := &Breakpoint{StartVUs: 2, StepVUs: 2, MaxVUs: 20, StepDuration: 300 * time.Millisecond}
	if err := b.Run(context.Background(), capped(5), NewSummary()); err != nil {
		t.Fatal(err)
	}
	out := b.Outcome()
	if !out.Broke {
		t.Fatalf("want a broken step, got %+v", out.Steps)
	}
	last := out.Steps[len(out.Steps)-1]
	if !last.Broken || last.Reason == "" {
		t.Fatalf("last step should be broken with a reason: %+v", last)
	}
	// 2 and 4 VUs are within capacity; 6 is the first to exceed 5.
	if last.VUs != 6 || len(out.Steps) != 3 {
		t.Fatalf("want to stop at 6 VUs on step 3, got %d VUs on step %d", last.VUs, len(out.Steps))
	}
	for _, s := range out.Steps[:2] {
		if s.Broken || s.Requests == 0 || s.RPS <= 0 {
			t.Errorf("healthy step is wrong: %+v", s)
		}
	}
}

func TestBreakpoint_ReachesMaxWhenHealthy(t *testing.T) {
	b := &Breakpoint{StartVUs: 1, StepVUs: 2, MaxVUs: 5, StepDuration: 200 * time.Millisecond}
	if err := b.Run(context.Background(), capped(100), NewSummary()); err != nil {
		t.Fatal(err)
	}
	out := b.Outcome()
	if out.Broke || len(out.Steps) != 3 {
		t.Fatalf("want 3 healthy steps (1, 3, 5 VUs), got broke=%v steps=%d", out.Broke, len(out.Steps))
	}
	if out.Steps[2].VUs != 5 {
		t.Errorf("last step VUs = %d, want 5", out.Steps[2].VUs)
	}
}

func TestBreakpoint_StallIsBroken(t *testing.T) {
	b := &Breakpoint{StartVUs: 1, StepVUs: 1, MaxVUs: 3, StepDuration: 150 * time.Millisecond}
	stall := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	if err := b.Run(context.Background(), stall, NewSummary()); err != nil {
		t.Fatal(err)
	}
	out := b.Outcome()
	if !out.Broke || out.Steps[0].Reason != "no request completed" {
		t.Fatalf("a stalled step should be broken: %+v", out)
	}
}

func TestBreakpoint_P95Limit(t *testing.T) {
	b := &Breakpoint{StartVUs: 1, StepVUs: 1, MaxVUs: 2, StepDuration: 200 * time.Millisecond, MaxP95: 5 * time.Millisecond}
	slow := func(ctx context.Context) error { time.Sleep(20 * time.Millisecond); return nil }
	if err := b.Run(context.Background(), slow, NewSummary()); err != nil {
		t.Fatal(err)
	}
	out := b.Outcome()
	if !out.Broke || out.Steps[0].Broken == false {
		t.Fatalf("p95 over the limit should break the first step: %+v", out)
	}
}

func TestBreakpoint_Validate(t *testing.T) {
	good := func() *Breakpoint { return &Breakpoint{StartVUs: 1, StepVUs: 1, MaxVUs: 2, StepDuration: time.Second} }
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Breakpoint){
		"start":    func(b *Breakpoint) { b.StartVUs = 0 },
		"step":     func(b *Breakpoint) { b.StepVUs = 0 },
		"duration": func(b *Breakpoint) { b.StepDuration = 0 },
		"max":      func(b *Breakpoint) { b.MaxVUs = 0 },
		"rate":     func(b *Breakpoint) { b.MaxErrorRate = 1.5 },
	} {
		b := good()
		mut(b)
		if b.Validate() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestBreakpoint_Duration(t *testing.T) {
	b := &Breakpoint{StartVUs: 40, StepVUs: 40, MaxVUs: 200, StepDuration: 40 * time.Second}
	// 40, 80, 120, 160, 200
	if got := b.Duration(); got != 200*time.Second {
		t.Errorf("Duration = %v, want 200s", got)
	}
}

func TestBreakpoint_CtxCancelKeepsJudgedSteps(t *testing.T) {
	b := &Breakpoint{StartVUs: 1, StepVUs: 1, MaxVUs: 50, StepDuration: 100 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	if err := b.Run(ctx, capped(100), NewSummary()); err != nil {
		t.Fatal(err)
	}
	out := b.Outcome()
	if out.Broke || len(out.Steps) == 0 || len(out.Steps) > 3 {
		t.Fatalf("interrupted run: %+v", out)
	}
}
