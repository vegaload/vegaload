package report

import (
	"strings"
	"testing"
	"time"
)

func sampleBreakpoint() *Result {
	broke := BreakpointStep{Step: 3, VUs: 120, Requests: 900, Failed: 400, ErrorRate: 0.44, RPS: 300, P95: 2 * time.Second, Broken: true, Reason: "error rate 44.4% is above 5.0%"}
	return &Result{Executor: "breakpoint", Breakpoint: &BreakpointResult{
		Steps: []BreakpointStep{
			{Step: 1, VUs: 40, Requests: 1200, RPS: 30, P95: 20 * time.Millisecond},
			{Step: 2, VUs: 80, Requests: 2400, RPS: 60, P95: 40 * time.Millisecond},
			broke,
		},
		Survived:     &BreakpointSurvived{VUs: 80, RPS: 60, PeakRPS: 60, Requests: 3600},
		Broke:        &broke,
		BrokeBecause: broke.Reason,
		MaxErrorRate: 0.05, MaxP95: 5 * time.Second,
	}}
}

func TestBreakpointHeadline(t *testing.T) {
	got := breakpointHeadline(sampleBreakpoint().Breakpoint)
	for _, want := range []string{"Survived 80 VUs", "60.0 RPS", "3600 requests", "Broke at 120 VUs"} {
		if !strings.Contains(got, want) {
			t.Errorf("headline %q missing %q", got, want)
		}
	}
	none := &BreakpointResult{Survived: &BreakpointSurvived{VUs: 200, RPS: 10, PeakRPS: 10, Requests: 5}}
	if h := breakpointHeadline(none); !strings.Contains(h, "No breaking point found") {
		t.Errorf("a run that never broke should say so: %q", h)
	}
	first := &BreakpointResult{Broke: &BreakpointStep{VUs: 10}, BrokeBecause: "no request completed"}
	if h := breakpointHeadline(first); !strings.Contains(h, "first step") {
		t.Errorf("first-step break should say so: %q", h)
	}
}

func TestBreakpointRendering(t *testing.T) {
	res := sampleBreakpoint()
	out := renderHTML(res)
	for _, want := range []string{"<h2>Breakpoint</h2>", "BROKEN", "Survived 80 VUs"} {
		if !strings.Contains(out, want) {
			t.Errorf("html missing %q", want)
		}
	}
	md := MarkdownSummary(res)
	for _, want := range []string{"### Breakpoint", "| BROKEN | 3 | 120 |", "| OK | 2 | 80 |"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q in:\n%s", want, md)
		}
	}
	if strings.Contains(renderHTML(&Result{Executor: "fixed-vus"}), "Breakpoint") {
		t.Error("a run without a breakpoint block should not show one")
	}
}
