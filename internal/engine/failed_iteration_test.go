package engine

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Most engine tests make iterations fail on purpose and count how many ran, so they run without the pause.
func TestMain(m *testing.M) {
	MinFailedIterationTime = 0
	os.Exit(m.Run())
}

// A VU whose iteration fails at once must not loop at full speed: it waits out MinFailedIterationTime.
func TestRunVU_FailedIterationsAreNotATightLoop(t *testing.T) {
	MinFailedIterationTime = 100 * time.Millisecond
	defer func() { MinFailedIterationTime = 0 }()

	var calls atomic.Int64
	iter := func(context.Context) error { calls.Add(1); return errors.New("boom") }
	ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
	defer cancel()
	runVU(ctx, 0, iter, NewSummary())

	// About 5 in 450ms at 100ms apiece; a tight loop would make millions.
	if n := calls.Load(); n < 3 || n > 6 {
		t.Fatalf("a failing VU ran %d iterations in 450ms, want about 5", n)
	}
}

// A successful iteration, and one that already took longer than the minimum, are not delayed.
func TestRunVU_SuccessIsNotDelayed(t *testing.T) {
	MinFailedIterationTime = 200 * time.Millisecond
	defer func() { MinFailedIterationTime = 0 }()

	var calls atomic.Int64
	iter := func(context.Context) error { calls.Add(1); return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	runVU(ctx, 0, iter, NewSummary())
	if n := calls.Load(); n < 50 {
		t.Fatalf("successful iterations were slowed: %d in 100ms", n)
	}
}

// Stop must not wait for the pause.
func TestRunVU_PauseEndsWithTheRun(t *testing.T) {
	MinFailedIterationTime = 10 * time.Second
	defer func() { MinFailedIterationTime = 0 }()

	iter := func(context.Context) error { return errors.New("boom") }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runVU(ctx, 0, iter, NewSummary()); close(done) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the pause after a failed iteration delayed the stop")
	}
}
