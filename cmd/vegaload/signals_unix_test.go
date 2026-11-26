//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A real Ctrl-C stops a run gracefully: the load ends, teardown runs once
// with the setup data, and the exit code is 130.
func TestRun_CtrlCRunsTeardown(t *testing.T) {
	for _, lang := range []string{"js", "py"} {
		t.Run(lang, func(t *testing.T) {
			ls := newLifeServer(t)
			var path string
			if lang == "py" {
				skipWithoutPython(t)
				path = writeTemp(t, "life.py", lifeScenarioPy(ls.URL, "/it"))
			} else {
				path = writeTemp(t, "life.vl.js", lifeScenarioJS(ls.URL, "/it"))
			}
			// The handler is installed before setup runs, so the signal is
			// sent only once the load is under way.
			go func() {
				deadline := time.Now().Add(10 * time.Second)
				for ls.count("/it") == 0 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
			}()
			dir := t.TempDir()
			start := time.Now()
			code, _, stderr := captureCmd(t, func() int {
				return cmdRun([]string{"-no-live", "-no-report", "-audit-log", filepath.Join(dir, "a.log"),
					"-executor", "constant-arrival-rate", "-rate", "20", "-max-vus", "2", "-duration", "30s", path})
			})
			if code != 130 {
				t.Fatalf("exit %d, want 130: %s", code, stderr)
			}
			if took := time.Since(start); took > 15*time.Second {
				t.Fatalf("the stopped run took %v", took)
			}
			checkLifecycle(t, ls, nil)
		})
	}
}

// A Ctrl-C does not throw the run away: the numbers recorded so far are
// written to -out and the HTML report, marked interrupted, no threshold is
// judged, and the exit code is still 130.
func TestRun_CtrlCSavesThePartialResults(t *testing.T) {
	ls := newLifeServer(t)
	path := writeTemp(t, "life.vl.js", lifeScenarioJS(ls.URL, "/it"))
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for ls.count("/it") < 5 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
	}()
	dir := t.TempDir()
	out, html, junit := filepath.Join(dir, "out.json"), filepath.Join(dir, "report.html"), filepath.Join(dir, "junit.xml")
	code, stdout, stderr := captureCmd(t, func() int {
		return cmdRun([]string{"-no-live", "-no-open", "-audit-log", filepath.Join(dir, "a.log"),
			"-out", out, "-report", html, "-junit", junit, "-threshold", "p95 < 1h",
			"-executor", "constant-arrival-rate", "-rate", "20", "-max-vus", "2", "-duration", "30s", path})
	})
	if code != 130 {
		t.Fatalf("exit %d, want 130: %s", code, stderr)
	}
	res, err := loadReportJSON(out)
	if err != nil {
		t.Fatalf("-out was not written: %v\n%s", err, stderr)
	}
	if !res.Interrupted || res.Total < 5 {
		t.Fatalf("saved report: interrupted %v, total %d, want the partial numbers marked interrupted", res.Interrupted, res.Total)
	}
	if res.ThresholdsPassed != nil || len(res.Thresholds) != 0 {
		t.Fatalf("a partial run was judged against its thresholds: %+v", res.Thresholds)
	}
	if res.Elapsed <= 0 || res.Elapsed > 20*time.Second {
		t.Fatalf("elapsed %v, want the time the run really ran", res.Elapsed)
	}
	page, err := os.ReadFile(html)
	if err != nil || !strings.Contains(string(page), "interrupted: the run was stopped after") {
		t.Fatalf("the HTML report was not written or does not say it is interrupted: %v", err)
	}
	if !strings.Contains(stdout, "WARNING:  interrupted: the run was stopped after") {
		t.Errorf("the summary does not say the run was interrupted:\n%s", stdout)
	}
	if _, err := os.Stat(junit); err == nil {
		t.Error("-junit was written for a run that judged no gate")
	}
}
