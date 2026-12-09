// Package control lets one process drive several `vegaload run` workers
// as one load test, with no state of its own that matters.
//
// The model is the reverse of a coordinator that workers join. Each worker
// is started on its own, with its own segment, and waits paused behind a
// small HTTP control API. A controller (`vegaload coordinate`) finds the
// workers, waits until every one is ready, tells them all to start at the
// same moment, watches them, and collects their reports. Because every
// worker keeps its own state (phase, segment, start time, snapshot and
// report), a controller that restarts rebuilds the whole picture from the
// workers' /v1/status and carries on. A worker never needs the controller to
// be up first, so no start order has to be managed.
//
// The package speaks HTTP and JSON and knows nothing about the engine or
// the report format: a snapshot and a report are opaque JSON here.
package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// TokenEnv is the environment variable both sides read the shared token
// from. A token is never a flag, so it is not in a process list.
const TokenEnv = "VEGALOAD_CONTROL_TOKEN"

// Paths of the protocol.
const (
	PathStatus  = "/v1/status"
	PathStart   = "/v1/start"
	PathStop    = "/v1/stop"
	PathReport  = "/v1/report"
	PathRelease = "/v1/release"
)

// Phase is where a worker is in its life.
type Phase string

const (
	// PhaseWaiting is a worker still setting up. It is not ready yet.
	PhaseWaiting Phase = "waiting"
	// PhaseReady is a worker paused with its segment applied, waiting to start.
	PhaseReady Phase = "ready"
	// PhaseRunning is a worker sending load.
	PhaseRunning Phase = "running"
	// PhaseDone is a worker with its report.
	PhaseDone Phase = "done"
	// PhaseFailed is a worker that ended without a report.
	PhaseFailed Phase = "failed"
)

// Terminal reports whether a worker in p will do nothing more.
func (p Phase) Terminal() bool { return p == PhaseDone || p == PhaseFailed }

// Info is what a worker knows about its part of the test. It never changes.
type Info struct {
	Index       int           `json:"index"`
	Count       int           `json:"count"`
	Fingerprint string        `json:"fingerprint"`
	Executor    string        `json:"executor"`
	Planned     time.Duration `json:"planned_ns"`
	Version     string        `json:"version,omitempty"`
}

// Status is a worker's answer to GET /v1/status.
type Status struct {
	Info
	// Boot is a random id for this process. A controller that sees it
	// change knows the worker restarted, and so lost its part of the run.
	Boot  string `json:"boot"`
	Phase Phase  `json:"phase"`
	// Now is the worker's clock, so a controller can start every worker at
	// the same real moment even when their clocks differ.
	Now time.Time `json:"now"`
	// StartAt is when the run starts (or started). Zero before then.
	StartAt    time.Time       `json:"start_at,omitempty"`
	StopReason string          `json:"stop_reason,omitempty"`
	Failed     bool            `json:"failed,omitempty"`
	Error      string          `json:"error,omitempty"`
	Snapshot   json.RawMessage `json:"snapshot,omitempty"`
}

// StartRequest is the body of POST /v1/start.
type StartRequest struct {
	StartAt time.Time `json:"start_at"`
}

// StopRequest is the body of POST /v1/stop. Failed says the run as a whole
// failed, not just ended early (for example on a broken threshold).
type StopRequest struct {
	Reason string `json:"reason"`
	Failed bool   `json:"failed,omitempty"`
}

// ReportResponse is the body of GET /v1/report: the report, or why there is
// none.
type ReportResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

// ErrStopped is returned by WaitStart when the worker was stopped before it
// started.
var ErrStopped = errors.New("the run was stopped before it started")

// maxStartAhead is how far ahead a start may be set.
const maxStartAhead = 10 * time.Minute

// snapshotCache is how long a snapshot is reused, so a controller that
// polls often does not make the worker recompute its numbers each time.
const snapshotCache = 500 * time.Millisecond

