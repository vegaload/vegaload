package main

import (
	"testing"
	"time"
)

func TestFailureWindow(t *testing.T) {
	w := &failureWindow{window: 30 * time.Second}
	var total, failed int64
	stoppedAt := time.Duration(0)
	// 500 users on a host that never answers: every request fails.
	for s := 1; s <= 40 && stoppedAt == 0; s++ {
		total, failed = total+500, failed+500
		if stop, why := w.observe(time.Duration(s)*time.Second, total, failed); stop {
			stoppedAt = time.Duration(s) * time.Second
			if why == "" {
				t.Fatal("a stop must say what it saw")
			}
		}
	}
	if stoppedAt < 30*time.Second || stoppedAt > 32*time.Second {
		t.Fatalf("stopped at %s, want at the end of the 30s window", stoppedAt)
	}
}

func TestFailureWindowLeavesAHealthyRunAlone(t *testing.T) {
	w := &failureWindow{window: 30 * time.Second}
	var total, failed int64
	for s := 1; s <= 120; s++ {
		total, failed = total+100, failed+4 // 4% errors
		if stop, _ := w.observe(time.Duration(s)*time.Second, total, failed); stop {
			t.Fatalf("stopped a run with 4%% errors at %ds", s)
		}
	}
}

func TestFailureWindowForgetsAnEarlyBadStretch(t *testing.T) {
	w := &failureWindow{window: 30 * time.Second}
	var total, failed int64
	for s := 1; s <= 20; s++ { // 20s of nothing but failures, then it recovers
		total, failed = total+100, failed+100
		if stop, _ := w.observe(time.Duration(s)*time.Second, total, failed); stop {
			t.Fatalf("stopped before the window was over, at %ds", s)
		}
	}
	for s := 21; s <= 90; s++ {
		total = total + 100
		if stop, _ := w.observe(time.Duration(s)*time.Second, total, failed); stop {
			t.Fatalf("stopped a recovered run at %ds", s)
		}
	}
}

func TestFailureWindowIgnoresAHandfulOfRequests(t *testing.T) {
	w := &failureWindow{window: 30 * time.Second}
	for s := 1; s <= 60; s++ {
		if stop, _ := w.observe(time.Duration(s)*time.Second, int64(s/20), int64(s/20)); stop {
			t.Fatal("a few failed calls are not a reason to stop")
		}
	}
}
