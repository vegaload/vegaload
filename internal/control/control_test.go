package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func info(i, n int) Info {
	return Info{Index: i, Count: n, Fingerprint: "fp", Executor: "fixed-vus", Planned: time.Minute, Version: "t"}
}

// fakeWorker is a worker behind a test server. run drives it the way
// `vegaload run -paused` does: wait to be started, "run", then finish.
type fakeWorker struct {
	w   *Worker
	srv *httptest.Server
}

func newFake(t *testing.T, token string, in Info) *fakeWorker {
	t.Helper()
	w := NewWorker(token, in)
	srv := httptest.NewServer(w.Handler())
	t.Cleanup(srv.Close)
	return &fakeWorker{w: w, srv: srv}
}

func (f *fakeWorker) url() string { return f.srv.URL }

// run readies the worker, then runs for d once started, with numbers n.
func (f *fakeWorker) run(d time.Duration, n int) {
	f.w.Ready()
	go func() {
		at, err := f.w.WaitStart(context.Background())
		if err != nil {
			f.w.Finish(nil, err.Error())
			return
		}
		time.Sleep(at.Sub(f.w.now()))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		detach := f.w.Attach(func() json.RawMessage { return json.RawMessage(`{"total":1}`) }, cancel)
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
		detach()
		f.w.Finish(json.RawMessage(`{"total":`+string(rune('0'+n))+`}`), "")
	}()
}

func quick() FleetConfig {
	return FleetConfig{ReadyTimeout: 3 * time.Second, Silence: 600 * time.Millisecond, StartDelay: 200 * time.Millisecond, Poll: 50 * time.Millisecond}
}

