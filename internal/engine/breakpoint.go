package engine

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vegaload/vegaload/internal/hist"
)

// Defaults for a Breakpoint that leaves its limits at zero.
const (
	DefaultBreakErrorRate = 0.05
	DefaultBreakP95       = 5 * time.Second
)

// Breakpoint adds users in steps until the application breaks. It starts
// at StartVUs and holds each step for StepDuration, then adds StepVUs
// more, up to MaxVUs. Every step is judged on its own numbers once it ends:
// it is broken when its error rate is above MaxErrorRate, its p95 latency
// is above MaxP95, or nothing completed in it. The run stops at the first
// broken step, so it ends as soon as the breaking point is known, and it
// ends at MaxVUs at the latest.
//
// Only iterations that started inside a step count for it, so a slow
// answer to a lighter step never makes the next one look broken.
type Breakpoint struct {
	StartVUs     int
	StepVUs      int
	MaxVUs       int
	StepDuration time.Duration
	// MaxErrorRate is a fraction (0.05 is 5%). Zero means DefaultBreakErrorRate.
	MaxErrorRate float64
	// MaxP95 is the p95 latency a healthy step stays under. Zero means
	// DefaultBreakP95.
	MaxP95 time.Duration

	mu      sync.Mutex
	outcome BreakpointOutcome
}

// BreakpointStep is what one step measured, from the iterations that
// started in it.
type BreakpointStep struct {
	Step      int           `json:"step"`
	VUs       int           `json:"vus"`
	Duration  time.Duration `json:"duration_ns"`
	Requests  int64         `json:"requests"`
	Failed    int64         `json:"failed"`
	ErrorRate float64       `json:"error_rate"`
	RPS       float64       `json:"rps"`
	P95       time.Duration `json:"p95_ns"`
	Broken    bool          `json:"broken"`
	// Reason says why the step is broken. It is empty for a healthy step.
	Reason string `json:"reason,omitempty"`
}

// BreakpointOutcome is every step that was judged, in order. Broke is
// true when the run stopped at a broken step, which is then the last one
// in Steps; it is false when MaxVUs was reached with every step healthy
// or the run was stopped first.
type BreakpointOutcome struct {
	Steps []BreakpointStep
	Broke bool
}

// Name implements Executor.
func (b *Breakpoint) Name() string { return "breakpoint" }

// stepCount is how many steps the run has at most.
func (b *Breakpoint) stepCount() int {
	if b.StepVUs <= 0 || b.MaxVUs <= b.StartVUs {
		return 1
	}
	return (b.MaxVUs-b.StartVUs+b.StepVUs-1)/b.StepVUs + 1
}

// vusAt is the VU count of step i, never above MaxVUs.
func (b *Breakpoint) vusAt(i int) int {
	return min(b.StartVUs+i*b.StepVUs, b.MaxVUs)
}

// Duration implements Executor: the longest the run can take. It is
// shorter when a step breaks.
func (b *Breakpoint) Duration() time.Duration {
	return time.Duration(b.stepCount()) * b.StepDuration
}

// Validate says what is wrong with the shape, if anything.
func (b *Breakpoint) Validate() error {
	switch {
	case b.StartVUs < 1:
		return fmt.Errorf("-start-vus %d: want at least 1", b.StartVUs)
	case b.StepVUs < 1:
		return fmt.Errorf("-step-vus %d: want at least 1 (the users added at each step)", b.StepVUs)
	case b.StepDuration <= 0:
		return fmt.Errorf("-step-duration %s: want a positive duration", b.StepDuration)
	case b.MaxVUs < b.StartVUs:
		return fmt.Errorf("-max-vus %d is below -start-vus %d", b.MaxVUs, b.StartVUs)
	case b.MaxErrorRate < 0 || b.MaxErrorRate > 1:
		return fmt.Errorf("-break-error-rate %g: want a fraction from 0 to 1", b.MaxErrorRate)
	case b.MaxP95 < 0:
		return fmt.Errorf("-break-p95 %s: want a positive duration", b.MaxP95)
	}
	return nil
}

