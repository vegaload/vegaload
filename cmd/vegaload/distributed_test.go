package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vegaload/vegaload/internal/coord"
	"github.com/vegaload/vegaload/internal/engine"
	"github.com/vegaload/vegaload/internal/inputs"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/segment"
	"github.com/vegaload/vegaload/internal/threshold"
)

var directArgs = []string{"-target", "http://127.0.0.1:1", "-protocol", "http1"}

func TestParseRunArgs_DistributedFlags(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	ok := []struct {
		name string
		args []string
		test func(*runConfig) bool
	}{
		{"segment", []string{"-segment", "2/3"}, func(c *runConfig) bool { return c.Segment == segment.Segment{Index: 2, Count: 3} }},
		{"start-at", []string{"-start-at", future}, func(c *runConfig) bool { return c.StartAt.Format(time.RFC3339) == future }},
		{"coordinator", []string{"-coordinator", "http://c:7090", "-worker-name", "w1", "-join-timeout", "1m"}, func(c *runConfig) bool {
			return c.Coordinator == "http://c:7090" && c.WorkerName == "w1" && c.JoinTimeout == time.Minute
		}},
	}
	for _, tc := range ok {
		cfg, err := parseRunArgs(append(append([]string{}, tc.args...), directArgs...))
		if err != nil || !tc.test(cfg) {
			t.Errorf("%s: cfg = %+v, err = %v", tc.name, cfg, err)
		}
	}

	bad := []struct {
		args []string
		want string
	}{
		{[]string{"-segment", "4/3"}, "-segment"},
		{[]string{"-start-at", "tomorrow"}, "RFC 3339"},
		{[]string{"-start-at", "2001-01-01T00:00:00Z"}, "already passed"},
		{[]string{"-start-at", time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}, "more than"},
		{[]string{"-worker-name", "w"}, "-worker-name needs -coordinator"},
		{[]string{"-coordinator", "http://c", "-join-timeout", "0s"}, "-join-timeout"},
		{[]string{"-coordinator", "http://c", "-segment", "1/2"}, "-segment and -coordinator"},
		{[]string{"-coordinator", "http://c", "-start-at", future}, "-start-at and -coordinator"},
		{[]string{"-coordinator", "http://c", "-threshold", "p95 < 1s"}, "vegaload coordinate"},
		{[]string{"-segment", "1/2", "-threshold", "p95 < 1s"}, "vegaload merge"},
	}
	for _, tc := range bad {
		_, err := parseRunArgs(append(append([]string{}, tc.args...), directArgs...))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want it to mention %q", tc.args, err, tc.want)
		}
	}

	base := writeReport(t, &report.Result{Schema: report.Schema, Total: 1})
	_, err := parseRunArgs(append([]string{"-segment", "1/2", "-baseline", base}, directArgs...))
	if err == nil || !strings.Contains(err.Error(), "-baseline") {
		t.Errorf("-segment with -baseline: err = %v", err)
	}
	if _, err := parseRunArgs(append([]string{"-segment", "1/1", "-threshold", "p95 < 1s", "-baseline", base}, directArgs...)); err != nil {
		t.Errorf("-segment 1/1 is the whole test and keeps its gates: %v", err)
	}
}

func writeReport(t *testing.T, r *report.Result) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "r.json")
	if err := report.WriteJSON(p, r); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestApplySegment_SplitsEveryShape(t *testing.T) {
	seg := segment.Segment{Index: 1, Count: 3}

	cfg := &runConfig{Executor: "fixed-vus", VUs: 10}
	if err := applySegment(cfg, seg); err != nil || cfg.VUs != 4 || cfg.Segment != seg {
		t.Errorf("fixed-vus: vus = %d, err = %v", cfg.VUs, err)
	}

	cfg = &runConfig{Executor: "ramp", VUs: 1, Stages: []engine.Stage{{Target: 7, Duration: time.Second}, {Target: 0, Duration: time.Second}}}
	if err := applySegment(cfg, seg); err != nil || cfg.Stages[0].Target != 3 || cfg.Stages[1].Target != 0 || cfg.VUs != 1 {
		t.Errorf("ramp: stages = %v, vus = %d, err = %v", cfg.Stages, cfg.VUs, err)
	}

	cfg = &runConfig{Executor: "constant-arrival-rate", Rate: 90, MaxVUs: 30}
	if err := applySegment(cfg, seg); err != nil || cfg.Rate != 30 || cfg.MaxVUs != 10 {
		t.Errorf("arrival: rate = %g, max-vus = %d, err = %v", cfg.Rate, cfg.MaxVUs, err)
	}

	cfg = &runConfig{Executor: "fixed-vus", VUs: 5}
	if err := applySegment(cfg, segment.Segment{}); err != nil || cfg.VUs != 5 {
		t.Errorf("unsplit: vus = %d, err = %v", cfg.VUs, err)
	}
}