func fleetOf(t *testing.T, cfg FleetConfig, token string, fs ...*fakeWorker) *Fleet {
	t.Helper()
	var urls []string
	for _, f := range fs {
		urls = append(urls, f.url())
	}
	fl, err := NewFleet(urls, token, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return fl
}

func TestFleet_StartsEveryWorkerTogetherAndCollects(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(300*time.Millisecond, 1)
	b.run(300*time.Millisecond, 2)
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	reports, err := f.Reports()
	if err != nil || len(reports) != 2 || string(reports[0]) != `{"total":1}` || string(reports[1]) != `{"total":2}` {
		t.Fatalf("reports = %s, err = %v", reports, err)
	}
	// Both started at the time the controller chose, give or take the clock
	// read.
	sa, sb := a.w.startAt, b.w.startAt
	if d := sa.Sub(sb); d > 50*time.Millisecond || d < -50*time.Millisecond {
		t.Fatalf("workers were told to start %s apart", d)
	}
}

func TestFleet_StartsEvenWhenAWorkersClockIsAnHourOff(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	b.w.now = func() time.Time { return time.Now().Add(time.Hour) }
	a.run(200*time.Millisecond, 1)
	b.run(200*time.Millisecond, 2)
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// On its own clock b's start is an hour later; on the real one it is the same.
	real := b.w.startAt.Add(-time.Hour)
	if d := real.Sub(a.w.startAt); d > 50*time.Millisecond || d < -50*time.Millisecond {
		t.Fatalf("with a skewed clock, b starts %s from a", d)
	}
	if err := f.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFleet_WaitsForALateWorker(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(100*time.Millisecond, 1)
	time.AfterFunc(700*time.Millisecond, func() { b.run(100*time.Millisecond, 2) })
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	began := time.Now()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(began) < 600*time.Millisecond {
		t.Fatalf("Prepare returned after %s, before the late worker was ready", time.Since(began))
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFleet_PrepareTimesOutNamingTheWorker(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(time.Millisecond, 1)
	cfg := quick()
	cfg.ReadyTimeout = 300 * time.Millisecond
	err := fleetOf(t, cfg, "", a, b).Prepare(context.Background())
	if err == nil || !strings.Contains(err.Error(), b.url()) || !strings.Contains(err.Error(), "still starting") {
		t.Fatalf("err = %v", err)
	}
}

func TestFleet_RefusesWorkersOfDifferentTests(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", Info{Index: 2, Count: 2, Fingerprint: "other"})
	a.run(time.Millisecond, 1)
	b.run(time.Millisecond, 2)
	err := fleetOf(t, quick(), "", a, b).Prepare(context.Background())
	if err == nil || !strings.Contains(err.Error(), "different test") {
		t.Fatalf("err = %v", err)
	}
}

func TestFleet_RefusesAWrongCountOrADuplicateSegment(t *testing.T) {
	a, b := newFake(t, "", info(1, 3)), newFake(t, "", info(2, 3))
	a.run(time.Millisecond, 1)
	b.run(time.Millisecond, 2)
	if err := fleetOf(t, quick(), "", a, b).Prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "given 2 workers") {
		t.Fatalf("a wrong count: err = %v", err)
	}
	c, d := newFake(t, "", info(1, 2)), newFake(t, "", info(1, 2))
	c.run(time.Millisecond, 1)
	d.run(time.Millisecond, 2)
	if err := fleetOf(t, quick(), "", c, d).Prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "both segment 1") {
		t.Fatalf("a duplicate segment: err = %v", err)
	}
}

// A controller that dies after it started the run is replaced by another,
// which finds the run going and sees it through.
func TestFleet_ANewControllerResumesARunningTest(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(1200*time.Millisecond, 1)
	b.run(1200*time.Millisecond, 2)
	ctx := context.Background()
	first := fleetOf(t, quick(), "", a, b)
	if err := first.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The first controller is gone: nothing more is done with it.
	time.Sleep(500 * time.Millisecond)

	second := fleetOf(t, quick(), "", a, b)
	if err := second.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if second.StartedAt().IsZero() {
		t.Fatal("the new controller did not find the run already started")
	}
	if want := first.StartedAt(); second.StartedAt().Sub(want) > 50*time.Millisecond || want.Sub(second.StartedAt()) > 50*time.Millisecond {
		t.Fatalf("the run started at %s, but the new controller thinks %s", want, second.StartedAt())
	}
	if err := second.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if reports, err := second.Reports(); err != nil || len(reports) != 2 {
		t.Fatalf("reports = %s, err = %v", reports, err)
	}
}

// A controller that died halfway through starting the workers leaves some
// running and some ready. The next one starts the rest to match.
func TestFleet_ANewControllerFinishesAHalfStartedRun(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(1500*time.Millisecond, 1)
	b.run(1500*time.Millisecond, 2)
	ctx := context.Background()
	ca, _ := NewClient(a.url(), "")
	if _, err := ca.Start(ctx, time.Now().Add(100*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	f := fleetOf(t, quick(), "", a, b)
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if d := b.w.startAt.Sub(a.w.startAt); d > 50*time.Millisecond || d < -50*time.Millisecond {
		t.Fatalf("the late worker starts %s from the first", d)
	}
	if err := f.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFleet_AWorkerThatRestartsFailsTheRun(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(5*time.Second, 1)
	b.run(5*time.Second, 2)
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	// Worker b's process is replaced: same address, new boot, fresh state.
	b.srv.Config.Handler = func() *Worker { w := NewWorker("", info(2, 2)); w.Ready(); return w }().Handler()
	err := f.Wait(ctx)
	if err == nil || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("err = %v", err)
	}
	if _, _, stopped := a.w.Stopped(); !stopped {
		t.Fatal("the other worker was not told to stop")
	}
}

func TestFleet_AWorkerThatGoesSilentFailsTheRun(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(5*time.Second, 1)
	b.run(5*time.Second, 2)
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	b.srv.Close()
	err := f.Wait(ctx)
	if err == nil || !strings.Contains(err.Error(), "sent nothing") {
		t.Fatalf("err = %v", err)
	}
	if _, _, stopped := a.w.Stopped(); !stopped {
		t.Fatal("the other worker was not told to stop")
	}
}

func TestFleet_StopEndsTheRunEarlyWithReports(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(30*time.Second, 1)
	b.run(30*time.Second, 2)
	f := fleetOf(t, quick(), "", a, b)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(500*time.Millisecond, func() { f.Stop("a threshold was broken") })
	began := time.Now()
	if err := f.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > 5*time.Second {
		t.Fatalf("the stop took %s", time.Since(began))
	}
	if reports, err := f.Reports(); err != nil || len(reports) != 2 {
		t.Fatalf("reports = %s, err = %v", reports, err)
	}
}

func TestFleet_Snapshots(t *testing.T) {
	a := newFake(t, "", info(1, 1))
	a.run(2*time.Second, 1)
	f := fleetOf(t, quick(), "", a)
	ctx := context.Background()
	if err := f.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(f.Snapshots()) == 0 {
		f.poll(ctx)
		if time.Now().After(deadline) {
			t.Fatal("no snapshot")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if string(f.Snapshots()[0]) != `{"total":1}` {
		t.Fatalf("snapshots = %s", f.Snapshots())
	}
	f.Stop("done")
	_ = f.Wait(ctx)
}

func TestWorker_StartIsIdempotentAndStopBeforeStartIsFinal(t *testing.T) {
	w := NewWorker("", info(1, 1))
	srv := httptest.NewServer(w.Handler())
	defer srv.Close()
	c, _ := NewClient(srv.URL, "")
	ctx := context.Background()
	if _, err := c.Start(ctx, time.Now()); !Refused(err) {
		t.Fatalf("starting a worker that is not ready: err = %v", err)
	}
	w.Ready()
	at := time.Now().Add(time.Second)
	got, err := c.Start(ctx, at)
	if err != nil || !got.Equal(at) {
		t.Fatalf("first start: %v, %v", got, err)
	}
	got, err = c.Start(ctx, at.Add(time.Hour))
	if err != nil || !got.Equal(at) {
		t.Fatalf("a second start must keep the first time: %v, %v", got, err)
	}

	w2 := NewWorker("", info(1, 1))
	w2.Ready()
	srv2 := httptest.NewServer(w2.Handler())
	defer srv2.Close()
	c2, _ := NewClient(srv2.URL, "")
	if err := c2.Stop(ctx, "no", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w2.WaitStart(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("WaitStart after a stop: %v", err)
	}
	if _, err := c2.Start(ctx, time.Now()); !Refused(err) {
		t.Fatalf("a stopped worker accepted a start: %v", err)
	}
}

func TestWorker_ReportIsReadableUntilReleased(t *testing.T) {
	w := NewWorker("", info(1, 1))
	srv := httptest.NewServer(w.Handler())
	defer srv.Close()
	c, _ := NewClient(srv.URL, "")
	ctx := context.Background()
	if _, ready, err := c.Report(ctx); err != nil || ready {
		t.Fatalf("report before the run: ready = %v, err = %v", ready, err)
	}
	w.Finish(json.RawMessage(`{"total":7}`), "")
	for i := 0; i < 2; i++ {
		resp, ready, err := c.Report(ctx)
		if err != nil || !ready || string(resp.Result) != `{"total":7}` {
			t.Fatalf("read %d: %s ready = %v err = %v", i, resp.Result, ready, err)
		}
	}
	var released atomic.Bool
	go func() { released.Store(w.WaitRelease(ctx)) }()
	if err := c.Release(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if !released.Load() {
		t.Fatal("WaitRelease did not return after a release")
	}
}

func TestWorker_RefusesAWrongToken(t *testing.T) {
	w := NewWorker("secret", info(1, 1))
	srv := httptest.NewServer(w.Handler())
	defer srv.Close()
	for token, want := range map[string]bool{"": false, "wrong": false, "secret": true} {
		c, _ := NewClient(srv.URL, token)
		_, err := c.Status(context.Background())
		if (err == nil) != want {
			t.Errorf("token %q: err = %v, want ok = %v", token, err, want)
		}
	}
}

func TestNewClient_RefusesBadAddresses(t *testing.T) {
	for _, a := range []string{"", "host:1", "ftp://h:1", "http://user:pw@h:1"} {
		if _, err := NewClient(a, ""); err == nil {
			t.Errorf("%q accepted", a)
		}
	}
}

// A run that an earlier controller ended as failed is not a pass because the
// workers kept reports.
func TestFleet_ARunEndedAsFailedStaysFailed(t *testing.T) {
	a := newFake(t, "", info(1, 1))
	a.run(30*time.Second, 1)
	ctx := context.Background()
	first := fleetOf(t, quick(), "", a)
	if err := first.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first.Fail(errors.New("the controller was interrupted"))
	time.Sleep(300 * time.Millisecond)

	second := fleetOf(t, quick(), "", a)
	if err := second.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	err := second.Wait(ctx)
	if err == nil || !strings.Contains(err.Error(), "ended as failed") {
		t.Fatalf("err = %v", err)
	}
}

// A controller that is moved (SIGTERM on a drained node) leaves the run
// going, and its successor finishes it.
func TestFleet_ADetachedControllerLeavesTheRunGoing(t *testing.T) {
	a, b := newFake(t, "", info(1, 2)), newFake(t, "", info(2, 2))
	a.run(1500*time.Millisecond, 1)
	b.run(1500*time.Millisecond, 2)
	first := fleetOf(t, quick(), "", a, b)
	ctx, cancel := context.WithCancel(context.Background())
	if err := first.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(400*time.Millisecond, func() { first.Detach(); cancel() })
	if err := first.Wait(ctx); !errors.Is(err, ErrDetached) {
		t.Fatalf("Wait = %v, want ErrDetached", err)
	}
	first.Release()
	if _, _, stopped := a.w.Stopped(); stopped {
		t.Fatal("a detached controller stopped a worker")
	}

	second := fleetOf(t, quick(), "", a, b)
	if err := second.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reports, err := second.Reports(); err != nil || len(reports) != 2 {
		t.Fatalf("reports = %s, err = %v", reports, err)
	}
}
