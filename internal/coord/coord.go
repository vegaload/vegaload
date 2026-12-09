// Package coord lets several `vegaload run` processes send one load test
// together, the way one process would: a coordinator (`vegaload
// coordinate`) and N workers (`vegaload run -coordinator URL`).
//
// The coordinator gives each worker its segment (worker i of N) when it
// joins, holds every worker until all N have joined, and then lets them all
// start at once. While they run, each worker sends a snapshot of its
// numbers once a second and reads back whether to stop; at the end it sends
// its full report. A worker that fails, or sends nothing for Silence,
// fails the whole run, and the others are told to stop.
//
// The package speaks HTTP and JSON and knows nothing about the engine or
// the report format: a snapshot and a report are opaque JSON here. The
// caller merges and judges them.
package coord

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// TokenEnv is the environment variable both sides read the shared token
// from. A token is never a flag, so it is not in a process list.
const TokenEnv = "VEGALOAD_COORDINATOR_TOKEN"

// Defaults of Config.
const (
	DefaultJoinTimeout = 5 * time.Minute
	DefaultSilence     = 15 * time.Second
	// ProgressInterval is how often a worker sends a snapshot.
	ProgressInterval = time.Second
)

// Paths of the protocol.
const (
	PathJoin     = "/v1/join"
	PathProgress = "/v1/progress"
	PathFinish   = "/v1/finish"
)

// JoinRequest is what a worker sends to join. Fingerprint identifies the
// test it runs (shape, target, scenario and data), so a worker started with
// other settings cannot join someone else's run.
type JoinRequest struct {
	Name        string        `json:"name"`
	Fingerprint string        `json:"fingerprint"`
	Executor    string        `json:"executor"`
	Planned     time.Duration `json:"planned_ns"`
	Version     string        `json:"version,omitempty"`
}

// JoinResponse is a worker's segment. It is sent when every worker has
// joined, which is the moment the run starts.
type JoinResponse struct {
	Index int    `json:"index"`
	Count int    `json:"count"`
	Error string `json:"error,omitempty"`
}

// ProgressRequest carries a worker's numbers so far.
type ProgressRequest struct {
	Name   string          `json:"name"`
	Result json.RawMessage `json:"result,omitempty"`
}

// ProgressResponse tells a worker whether to stop, and why.
type ProgressResponse struct {
	Stop bool `json:"stop"`
	// Failed says the run as a whole failed, not just stopped early.
	Failed bool   `json:"failed,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// FinishRequest is a worker's last message: its report, or why it has none.
type FinishRequest struct {
	Name   string          `json:"name"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

// Config is the coordinator's settings.
type Config struct {
	Workers     int
	Token       string
	JoinTimeout time.Duration
	Silence     time.Duration
}

type worker struct {
	index    int
	last     time.Time
	snapshot json.RawMessage
	final    json.RawMessage
	finished bool
}

// Server is the coordinator's state and its HTTP handler.
type Server struct {
	cfg Config
	now func() time.Time

	mu          sync.Mutex
	workers     map[string]*worker
	fingerprint string
	executor    string
	planned     time.Duration
	startedAt   time.Time
	started     chan struct{}
	stopped     chan struct{}
	stopReason  string
	failure     error
	done        chan struct{}
	finished    int
}

// NewServer returns a coordinator for cfg.Workers workers. Call Watch to
// enforce the join timeout and the silence limit.
func NewServer(cfg Config) *Server {
	if cfg.JoinTimeout <= 0 {
		cfg.JoinTimeout = DefaultJoinTimeout
	}
	if cfg.Silence <= 0 {
		cfg.Silence = DefaultSilence
	}
	return &Server{
		cfg:     cfg,
		now:     time.Now,
		workers: map[string]*worker{},
		started: make(chan struct{}),
		stopped: make(chan struct{}),
		done:    make(chan struct{}),
	}
}

// Started is closed when every worker has joined and the run begins.
func (s *Server) Started() <-chan struct{} { return s.started }

// Stopped is closed when the run is told to stop early, by Stop or Fail.
func (s *Server) Stopped() <-chan struct{} { return s.stopped }

// Done is closed when every worker has sent its last message.
func (s *Server) Done() <-chan struct{} { return s.done }

// StartedAt is when the run began. It is zero before Started is closed.
func (s *Server) StartedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startedAt
}

// Plan is the executor name and planned length the workers reported.
func (s *Server) Plan() (executor string, planned time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.executor, s.planned
}

// Stop tells every worker to stop and send its report. The run itself has
// not failed: this is an early end, such as a broken threshold.
func (s *Server) Stop(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked(reason)
}

// Fail ends the run as failed: every worker is told to stop, and Failure
// returns err.
func (s *Server) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure == nil {
		s.failure = err
	}
	s.stopLocked(err.Error())
}

func (s *Server) stopLocked(reason string) {
	if s.stopReason != "" {
		return
	}
	s.stopReason = reason
	close(s.stopped)
}

// Failure is why the run failed, or nil.
func (s *Server) Failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure
}

// Snapshots returns each worker's latest snapshot, for the ones that sent one.
func (s *Server) Snapshots() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []json.RawMessage
	for _, w := range s.byIndex() {
		if w.final != nil {
			out = append(out, w.final)
		} else if w.snapshot != nil {
			out = append(out, w.snapshot)
		}
	}
	return out
}

// Results returns every worker's report, in segment order.
func (s *Server) Results() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []json.RawMessage
	for _, w := range s.byIndex() {
		if w.final != nil {
			out = append(out, w.final)
		}
	}
	return out
}