// Worker is the worker's state and its HTTP handler.
type Worker struct {
	token string
	info  Info
	boot  string
	now   func() time.Time

	mu         sync.Mutex
	phase      Phase
	startAt    time.Time
	startCh    chan struct{} // closed when a start is accepted
	stopCh     chan struct{} // closed when a stop is accepted
	stopReason string
	failed     bool
	snapshot   func() json.RawMessage
	cancel     context.CancelFunc
	cached     json.RawMessage
	cachedAt   time.Time
	result     json.RawMessage
	errText    string
	releaseCh  chan struct{}
	released   bool
}

// NewWorker returns a worker that is not ready yet. token may be empty.
func NewWorker(token string, info Info) *Worker {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &Worker{
		token:     token,
		info:      info,
		boot:      hex.EncodeToString(b[:]),
		now:       time.Now,
		phase:     PhaseWaiting,
		startCh:   make(chan struct{}),
		stopCh:    make(chan struct{}),
		releaseCh: make(chan struct{}),
	}
}

// Info is the worker's segment and test.
func (w *Worker) Info() Info { return w.info }

// Ready marks the worker paused and ready to start.
func (w *Worker) Ready() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.phase == PhaseWaiting {
		w.phase = PhaseReady
	}
}

// WaitStart blocks until a controller accepts a start, and returns when
// the run begins. It returns ErrStopped when the worker is stopped first,
// and ctx's error when ctx ends first.
func (w *Worker) WaitStart(ctx context.Context) (time.Time, error) {
	select {
	case <-w.startCh:
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.startAt, nil
	case <-w.stopCh:
		return time.Time{}, ErrStopped
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
}

// Attach marks the worker running. snapshot returns the numbers so far, and
// cancel ends the run, which is how a stop reaches it. The returned function
// detaches both. A stop that came before Attach cancels at once.
func (w *Worker) Attach(snapshot func() json.RawMessage, cancel context.CancelFunc) (detach func()) {
	w.mu.Lock()
	w.phase = PhaseRunning
	w.snapshot = snapshot
	w.cancel = cancel
	stopped := w.stopReason != ""
	w.mu.Unlock()
	if stopped {
		cancel()
	}
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.snapshot = nil
		w.cancel = nil
	}
}

// StopCh is closed when the worker is stopped.
func (w *Worker) StopCh() <-chan struct{} { return w.stopCh }

// Stopped says whether the worker was told to stop, and why. failed is true
// when the run as a whole failed.
func (w *Worker) Stopped() (reason string, failed, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopReason, w.failed, w.stopReason != ""
}

// Stop stops the worker as a controller would. It is how a worker ends
// itself on a signal.
func (w *Worker) Stop(reason string, failed bool) {
	w.mu.Lock()
	cancel := w.stopLocked(reason, failed)
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (w *Worker) stopLocked(reason string, failed bool) context.CancelFunc {
	if w.stopReason != "" {
		if failed {
			w.failed = true
		}
		return nil
	}
	if reason == "" {
		reason = "stopped"
	}
	w.stopReason, w.failed = reason, failed
	close(w.stopCh)
	return w.cancel
}

// Finish records the worker's report, or why it has none, and moves it to
// done or failed. A controller can read it until it releases the worker.
func (w *Worker) Finish(result json.RawMessage, errText string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snapshot, w.cancel = nil, nil
	if len(result) > 0 && errText == "" {
		w.result = result
		w.phase = PhaseDone
		return
	}
	if errText == "" {
		errText = "the run ended without a report"
	}
	w.errText = errText
	w.phase = PhaseFailed
}

// WaitRelease blocks until a controller releases the worker, or ctx ends.
func (w *Worker) WaitRelease(ctx context.Context) bool {
	select {
	case <-w.releaseCh:
		return true
	case <-ctx.Done():
		return false
	}
}

// Handler serves the protocol.
func (w *Worker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(PathStatus, w.authorized(http.MethodGet, w.handleStatus))
	mux.HandleFunc(PathStart, w.authorized(http.MethodPost, w.handleStart))
	mux.HandleFunc(PathStop, w.authorized(http.MethodPost, w.handleStop))
	mux.HandleFunc(PathReport, w.authorized(http.MethodGet, w.handleReport))
	mux.HandleFunc(PathRelease, w.authorized(http.MethodPost, w.handleRelease))
	return mux
}

func (w *Worker) authorized(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			writeJSON(rw, http.StatusMethodNotAllowed, errorBody{"want " + method})
			return
		}
		if w.token != "" {
			want := "Bearer " + w.token
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
				writeJSON(rw, http.StatusUnauthorized, errorBody{"wrong or missing token (" + TokenEnv + ")"})
				return
			}
		}
		h(rw, r)
	}
}

