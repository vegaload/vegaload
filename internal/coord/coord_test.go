package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func start(t *testing.T, cfg Config) (*Server, string) {
	t.Helper()
	srv := NewServer(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go srv.Watch(stop)
	return srv, ts.URL
}

func client(t *testing.T, base, token, name string) *Client {
	t.Helper()
	c, err := NewClient(base, token, name)
	if err != nil {
		t.Fatal(err)
	}
	c.retryEvery = 10 * time.Millisecond
	return c
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// joinAll joins n workers at once and returns their segments by name.
func joinAll(t *testing.T, base, token string, n int, fp func(i int) string) (map[string]JoinResponse, map[string]error) {
	t.Helper()
	var mu sync.Mutex
	got := map[string]JoinResponse{}
	errs := map[string]error{}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("w%d", i)
			resp, err := client(t, base, token, name).Join(ctxT(t), JoinRequest{Fingerprint: fp(i), Executor: "fixed-vus", Planned: time.Second})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[name] = err
			} else {
				got[name] = resp
			}
		}(i)
	}
	wg.Wait()
	return got, errs
}

func same(int) string { return "fp" }

func TestJoinAssignsEverySegmentOnceAndStartsTogether(t *testing.T) {
	srv, base := start(t, Config{Workers: 3})
	got, errs := joinAll(t, base, "", 3, same)
	if len(errs) > 0 {
		t.Fatalf("join errors: %v", errs)
	}
	seen := map[int]bool{}
	for _, r := range got {
		if r.Count != 3 || r.Index < 1 || r.Index > 3 || seen[r.Index] {
			t.Fatalf("segments = %v", got)
		}
		seen[r.Index] = true
	}
	select {
	case <-srv.Started():
	default:
		t.Fatal("not started after every worker joined")
	}
	if ex, planned := srv.Plan(); ex != "fixed-vus" || planned != time.Second {
		t.Fatalf("Plan() = %s, %s", ex, planned)
	}
}