func (s *Server) byIndex() []*worker {
	ws := make([]*worker, len(s.workers))
	for _, w := range s.workers {
		ws[w.index-1] = w
	}
	return ws
}

// Watch fails the run when not every worker joins within the join timeout,
// or when a running worker sends nothing for the silence limit. It returns
// when the run is done, or when stop is closed.
func (s *Server) Watch(stop <-chan struct{}) {
	joinBy := time.NewTimer(s.cfg.JoinTimeout)
	defer joinBy.Stop()
	select {
	case <-s.started:
	case <-s.done:
		return
	case <-stop:
		return
	case <-joinBy.C:
		s.mu.Lock()
		n := len(s.workers)
		s.mu.Unlock()
		s.Fail(fmt.Errorf("only %d of %d workers joined within %s", n, s.cfg.Workers, s.cfg.JoinTimeout))
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-stop:
			return
		case <-tick.C:
			s.checkSilence()
		}
	}
}

func (s *Server) checkSilence() {
	s.mu.Lock()
	var silent string
	now := s.now()
	for name, w := range s.workers {
		if !w.finished && now.Sub(w.last) > s.cfg.Silence {
			silent = name
			break
		}
	}
	s.mu.Unlock()
	if silent != "" {
		s.Fail(fmt.Errorf("worker %s sent nothing for %s", silent, s.cfg.Silence))
	}
}

// Handler serves the protocol.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(PathJoin, s.authorized(s.handleJoin))
	mux.HandleFunc(PathProgress, s.authorized(s.handleProgress))
	mux.HandleFunc(PathFinish, s.authorized(s.handleFinish))
	return mux
}

func (s *Server) authorized(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, errorBody{"want POST"})
			return
		}
		if s.cfg.Token != "" {
			want := "Bearer " + s.cfg.Token
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
				writeJSON(w, http.StatusUnauthorized, errorBody{"wrong or missing token (" + TokenEnv + ")"})
				return
			}
		}
		h(w, r)
	}
}

// maxBody caps one message. A report with 500 endpoint rows and their
// histograms stays well under it.
const maxBody = 64 << 20

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{"bad request: " + err.Error()})
		return false
	}
	return true
}

func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) {
	var req JoinRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{"a worker needs a name"})
		return
	}
	idx, status, err := s.join(req)
	if err != nil {
		writeJSON(w, status, JoinResponse{Error: err.Error()})
		return
	}
	select {
	case <-s.started:
		writeJSON(w, http.StatusOK, JoinResponse{Index: idx, Count: s.cfg.Workers})
	case <-s.stopped:
		writeJSON(w, http.StatusGone, JoinResponse{Error: "the run was stopped: " + s.reason()})
	case <-r.Context().Done():
	}
}

func (s *Server) join(req JoinRequest) (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopReason != "" {
		return 0, http.StatusGone, fmt.Errorf("the run was stopped: %s", s.stopReason)
	}
	if s.fingerprint == "" {
		s.fingerprint, s.executor, s.planned = req.Fingerprint, req.Executor, req.Planned
	} else if req.Fingerprint != s.fingerprint {
		err := fmt.Errorf("worker %s runs a different test from the first worker: every worker needs the same scenario, data files, target and load shape", req.Name)
		s.failure = err
		s.stopLocked(err.Error())
		return 0, http.StatusConflict, err
	}
	if wk, ok := s.workers[req.Name]; ok {
		// A worker whose connection dropped joins again under its name.
		wk.last = s.now()
		return wk.index, 0, nil
	}
	if len(s.workers) == s.cfg.Workers {
		return 0, http.StatusConflict, fmt.Errorf("the run already has its %d workers", s.cfg.Workers)
	}
	idx := len(s.workers) + 1
	s.workers[req.Name] = &worker{index: idx, last: s.now()}
	if idx == s.cfg.Workers {
		s.startedAt = s.now()
		for _, wk := range s.workers {
			wk.last = s.startedAt
		}
		close(s.started)
	}
	return idx, 0, nil
}

func (s *Server) reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopReason
}

func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	var req ProgressRequest
	if !decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	wk, ok := s.workers[req.Name]
	if ok {
		wk.last = s.now()
		if len(req.Result) > 0 {
			wk.snapshot = req.Result
		}
	}
	resp := ProgressResponse{Stop: s.stopReason != "", Failed: s.failure != nil, Reason: s.stopReason}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, ProgressResponse{Stop: true, Error: "worker " + req.Name + " has not joined this run"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleFinish(w http.ResponseWriter, r *http.Request) {
	var req FinishRequest
	if !decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	wk, ok := s.workers[req.Name]
	if !ok {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, errorBody{"worker " + req.Name + " has not joined this run"})
		return
	}
	if !wk.finished {
		wk.finished = true
		wk.last = s.now()
		s.finished++
		switch {
		case req.Error != "":
			err := fmt.Errorf("worker %s failed: %s", req.Name, req.Error)
			if s.failure == nil {
				s.failure = err
			}
			s.stopLocked(err.Error())
		case len(req.Result) == 0:
			err := fmt.Errorf("worker %s sent no report", req.Name)
			if s.failure == nil {
				s.failure = err
			}
			s.stopLocked(err.Error())
		default:
			wk.final = req.Result
		}
		if s.finished == s.cfg.Workers {
			close(s.done)
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, struct{}{})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ErrRefused is a coordinator's answer that retrying cannot change: a wrong
// token, a different test, a full or stopped run.
var ErrRefused = errors.New("refused by the coordinator")
