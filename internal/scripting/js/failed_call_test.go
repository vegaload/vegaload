package js

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vegaload/vegaload/internal/report"
)

// A call that reaches no answer (DNS failure, refused connection, timeout) is counted as failed, hands the script a
// status 0 response, and lets it reach its sleep. Before, it threw, which ended the iteration before the sleep: a VU
// then looped without pause, 500 users sent 12,665 calls a second where about 500 were expected.
func TestFailedCallsDoNotSkipTheSleep(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }))
	defer slow.Close()
	// A port nothing listens on: bind one, then close it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + l.Addr().String()
	l.Close()

	cases := map[string]string{
		"dns":     `http://vegaload-no-such-host.invalid/x`,
		"refused": refused + "/x",
		"timeout": slow.URL + "/x",
	}
	for name, url := range cases {
		t.Run(name, func(t *testing.T) {
			script, err := Load(writeScript(t, "scenario.js", `
				export default function () {
					const r = http.get("`+url+`", { timeout: "100ms" });
					if (r.status !== 0 || r.ok !== false || !r.error) throw new Error("want a failed response, got " + JSON.stringify(r));
					let threw = false;
					try { r.json(); } catch (e) { threw = true; }
					if (!threw) throw new Error("json() on a failed call must throw");
					sleep(0.3);
				}
			`))
			if err != nil {
				t.Fatal(err)
			}
			vu, err := script.NewVU(nil, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer vu.Close()
			col := report.NewCollector()
			col.RequestsFromCalls()
			vu.SetCallRecorder(col)

			start := time.Now()
			if err := vu.Iteration(context.Background()); err != nil {
				t.Fatalf("the iteration ended with %v, want it to reach its sleep and finish", err)
			}
			if took := time.Since(start); took < 300*time.Millisecond {
				t.Fatalf("the iteration took %s: the sleep after the failed call did not run", took)
			}
			res := col.Finish("fixed-vus", time.Second)
			if res.Total != 1 || res.Failed != 1 {
				t.Fatalf("want the failed call recorded once, got %d requests, %d failed", res.Total, res.Failed)
			}
		})
	}
}

// A mistake in the call itself is still an error that stops the script, not a failed response.
func TestBadCallStillThrows(t *testing.T) {
	script, err := Load(writeScript(t, "scenario.js", `export default function () { http.get("http://x.invalid/", { redirects: -1 }); }`))
	if err != nil {
		t.Fatal(err)
	}
	vu, err := script.NewVU(nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer vu.Close()
	if err := vu.Iteration(context.Background()); err == nil {
		t.Fatal("a call with an invalid option must still throw")
	}
}