func TestApplySegment_RefusesTooFewToSplit(t *testing.T) {
	seg := segment.Segment{Index: 1, Count: 3}
	for _, cfg := range []*runConfig{
		{Executor: "fixed-vus", VUs: 2},
		{Executor: "step", Stages: []engine.Stage{{Target: 2, Duration: time.Second}}},
		{Executor: "ramping-arrival-rate", MaxVUs: 2, Stages: []engine.Stage{{Target: 9, Duration: time.Second}}},
	} {
		if err := applySegment(cfg, seg); err == nil || !strings.Contains(err.Error(), "cannot be split over 3 workers") {
			t.Errorf("%s: err = %v", cfg.Executor, err)
		}
	}
}

func TestApplySegment_ArrivalRateNeedsExplicitMaxVUs(t *testing.T) {
	for _, executor := range []string{"constant-arrival-rate", "ramping-arrival-rate"} {
		cfg := &runConfig{Executor: executor, Rate: 90, Stages: []engine.Stage{{Target: 90, Duration: time.Second}}}
		if err := applySegment(cfg, segment.Segment{Index: 1, Count: 3}); err == nil || !strings.Contains(err.Error(), "-max-vus must be at least 3") {
			t.Errorf("%s without max-vus: err = %v", executor, err)
		}
		cfg = &runConfig{Executor: executor, Rate: 90, Stages: []engine.Stage{{Target: 90, Duration: time.Second}}}
		if err := applySegment(cfg, segment.Segment{Index: 1, Count: 1}); err != nil {
			t.Errorf("%s with one segment keeps the default max-vus: %v", executor, err)
		}
	}
}

func TestApplySegment_PartitionsDataRows(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "users.csv")
	if err := os.WriteFile(data, []byte("id\n1\n2\n3\n4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := inputs.LoadSet("users", data)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &runConfig{Executor: "fixed-vus", VUs: 2, DataSets: map[string]*inputs.Set{"users": set}}
	if err := applySegment(cfg, segment.Segment{Index: 2, Count: 2}); err != nil {
		t.Fatal(err)
	}
	if a, b := set.Next()["id"], set.Next()["id"]; a != "2" || b != "4" {
		t.Errorf("worker 2 of 2 rows = %v, %v, want 2, 4", a, b)
	}

	scenario := filepath.Join(dir, "s.vl.js")
	if err := os.WriteFile(scenario, []byte("export default function () {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = parseRunArgs([]string{"-data", data, "-vus", "2", scenario})
	if err != nil {
		t.Fatal(err)
	}
	if err := applySegment(cfg, segment.Segment{Index: 1, Count: 2}); err != nil {
		t.Fatal(err)
	}
	set = cfg.scriptSets["users"]
	if a, b := set.Next()["id"], set.Next()["id"]; a != "1" || b != "3" {
		t.Errorf("scenario worker 1 of 2 rows = %v, %v, want 1, 3", a, b)
	}
}

func TestApplySegment_RefusesTooFewDataRows(t *testing.T) {
	data := filepath.Join(t.TempDir(), "users.csv")
	if err := os.WriteFile(data, []byte("id\n1\n2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := inputs.LoadSet("users", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{1, 2, 3} {
		cfg := &runConfig{Executor: "fixed-vus", VUs: 3, DataSets: map[string]*inputs.Set{"users": set}}
		err := applySegment(cfg, segment.Segment{Index: index, Count: 3})
		if err == nil || !strings.Contains(err.Error(), "data file \"users\" has 2 rows") || !strings.Contains(err.Error(), "cannot be split over 3 workers") {
			t.Errorf("worker %d: err = %v", index, err)
		}
	}
}

func TestFingerprint(t *testing.T) {
	mk := func(extra ...string) string {
		cfg, err := parseRunArgs(append(extra, directArgs...))
		if err != nil {
			t.Fatal(err)
		}
		fp, err := fingerprint(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return fp
	}
	first, second := mk("-vus", "4"), mk("-vus", "4")
	if first != second {
		t.Error("the same test has two fingerprints")
	}
	if mk("-vus", "4") == mk("-vus", "5") {
		t.Error("different load shapes have the same fingerprint")
	}
	if _, err := fingerprint(&runConfig{ScenarioPath: filepath.Join(t.TempDir(), "missing.js")}); err == nil {
		t.Error("a missing scenario file has a fingerprint")
	}
}

func TestDefaultWorkerNameHasThePID(t *testing.T) {
	if n := defaultWorkerName(); !strings.HasSuffix(n, "-"+strconv.Itoa(os.Getpid())) {
		t.Errorf("defaultWorkerName() = %q", n)
	}
}

func TestWaitForStart(t *testing.T) {
	var buf bytes.Buffer
	cfg := &runConfig{OutputMode: "text", StartAt: time.Now().Add(50 * time.Millisecond)}
	began := time.Now()
	waitForStart(cfg, &buf)
	if time.Since(began) < 40*time.Millisecond || !strings.Contains(buf.String(), "waiting until") {
		t.Errorf("waited %s, said %q", time.Since(began), buf.String())
	}
	buf.Reset()
	waitForStart(&runConfig{}, &buf)
	if buf.Len() != 0 {
		t.Errorf("no -start-at said %q", buf.String())
	}
}

// countingServer answers every request with 200 and counts them.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// startCoordinator runs coordinate() on a free loopback port and returns
// its address and a channel with its exit code.
func startCoordinator(t *testing.T, cfg *coordinateConfig) (string, <-chan int, *bytes.Buffer) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JoinTimeout == 0 {
		cfg.JoinTimeout = 10 * time.Second
	}
	if cfg.Silence == 0 {
		cfg.Silence = 10 * time.Second
	}
	if cfg.OutputMode == "" {
		cfg.OutputMode = "json"
	}
	var stdout, stderr bytes.Buffer
	code := make(chan int, 1)
	go func() { code <- coordinate(cfg, ln, make(chan os.Signal), &stdout, &stderr) }()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("coordinator stderr: %s", stderr.String())
		}
	})
	return "http://" + ln.Addr().String(), code, &stdout
}

func runWorkers(t *testing.T, n int, args ...string) []int {
	t.Helper()
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a := append([]string{"-no-report", "-output", "json", "-audit-log", filepath.Join(t.TempDir(), "audit.log"), "-worker-name", "w" + strconv.Itoa(i)}, args...)
			codes[i] = cmdRun(a)
		}(i)
	}
	wg.Wait()
	return codes
}

