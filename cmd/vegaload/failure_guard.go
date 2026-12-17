package main

import (
	"context"
	"fmt"
	"time"

	"github.com/vegaload/vegaload/internal/report"
)

// Defaults of -stop-on-failures.
const (
	// defaultStopOnFailures is how long almost every request may fail before the run is stopped.
	defaultStopOnFailures = 30 * time.Second
	// failureStopRate is "almost every": the share of requests in the window that must have failed.
	failureStopRate = 0.95
	// failureStopMinRequests keeps a handful of calls from deciding it.
	failureStopMinRequests = 20
	// failureStopName is the name the stop is reported under. It is not a threshold the user wrote.
	failureStopName = "failure safety stop"
)

// failureWindow judges the last `window` of a run from the cumulative request and failure counts, looked at once a
// second. It stops a run that is only sending failures (a host that does not resolve, a service that is down) so it
// does not run on, counting nothing but errors.
type failureWindow struct {
	window  time.Duration
	samples []failureSample
}

type failureSample struct {
	at            time.Duration
	total, failed int64
}

// observe adds the counts at elapsed time `at` and reports whether the run should stop, with what it saw.
func (w *failureWindow) observe(at time.Duration, total, failed int64) (bool, string) {
	w.samples = append(w.samples, failureSample{at, total, failed})
	// Keep one sample at or before the start of the window.
	for len(w.samples) > 2 && w.samples[1].at <= at-w.window {
		w.samples = w.samples[1:]
	}
	first := w.samples[0]
	if at-first.at < w.window {
		return false, ""
	}
	requests, bad := total-first.total, failed-first.failed
	if requests < failureStopMinRequests || float64(bad) < failureStopRate*float64(requests) {
		return false, ""
	}
	return true, fmt.Sprintf("%.0f%% of %d requests failed in the last %s", 100*float64(bad)/float64(requests), requests, w.window.Round(time.Second))
}

// watchFailures looks at the run every second until stop is closed, and cancels it when almost every request has
// failed for the whole window. It returns what it saw, or nil when the run ended first.
func watchFailures(window time.Duration, snapshot func(time.Duration) *report.Result, start time.Time, stop <-chan struct{}, cancel context.CancelFunc) *report.AbortInfo {
	w := &failureWindow{window: window}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return nil
		case <-tick.C:
		}
		elapsed := time.Since(start)
		res := snapshot(elapsed)
		if res == nil {
			continue
		}
		if stopNow, observed := w.observe(elapsed, res.Total, res.Failed); stopNow {
			cancel()
			return &report.AbortInfo{Threshold: failureStopName, Observed: observed, At: elapsed}
		}
	}
}
