package netapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// cookieEchoServer sets the cookie sid=abc on /login, and answers every
// other path with the Cookie header lines it received.
func cookieEchoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "abc", Path: "/"})
			return
		}
		_, _ = w.Write([]byte(strings.Join(r.Header.Values("Cookie"), "|")))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A script that sets its own Cookie header is in charge of that call: the
// jar adds nothing to it, so the server never sees one name twice.
func TestHTTPClient_OwnCookieHeaderIsNotMixedWithTheJar(t *testing.T) {
	srv := cookieEchoServer(t)
	ctx := context.Background()
	c := NewHTTPClient(nil, time.Second)
	defer c.Close()
	get := func(path string, headers map[string]string) string {
		t.Helper()
		resp, err := c.Do(ctx, "GET", srv.URL+path, nil, Options{Headers: headers})
		if err != nil {
			t.Fatal(err)
		}
		return string(resp.Body)
	}

	get("/login", nil)
	if got := get("/me", nil); got != "sid=abc" {
		t.Fatalf("the jar did not send its cookie: %q", got)
	}
	if got := get("/me", map[string]string{"Cookie": "sid=own"}); got != "sid=own" {
		t.Fatalf("a Cookie header the script set was joined with the jar's: %q", got)
	}
	// A lower-case name is the same header.
	if got := get("/me", map[string]string{"cookie": "theme=dark"}); got != "theme=dark" {
		t.Fatalf("a lower-case cookie header was joined with the jar's: %q", got)
	}
	// The next call has no header of its own, so the jar sends again.
	if got := get("/me", nil); got != "sid=abc" {
		t.Fatalf("the jar stopped sending after a call with its own header: %q", got)
	}
}

// A call with its own Cookie header still lets the jar keep what the server
// sets, so a later call without one sends it.
func TestHTTPClient_OwnCookieHeaderStillStoresSetCookie(t *testing.T) {
	srv := cookieEchoServer(t)
	ctx := context.Background()
	c := NewHTTPClient(nil, time.Second)
	defer c.Close()
	if _, err := c.Do(ctx, "GET", srv.URL+"/login", nil, Options{Headers: map[string]string{"Cookie": "x=1"}}); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(ctx, "GET", srv.URL+"/me", nil, Options{})
	if err != nil || string(resp.Body) != "sid=abc" {
		t.Fatalf("the cookie set on a call with its own header was lost: %v %q", err, resp.Body)
	}
}