func TestJoinWaitsForTheLastWorker(t *testing.T) {
	_, base := start(t, Config{Workers: 2})
	done := make(chan JoinResponse, 1)
	go func() {
		r, _ := client(t, base, "", "a").Join(ctxT(t), JoinRequest{Fingerprint: "fp"})
		done <- r
	}()
	select {
	case <-done:
		t.Fatal("the first worker started before the second joined")
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := client(t, base, "", "b").Join(ctxT(t), JoinRequest{Fingerprint: "fp"}); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Count != 2 {
		t.Fatalf("first worker got %+v", r)
	}
}

func TestDifferentTestIsRefusedAndFailsTheRun(t *testing.T) {
	srv, base := start(t, Config{Workers: 2})
	_, errs := joinAll(t, base, "", 2, func(i int) string { return fmt.Sprint("fp", i) })
	if len(errs) != 2 {
		t.Fatalf("want both joins refused, got %v", errs)
	}
	for _, err := range errs {
		if !Refused(err) {
			t.Fatalf("error %v is not a refusal", err)
		}
	}
	if err := srv.Failure(); err == nil || !strings.Contains(err.Error(), "different test") {
		t.Fatalf("Failure() = %v", err)
	}
}

func TestTokenIsRequired(t *testing.T) {
	_, base := start(t, Config{Workers: 1, Token: "s3cret"})
	_, err := client(t, base, "wrong", "a").Join(ctxT(t), JoinRequest{Fingerprint: "fp"})
	if !Refused(err) || !strings.Contains(err.Error(), TokenEnv) {
		t.Fatalf("wrong token: %v", err)
	}
	if _, err := client(t, base, "s3cret", "a").Join(ctxT(t), JoinRequest{Fingerprint: "fp"}); err != nil {
		t.Fatalf("right token: %v", err)
	}
}

func TestExtraWorkerIsRefused(t *testing.T) {
	_, base := start(t, Config{Workers: 1})
	if _, err := client(t, base, "", "a").Join(ctxT(t), JoinRequest{Fingerprint: "fp"}); err != nil {
		t.Fatal(err)
	}
	_, err := client(t, base, "", "b").Join(ctxT(t), JoinRequest{Fingerprint: "fp"})
	if !Refused(err) {
		t.Fatalf("extra worker: %v", err)
	}
	r, err := client(t, base, "", "a").Join(ctxT(t), JoinRequest{Fingerprint: "fp"})
	if err != nil || r.Index != 1 {
		t.Fatalf("rejoin under the same name = %+v, %v", r, err)
	}
}

func TestJoinRetriesUntilTheCoordinatorIsUp(t *testing.T) {
	srv := NewServer(Config{Workers: 1})
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.Start()
	addr := ts.URL
	ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := client(t, addr, "", "a").Join(ctx, JoinRequest{Fingerprint: "fp"})
	if err == nil || Refused(err) || !strings.Contains(err.Error(), "could not join") {
		t.Fatalf("down coordinator: %v", err)
	}
}

func TestProgressStopAndFinish(t *testing.T) {
	srv, base := start(t, Config{Workers: 2})
	joinAll(t, base, "", 2, same)
	a, b := client(t, base, "", "w0"), client(t, base, "", "w1")

	r, err := a.Progress(ctxT(t), json.RawMessage(`{"total":1}`))
	if err != nil || r.Stop {
		t.Fatalf("progress = %+v, %v", r, err)
	}
	if snaps := srv.Snapshots(); len(snaps) != 1 || string(snaps[0]) != `{"total":1}` {
		t.Fatalf("snapshots = %s", snaps)
	}
	srv.Stop("p95 < 1ms was broken")
	r, err = b.Progress(ctxT(t), nil)
	if err != nil || !r.Stop || r.Failed || r.Reason != "p95 < 1ms was broken" {
		t.Fatalf("progress after stop = %+v, %v", r, err)
	}
	if err := a.Finish(ctxT(t), json.RawMessage(`{"total":2}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := b.Finish(ctxT(t), json.RawMessage(`{"total":3}`), ""); err != nil {
		t.Fatal(err)
	}
	<-srv.Done()
	if srv.Failure() != nil {
		t.Fatalf("Failure() = %v after a stop", srv.Failure())
	}
	if res := srv.Results(); len(res) != 2 {
		t.Fatalf("results = %s", res)
	}
}

func TestWorkerErrorFailsTheRun(t *testing.T) {
	srv, base := start(t, Config{Workers: 2})
	joinAll(t, base, "", 2, same)
	if err := client(t, base, "", "w0").Finish(ctxT(t), nil, "scenario threw"); err != nil {
		t.Fatal(err)
	}
	<-srv.Stopped()
	if err := srv.Failure(); err == nil || !strings.Contains(err.Error(), "scenario threw") {
		t.Fatalf("Failure() = %v", err)
	}
	r, _ := client(t, base, "", "w1").Progress(ctxT(t), nil)
	if !r.Stop || !r.Failed {
		t.Fatalf("the other worker was not told the run failed: %+v", r)
	}
}

func TestFinishWithoutReportFailsTheRun(t *testing.T) {
	srv, base := start(t, Config{Workers: 1})
	joinAll(t, base, "", 1, same)
	if err := client(t, base, "", "w0").Finish(ctxT(t), nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := srv.Failure(); err == nil || !strings.Contains(err.Error(), "no report") {
		t.Fatalf("Failure() = %v", err)
	}
}

func TestSilentWorkerFailsTheRun(t *testing.T) {
	srv, base := start(t, Config{Workers: 1, Silence: 50 * time.Millisecond})
	joinAll(t, base, "", 1, same)
	select {
	case <-srv.Stopped():
	case <-time.After(3 * time.Second):
		t.Fatal("a silent worker did not fail the run")
	}
	if err := srv.Failure(); err == nil || !strings.Contains(err.Error(), "sent nothing") {
		t.Fatalf("Failure() = %v", err)
	}
}

func TestJoinTimeout(t *testing.T) {
	srv, _ := start(t, Config{Workers: 2, JoinTimeout: 50 * time.Millisecond})
	select {
	case <-srv.Stopped():
	case <-time.After(3 * time.Second):
		t.Fatal("the join timeout did not fail the run")
	}
	if err := srv.Failure(); err == nil || !strings.Contains(err.Error(), "only 0 of 2") {
		t.Fatalf("Failure() = %v", err)
	}
}

func TestUnknownWorkerAndBadRequests(t *testing.T) {
	_, base := start(t, Config{Workers: 1})
	if _, err := client(t, base, "", "ghost").Progress(ctxT(t), nil); !Refused(err) {
		t.Fatalf("progress from unknown worker: %v", err)
	}
	if err := client(t, base, "", "ghost").Finish(ctxT(t), nil, ""); !Refused(err) {
		t.Fatalf("finish from unknown worker: %v", err)
	}
	resp, err := http.Get(base + PathJoin)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", resp.StatusCode)
	}
	resp, err = http.Post(base+PathJoin, "application/json", strings.NewReader("{"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad JSON status = %d", resp.StatusCode)
	}
	resp, err = http.Post(base+PathJoin, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("nameless join status = %d", resp.StatusCode)
	}
}

func TestNewClientRefusesBadAddresses(t *testing.T) {
	for _, bad := range []string{"", "ftp://x", "http://", "http://u:p@host:1"} {
		if _, err := NewClient(bad, "", "a"); err == nil {
			t.Fatalf("NewClient(%q) accepted", bad)
		}
	}
	c, err := NewClient("http://coord:7090/", "", "a")
	if err != nil || c.base != "http://coord:7090" || c.Name() != "a" {
		t.Fatalf("NewClient = %+v, %v", c, err)
	}
}