// maxBody caps one request.
const maxBody = 1 << 20

func (w *Worker) handleStatus(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	st := Status{
		Info: w.info, Boot: w.boot, Phase: w.phase, Now: w.now(), StartAt: w.startAt,
		StopReason: w.stopReason, Failed: w.failed, Error: w.errText,
	}
	snap := w.snapshot
	cached, cachedAt := w.cached, w.cachedAt
	w.mu.Unlock()
	if snap != nil {
		if cached == nil || w.now().Sub(cachedAt) > snapshotCache {
			cached = snap()
			w.mu.Lock()
			w.cached, w.cachedAt = cached, w.now()
			w.mu.Unlock()
		}
		st.Snapshot = cached
	}
	writeJSON(rw, http.StatusOK, st)
}

func (w *Worker) handleStart(rw http.ResponseWriter, r *http.Request) {
	var req StartRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxBody)).Decode(&req); err != nil {
		writeJSON(rw, http.StatusBadRequest, errorBody{"bad request: " + err.Error()})
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// A start is idempotent: a controller that restarted, or whose answer
	// was lost, asks again and gets the time the worker already has.
	if !w.startAt.IsZero() {
		writeJSON(rw, http.StatusOK, StartRequest{StartAt: w.startAt})
		return
	}
	if w.stopReason != "" {
		writeJSON(rw, http.StatusGone, errorBody{"the run was stopped: " + w.stopReason})
		return
	}
	if w.phase != PhaseReady {
		writeJSON(rw, http.StatusConflict, errorBody{"the worker is " + string(w.phase) + ", not ready"})
		return
	}
	at := req.StartAt
	if at.IsZero() {
		at = w.now()
	}
	if at.After(w.now().Add(maxStartAhead)) {
		writeJSON(rw, http.StatusBadRequest, errorBody{"start_at is more than " + maxStartAhead.String() + " away"})
		return
	}
	w.startAt = at
	close(w.startCh)
	writeJSON(rw, http.StatusOK, StartRequest{StartAt: at})
}

func (w *Worker) handleStop(rw http.ResponseWriter, r *http.Request) {
	var req StopRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxBody)).Decode(&req); err != nil {
		writeJSON(rw, http.StatusBadRequest, errorBody{"bad request: " + err.Error()})
		return
	}
	w.Stop(req.Reason, req.Failed)
	writeJSON(rw, http.StatusOK, struct{}{})
}

func (w *Worker) handleReport(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	phase, result, errText := w.phase, w.result, w.errText
	w.mu.Unlock()
	switch {
	case !phase.Terminal():
		writeJSON(rw, http.StatusTooEarly, errorBody{"the worker is " + string(phase) + ", so it has no report yet"})
	default:
		writeJSON(rw, http.StatusOK, ReportResponse{Result: result, Error: errText})
	}
}

func (w *Worker) handleRelease(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	if !w.released {
		w.released = true
		close(w.releaseCh)
	}
	w.mu.Unlock()
	writeJSON(rw, http.StatusOK, struct{}{})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// String is a short description for logs.
func (i Info) String() string { return fmt.Sprintf("worker %d of %d", i.Index, i.Count) }