func TestCoordinate_TwoWorkersMergeAndJudge(t *testing.T) {
	target, hits := countingServer(t)
	out := filepath.Join(t.TempDir(), "merged.json")
	addr, code, stdout := startCoordinator(t, &coordinateConfig{Workers: 2, OutPath: out, Thresholds: mustThresholds(t, "error_rate < 1%")})

	codes := runWorkers(t, 2, "-coordinator", addr, "-target", target.URL, "-protocol", "http1", "-vus", "3", "-duration", "1500ms")
	if codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("worker exit codes = %v", codes)
	}
	if c := <-code; c != 0 {
		t.Fatalf("coordinator exit = %d", c)
	}
	merged, err := loadReportJSON(out)
	if err != nil {
		t.Fatal(err)
	}
	// A call still in flight when the run ends is not counted, so the
	// target may have seen a few more.
	if seen := hits.Load(); merged.MergedFrom != 2 || merged.Total == 0 || merged.Total > seen || seen-merged.Total > 50 {
		t.Fatalf("merged %d reports with %d requests; the target saw %d", merged.MergedFrom, merged.Total, hits.Load())
	}
	if merged.ThresholdsPassed == nil || !*merged.ThresholdsPassed {
		t.Fatalf("thresholds = %+v", merged.Thresholds)
	}
	if !strings.Contains(stdout.String(), `"merged_from":2`) {
		t.Fatalf("-output json printed %q", stdout.String())
	}
}

func TestCoordinate_AbortStopsEveryWorker(t *testing.T) {
	target, _ := countingServer(t)
	addr, code, _ := startCoordinator(t, &coordinateConfig{
		Workers: 2, AbortOnBreach: true, Thresholds: mustThresholds(t, "total < 5"),
	})
	began := time.Now()
	codes := runWorkers(t, 2, "-coordinator", addr, "-target", target.URL, "-protocol", "http1", "-vus", "2", "-duration", "30s")
	if time.Since(began) > 15*time.Second {
		t.Fatalf("the workers ran %s; the abort did not stop them", time.Since(began))
	}
	if codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("worker exit codes = %v", codes)
	}
	if c := <-code; c != exitThresholdsBreached {
		t.Fatalf("coordinator exit = %d, want %d", c, exitThresholdsBreached)
	}
}

func TestCoordinate_WorkerErrorFailsTheRun(t *testing.T) {
	addr, code, _ := startCoordinator(t, &coordinateConfig{Workers: 2})
	// One VU cannot be split over two workers: each worker finds out once
	// it has its segment, and tells the coordinator.
	codes := runWorkers(t, 2, "-coordinator", addr, "-target", "http://127.0.0.1:1", "-protocol", "http1", "-vus", "1", "-duration", "1s")
	for _, c := range codes {
		if c != 2 {
			t.Fatalf("worker exit codes = %v", codes)
		}
	}
	if c := <-code; c != 1 {
		t.Fatalf("coordinator exit = %d, want 1", c)
	}
}

