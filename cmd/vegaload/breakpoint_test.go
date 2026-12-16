package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vegaload/vegaload/internal/segment"
)

// A server with room for five requests at once refuses the rest, so the
// breakpoint run must stop on the step that goes past five users.
func TestRunBreakpoint_FindsTheCapacity(t *testing.T) {
	sem := make(chan struct{}, 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
			time.Sleep(3 * time.Millisecond)
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	cfg, err := parseRunArgs([]string{"-executor", "breakpoint", "-target", srv.URL, "-protocol", "http1",
		"-step-vus", "2", "-step-duration", "400ms", "-max-vus", "20", "-no-report", "-yes"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := runScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bp := res.Breakpoint
	if bp == nil || bp.Broke == nil || bp.Survived == nil {
		t.Fatalf("want a survived and a broken step, got %+v", bp)
	}
	if bp.Survived.VUs != 4 || bp.Broke.VUs != 6 {
		t.Errorf("survived %d VUs and broke at %d, want 4 and 6", bp.Survived.VUs, bp.Broke.VUs)
	}
	if bp.Survived.Requests == 0 || bp.Survived.RPS <= 0 {
		t.Errorf("survived numbers are empty: %+v", bp.Survived)
	}
	var out bytes.Buffer
	printResult(&out, res)
	for _, want := range []string{"breakpoint (a step is broken", "BROKEN", "survived: 4 VUs", "broke at: 6 VUs"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text summary missing %q:\n%s", want, out.String())
		}
	}
}

func TestRunBreakpoint_RejectsBadShapeAndSplit(t *testing.T) {
	for name, args := range map[string][]string{
		"no step":  {"-executor", "breakpoint", "-target", "http://127.0.0.1:1", "-protocol", "http1", "-step-vus", "0"},
		"max low":  {"-executor", "breakpoint", "-target", "http://127.0.0.1:1", "-protocol", "http1", "-start-vus", "10", "-max-vus", "5"},
		"bad rate": {"-executor", "breakpoint", "-target", "http://127.0.0.1:1", "-protocol", "http1", "-break-error-rate", "5"},
	} {
		cfg, err := parseRunArgs(args)
		if err == nil {
			_, err = buildExecutor(cfg)
		}
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	cfg, err := parseRunArgs([]string{"-executor", "breakpoint", "-target", "http://127.0.0.1:1", "-protocol", "http1"})
	if err != nil {
		t.Fatal(err)
	}
	seg, err := segment.Parse("1/2")
	if err != nil {
		t.Fatal(err)
	}
	if err := applySegment(cfg, seg); err == nil || !strings.Contains(err.Error(), "cannot be split") {
		t.Errorf("a split breakpoint run should be refused, got %v", err)
	}
}
