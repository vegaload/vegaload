package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vegaload/vegaload/internal/engine"
	"github.com/vegaload/vegaload/internal/inputs"
	"github.com/vegaload/vegaload/internal/report"
	"github.com/vegaload/vegaload/internal/segment"
	"github.com/vegaload/vegaload/internal/threshold"
)

var directArgs = []string{"-target", "http://127.0.0.1:1", "-protocol", "http1"}

func TestParseRunArgs_DistributedFlags(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	t.Setenv("POD_INDEX", "2")
	ok := []struct {
		name string
		args []string
		test func(*runConfig) bool
	}{
		{"segment", []string{"-segment", "2/3"}, func(c *runConfig) bool { return c.Segment == segment.Segment{Index: 2, Count: 3} }},
		{"segment from the environment", []string{"-segment", "env:POD_INDEX/6"}, func(c *runConfig) bool { return c.Segment == segment.Segment{Index: 3, Count: 6} }},
		{"start-at", []string{"-start-at", future}, func(c *runConfig) bool { return c.StartAt.Format(time.RFC3339) == future }},
		{"paused", []string{"-segment", "1/2", "-paused", "-control", "127.0.0.1:0", "-start-timeout", "1m", "-hold", "2s"}, func(c *runConfig) bool {
			return c.Paused && c.Control == "127.0.0.1:0" && c.StartTimeout == time.Minute && c.Hold == 2*time.Second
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
		{[]string{"-segment", "env:NOT_SET_ANYWHERE/3"}, "not set"},
		{[]string{"-start-at", "tomorrow"}, "RFC 3339"},
		{[]string{"-start-at", "2001-01-01T00:00:00Z"}, "already passed"},
		{[]string{"-start-at", time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}, "more than"},
		{[]string{"-paused"}, "-paused needs -segment"},
		{[]string{"-paused", "-segment", "1/2", "-start-timeout", "0s"}, "-start-timeout"},
		{[]string{"-paused", "-segment", "1/2", "-start-at", future}, "-start-at and -paused"},
		{[]string{"-paused", "-segment", "1/2", "-threshold", "p95 < 1s"}, "vegaload coordinate"},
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

func mustThresholds(t *testing.T, exprs ...string) []threshold.Threshold {
	t.Helper()
	ts, err := threshold.ParseAll(exprs)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// freeAddrs returns n loopback addresses nothing listens on.
func freeAddrs(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ln.Addr().String())
		ln.Close()
	}
	return out
}

// startWorkers runs n paused workers in-process, worker i on addrs[i], and
// returns a function that waits for them all and returns their exit codes.
func startWorkers(t *testing.T, addrs []string, args ...string) func() []int {
	t.Helper()
	codes := make([]int, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Add(1)
		go func(i int, addr string) {
			defer wg.Done()
			a := []string{
				"-no-report", "-output", "json", "-audit-log", filepath.Join(t.TempDir(), "audit.log"),
				"-segment", fmt.Sprintf("%d/%d", i+1, len(addrs)), "-paused", "-control", addr, "-hold", "10s",
			}
			codes[i] = cmdRun(append(a, args...))
		}(i, addr)
	}
	return func() []int { wg.Wait(); return codes }
}

func workerURLs(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		out = append(out, "http://"+a)
	}
	return out
}

func runCoordinator(cfg *coordinateConfig) (int, string) {
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = 10 * time.Second
	}
	if cfg.Silence == 0 {
		cfg.Silence = 10 * time.Second
	}
	if cfg.StartDelay == 0 {
		cfg.StartDelay = 300 * time.Millisecond
	}
	if cfg.OutputMode == "" {
		cfg.OutputMode = "json"
	}
	cfg.poll = 100 * time.Millisecond
	var stdout, stderr bytes.Buffer
	code := coordinate(cfg, make(chan os.Signal), &stdout, &stderr)
	if code != 0 {
		return code, stderr.String()
	}
	return code, stdout.String()
}

func TestCoordinate_TwoWorkersMergeAndJudge(t *testing.T) {
	target, hits := countingServer(t)
	addrs := freeAddrs(t, 2)
	out := filepath.Join(t.TempDir(), "merged.json")
	wait := startWorkers(t, addrs, "-target", target.URL, "-protocol", "http1", "-vus", "3", "-duration", "1500ms")
	code, stdout := runCoordinator(&coordinateConfig{Workers: workerURLs(addrs), OutPath: out, Thresholds: mustThresholds(t, "error_rate < 1%")})
	if code != 0 {
		t.Fatalf("coordinator exit = %d: %s", code, stdout)
	}
	if codes := wait(); codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("worker exit codes = %v", codes)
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
	if !strings.Contains(stdout, `"merged_from":2`) {
		t.Fatalf("-output json printed %q", stdout)
	}
}

// The coordinator may start first: no order has to be managed.
func TestCoordinate_WorkersMayStartAfterTheCoordinator(t *testing.T) {
	target, _ := countingServer(t)
	addrs := freeAddrs(t, 2)
	var wait func() []int
	time.AfterFunc(1500*time.Millisecond, func() {
		wait = startWorkers(t, addrs, "-target", target.URL, "-protocol", "http1", "-vus", "2", "-duration", "800ms")
	})
	code, out := runCoordinator(&coordinateConfig{Workers: workerURLs(addrs)})
	if code != 0 {
		t.Fatalf("coordinator exit = %d: %s", code, out)
	}
	if codes := wait(); codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("worker exit codes = %v", codes)
	}
}

