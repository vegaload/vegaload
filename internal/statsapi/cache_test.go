package statsapi

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeAddr(t *testing.T) {
	for in, want := range map[string]string{
		"9093":           "127.0.0.1:9093",
		"0":              "127.0.0.1:0",
		":9093":          ":9093",
		"0.0.0.0:9093":   "0.0.0.0:9093",
		"127.0.0.1:9093": "127.0.0.1:9093",
		"localhost:9093": "localhost:9093",
		"[::1]:9093":     "[::1]:9093",
		"":               "",
		"host":           "host",
	} {
		if got := NormalizeAddr(in); got != want {
			t.Errorf("NormalizeAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

// A bare port listens on this machine only, so a user who types a port does
// not publish the numbers to the network by accident.
func TestListenBarePortIsLoopback(t *testing.T) {
	s, err := Listen("0")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	host, _, err := net.SplitHostPort(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("a bare port listens on %s, want a loopback address", s.Addr())
	}
}

func TestCachedRunsOncePerTTL(t *testing.T) {
	var calls atomic.Int64
	f := Cached(func() Stats {
		calls.Add(1)
		return Stats{TotalRequests: calls.Load()}
	}, 50*time.Millisecond)

	first := f()
	if again := f(); again.TotalRequests != first.TotalRequests || calls.Load() != 1 {
		t.Fatalf("a second read inside the ttl ran the source again: %d calls", calls.Load())
	}
	time.Sleep(80 * time.Millisecond)
	if next := f(); next.TotalRequests != 2 || calls.Load() != 2 {
		t.Fatalf("after the ttl: totalRequests %d after %d calls, want a fresh snapshot", next.TotalRequests, calls.Load())
	}
}

// Readers that arrive together share one snapshot instead of each making
// their own.
func TestCachedSharesOneSnapshotAmongConcurrentReaders(t *testing.T) {
	var calls atomic.Int64
	f := Cached(func() Stats {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return Stats{TotalRequests: 7}
	}, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := f().TotalRequests; got != 7 {
				t.Errorf("totalRequests = %d, want 7", got)
			}
		}()
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("the source ran %d times for 20 readers, want 1", n)
	}
}

func TestCachedWithNoTTLRunsEveryTime(t *testing.T) {
	var calls atomic.Int64
	f := Cached(func() Stats { calls.Add(1); return Stats{} }, 0)
	f()
	f()
	if calls.Load() != 2 {
		t.Fatalf("%d calls, want 2 with the cache off", calls.Load())
	}
}

// Freezing replaces a cached source, so the final numbers are exact and not
// up to a ttl old.
func TestFreezeReplacesACachedSource(t *testing.T) {
	s, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetSource(Cached(func() Stats { return Stats{TotalRequests: 1, State: StateRunning} }, time.Minute))
	if got := s.source().TotalRequests; got != 1 {
		t.Fatalf("running source = %d", got)
	}
	s.Freeze(Stats{TotalRequests: 2, State: StateFinished})
	if got := s.source(); got.TotalRequests != 2 || got.State != StateFinished {
		t.Fatalf("after Freeze: %+v", got)
	}
}