func TestCoordinate_JoinTimeout(t *testing.T) {
	_, code, _ := startCoordinator(t, &coordinateConfig{Workers: 2, JoinTimeout: 100 * time.Millisecond})
	if c := <-code; c != 1 {
		t.Fatalf("coordinator exit = %d, want 1", c)
	}
}

func TestParseCoordinateArgs(t *testing.T) {
	cfg, err := parseCoordinateArgs([]string{"-workers", "3", "-listen", ":0", "-threshold", "p95 < 1s", "-abort-on-breach", "-abort-grace", "1s", "-output", "json"})
	if err != nil || cfg.Workers != 3 || cfg.Listen != ":0" || !cfg.AbortGraceSet || len(cfg.Thresholds) != 1 {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	for _, args := range [][]string{
		{},
		{"-workers", "2", "scenario.js"},
		{"-workers", "2", "-output", "jsonl"},
		{"-workers", "2", "-join-timeout", "0s"},
		{"-workers", "2", "-abort-on-breach"},
		{"-workers", "2", "-abort-grace", "1s", "-threshold", "p95 < 1s"},
		{"-workers", "2", "-threshold", "nonsense"},
		{"-workers", "2", "-thresholds", "/does/not/exist.json"},
	} {
		if _, err := parseCoordinateArgs(args); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
	if c := cmdCoordinate([]string{"-workers", "0"}); c != 2 {
		t.Errorf("cmdCoordinate -workers 0 = %d, want 2", c)
	}
	if c := cmdCoordinate([]string{"-workers", "1", "-listen", "not-an-address"}); c != 2 {
		t.Errorf("cmdCoordinate bad -listen = %d, want 2", c)
	}
}

func TestMergedSnapshot(t *testing.T) {
	if mergedSnapshot(nil, "fixed-vus", time.Second) != nil {
		t.Error("no snapshots merged to something")
	}
	if mergedSnapshot([]json.RawMessage{json.RawMessage(`{`)}, "fixed-vus", time.Second) != nil {
		t.Error("a bad snapshot merged to something")
	}
	if mergedSnapshot([]json.RawMessage{json.RawMessage(`{"total":1}`)}, "fixed-vus", time.Second) != nil {
		t.Error("a snapshot without histograms merged to something")
	}
	c := report.NewCollector()
	c.Record(failedIteration(time.Millisecond))
	b, _ := json.Marshal(c.Finish("fixed-vus", time.Second))
	got := mergedSnapshot([]json.RawMessage{b, b}, "fixed-vus", 2*time.Second)
	if got == nil || got.Total != 2 || got.Elapsed != 2*time.Second {
		t.Fatalf("merged = %+v", got)
	}
}

func TestWorkerLinkFinish(t *testing.T) {
	srv := coord.NewServer(coord.Config{Workers: 1})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client, _ := coord.NewClient(ts.URL, "", "w")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Join(ctx, coord.JoinRequest{Fingerprint: "fp"}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer

	l := &workerLink{client: client, reason: "a threshold was broken"}
	if c := l.finish(&runOutcome{result: &report.Result{Schema: report.Schema}}, 0, &buf); c != 0 || !strings.Contains(buf.String(), "stopped the run early") {
		t.Errorf("early stop: code %d, said %q", c, buf.String())
	}
	buf.Reset()
	l = &workerLink{client: client, reason: "worker x failed", failed: true}
	if c := l.finish(&runOutcome{reason: "boom"}, 1, &buf); c != 1 || !strings.Contains(buf.String(), "worker x failed") {
		t.Errorf("failed run: code %d, said %q", c, buf.String())
	}
	buf.Reset()
	l = &workerLink{client: client, lost: coord.ErrRefused}
	if c := l.finish(&runOutcome{}, 0, &buf); c != 1 || !strings.Contains(buf.String(), "lost the coordinator") {
		t.Errorf("lost coordinator: code %d, said %q", c, buf.String())
	}
	buf.Reset()
	gone, _ := coord.NewClient(ts.URL, "", "never-joined")
	l = &workerLink{client: gone}
	if c := l.finish(&runOutcome{result: &report.Result{}}, 0, &buf); c != 1 || !strings.Contains(buf.String(), "could not send the report") {
		t.Errorf("refused report: code %d, said %q", c, buf.String())
	}
}

func mustThresholds(t *testing.T, exprs ...string) []threshold.Threshold {
	t.Helper()
	ts, err := threshold.ParseAll(exprs)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}