func TestCoordinate_ThresholdBreachExits3(t *testing.T) {
	target, _ := countingServer(t)
	addrs := freeAddrs(t, 2)
	wait := startWorkers(t, addrs, "-target", target.URL, "-protocol", "http1", "-vus", "2", "-duration", "1s")
	code, out := runCoordinator(&coordinateConfig{Workers: workerURLs(addrs), Thresholds: mustThresholds(t, "total < 1")})
	if code != exitThresholdsBreached {
		t.Fatalf("coordinator exit = %d, want %d: %s", code, exitThresholdsBreached, out)
	}
	wait()
}

func TestCoordinate_AbortStopsEveryWorker(t *testing.T) {
	target, _ := countingServer(t)
	addrs := freeAddrs(t, 2)
	wait := startWorkers(t, addrs, "-target", target.URL, "-protocol", "http1", "-vus", "2", "-duration", "30s")
	began := time.Now()
	code, out := runCoordinator(&coordinateConfig{
		Workers: workerURLs(addrs), AbortOnBreach: true, Thresholds: mustThresholds(t, "total < 5"),
	})
	if time.Since(began) > 15*time.Second {
		t.Fatalf("the workers ran %s; the abort did not stop them", time.Since(began))
	}
	if code != exitThresholdsBreached {
		t.Fatalf("coordinator exit = %d, want %d: %s", code, exitThresholdsBreached, out)
	}
	if codes := wait(); codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("worker exit codes = %v", codes)
	}
}

// A worker that cannot take its share never gets ready, so the run does not
// start, and the worker that did get ready is stopped.
func TestCoordinate_AWorkerThatCannotSplitFailsTheRun(t *testing.T) {
	addrs := freeAddrs(t, 2)
	wait := startWorkers(t, addrs, "-target", "http://127.0.0.1:1", "-protocol", "http1", "-vus", "1", "-duration", "1s")
	code, out := runCoordinator(&coordinateConfig{Workers: workerURLs(addrs), ReadyTimeout: 500 * time.Millisecond})
	if code != 1 {
		t.Fatalf("coordinator exit = %d, want 1: %s", code, out)
	}
	for _, c := range wait() {
		if c != 2 {
			t.Fatalf("worker exit codes: want 2 (cannot split one VU over two)")
		}
	}
}

func TestCoordinate_NoWorkersTimesOut(t *testing.T) {
	code, out := runCoordinator(&coordinateConfig{Workers: workerURLs(freeAddrs(t, 2)), ReadyTimeout: 300 * time.Millisecond})
	if code != 1 || !strings.Contains(out, "not every worker was ready") {
		t.Fatalf("exit = %d, said %q", code, out)
	}
}

func TestCoordinate_WorkerTokenIsRequired(t *testing.T) {
	t.Setenv("VEGALOAD_CONTROL_TOKEN", "secret")
	addrs := freeAddrs(t, 1)
	target, _ := countingServer(t)
	wait := startWorkers(t, addrs, "-target", target.URL, "-protocol", "http1", "-vus", "1", "-duration", "500ms")
	// A controller without the token is refused, so it cannot start the worker.
	code, out := runCoordinator(&coordinateConfig{Workers: workerURLs(addrs), ReadyTimeout: 700 * time.Millisecond})
	if code != 1 || !strings.Contains(out, "wrong or missing token") && !strings.Contains(out, "not every worker was ready") {
		t.Fatalf("a controller without the token exited %d: %s", code, out)
	}
	// Run again with the token: the worker waited, so the second try works.
	code, out = runCoordinator(&coordinateConfig{Workers: workerURLs(addrs), Token: "secret"})
	if code != 0 {
		t.Fatalf("a controller with the token exited %d: %s", code, out)
	}
	wait()
}

func TestParseCoordinateArgs(t *testing.T) {
	cfg, err := parseCoordinateArgs([]string{"-worker", "http://a:1,http://b:1", "-worker", "http://c:1", "-threshold", "p95 < 1s", "-abort-on-breach", "-abort-grace", "1s", "-output", "json"})
	if err != nil || len(cfg.Workers) != 3 || !cfg.AbortGraceSet || len(cfg.Thresholds) != 1 {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	for _, args := range [][]string{
		{},
		{"-worker", "http://a:1", "scenario.js"},
		{"-worker", "http://a:1", "-output", "jsonl"},
		{"-worker", "http://a:1", "-ready-timeout", "0s"},
		{"-worker", "http://a:1", "-abort-on-breach"},
		{"-worker", "http://a:1", "-abort-grace", "1s", "-threshold", "p95 < 1s"},
		{"-worker", "http://a:1", "-threshold", "nonsense"},
		{"-worker", "http://a:1", "-thresholds", "/does/not/exist.json"},
	} {
		if _, err := parseCoordinateArgs(args); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
	if c := cmdCoordinate([]string{}); c != 2 {
		t.Errorf("cmdCoordinate without workers = %d, want 2", c)
	}
	if c := cmdCoordinate([]string{"-worker", "not-an-address"}); c != 2 {
		t.Errorf("cmdCoordinate bad -worker = %d, want 2", c)
	}
}