// Outcome returns the steps judged so far. It is complete once Run has
// returned.
func (b *Breakpoint) Outcome() BreakpointOutcome {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.outcome
	out.Steps = append([]BreakpointStep(nil), b.outcome.Steps...)
	return out
}

// stepTally collects one step's iterations.
type stepTally struct {
	start  time.Time
	mu     sync.Mutex
	h      *hist.Histogram
	failed int64
}

// breakpointRecorder gives each finished iteration to the step it started
// in, then to the run's own recorder. It passes the optional trackers on.
type breakpointRecorder struct {
	rec Recorder
	cur atomic.Pointer[stepTally]
}

func (r *breakpointRecorder) Record(res IterationResult) {
	r.rec.Record(res)
	if res.Dropped {
		return
	}
	t := r.cur.Load()
	if t == nil || res.Start.Before(t.start) {
		return
	}
	t.mu.Lock()
	t.h.Add(res.Duration)
	if res.Err != nil {
		t.failed++
	}
	t.mu.Unlock()
}

func (r *breakpointRecorder) Begin(start time.Time) {
	if tr, ok := r.rec.(IterationTracker); ok {
		tr.Begin(start)
	}
}

func (r *breakpointRecorder) End(start time.Time) {
	if tr, ok := r.rec.(IterationTracker); ok {
		tr.End(start)
	}
}

func (r *breakpointRecorder) VUStarted() { vuTracking(r.rec).VUStarted() }
func (r *breakpointRecorder) VUStopped() { vuTracking(r.rec).VUStopped() }

// judge turns a step's tally into its verdict.
func (b *Breakpoint) judge(i int, t *stepTally, elapsed time.Duration) BreakpointStep {
	maxErr, maxP95 := b.MaxErrorRate, b.MaxP95
	if maxErr == 0 {
		maxErr = DefaultBreakErrorRate
	}
	if maxP95 == 0 {
		maxP95 = DefaultBreakP95
	}
	t.mu.Lock()
	n, failed, p95 := t.h.Count(), t.failed, t.h.Percentile(95)
	t.mu.Unlock()

	s := BreakpointStep{Step: i + 1, VUs: b.vusAt(i), Duration: elapsed, Requests: n, Failed: failed, P95: p95}
	if n > 0 {
		s.ErrorRate = float64(failed) / float64(n)
	}
	if elapsed > 0 {
		s.RPS = float64(n) / elapsed.Seconds()
	}
	switch {
	case n == 0:
		s.Broken, s.Reason = true, "no request completed"
	case s.ErrorRate > maxErr:
		s.Broken, s.Reason = true, fmt.Sprintf("error rate %.1f%% is above %.1f%%", s.ErrorRate*100, maxErr*100)
	case p95 > maxP95:
		s.Broken, s.Reason = true, fmt.Sprintf("p95 %s is above %s", p95.Round(time.Millisecond), maxP95)
	}
	return s
}

// Run implements Executor.
func (b *Breakpoint) Run(ctx context.Context, iter IterationFunc, rec Recorder) error {
	if err := b.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	b.outcome = BreakpointOutcome{}
	b.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var step atomic.Int32
	br := &breakpointRecorder{rec: rec}
	judged := make(chan struct{})
	go func() {
		defer close(judged)
		for i := 0; i < b.stepCount(); i++ {
			t := &stepTally{start: time.Now(), h: hist.New()}
			step.Store(int32(i))
			br.cur.Store(t)
			select {
			case <-ctx.Done():
				return
			case <-time.After(b.StepDuration):
			}
			s := b.judge(i, t, time.Since(t.start))
			b.mu.Lock()
			b.outcome.Steps = append(b.outcome.Steps, s)
			b.outcome.Broke = s.Broken
			b.mu.Unlock()
			if s.Broken {
				cancel()
				return
			}
		}
		// The last step was healthy: MaxVUs is reached, so the run is over.
		cancel()
	}()

	err := runScaled(ctx, b.Duration()+time.Second, func(time.Duration) int { return b.vusAt(int(step.Load())) }, iter, br)
	cancel()
	<-judged
	return err
}
