// Package segment splits one load test across several VegaLoad processes,
// so that N workers together send the load one process would.
//
// A segment is "worker i of n", written "i/n" with i counted from 1. Each
// worker runs the same load shape scaled to its share: a count (VUs, a
// stage target, -max-vus) is divided so the shares add up to the total
// exactly, and a rate is divided evenly. The package knows nothing about
// the engine or a run; the caller applies the shares to its own settings.
package segment

import (
	"fmt"
	"strconv"
	"strings"
)

// Segment is worker Index (from 1) of Count workers. The zero value means
// "not split": every share is the whole.
type Segment struct {
	Index int
	Count int
}

// Parse reads "i/n", for example "2/5".
func Parse(s string) (Segment, error) {
	is, ns, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return Segment{}, fmt.Errorf("%q: want i/n, for example 2/5 (worker 2 of 5)", s)
	}
	i, err := strconv.Atoi(strings.TrimSpace(is))
	if err != nil {
		return Segment{}, fmt.Errorf("%q: worker number %q is not a whole number", s, is)
	}
	n, err := strconv.Atoi(strings.TrimSpace(ns))
	if err != nil {
		return Segment{}, fmt.Errorf("%q: worker count %q is not a whole number", s, ns)
	}
	seg := Segment{Index: i, Count: n}
	if err := seg.Validate(); err != nil {
		return Segment{}, err
	}
	return seg, nil
}

// Validate says why seg is not a usable segment, or nil.
func (s Segment) Validate() error {
	if s.Count < 1 {
		return fmt.Errorf("%d workers: want 1 or more", s.Count)
	}
	if s.Index < 1 || s.Index > s.Count {
		return fmt.Errorf("worker %d of %d: want a number from 1 to %d", s.Index, s.Count, s.Count)
	}
	return nil
}

// Split reports whether seg divides the load at all.
func (s Segment) Split() bool { return s.Count > 1 }

// String is "i/n".
func (s Segment) String() string { return fmt.Sprintf("%d/%d", s.Index, s.Count) }

// Share is this worker's part of a whole count. The first total%n workers
// get one more than the rest, so the shares of all workers add up to total.
func (s Segment) Share(total int) int {
	if !s.Split() || total <= 0 {
		return total
	}
	share := total / s.Count
	if s.Index <= total%s.Count {
		share++
	}
	return share
}

// Rate is this worker's part of a rate: an even split.
func (s Segment) Rate(total float64) float64 {
	if !s.Split() {
		return total
	}
	return total / float64(s.Count)
}

// Rows is where this worker starts in a data file and how far it steps
// between rows: worker i takes rows i-1, i-1+n, i-1+2n, ... (from 0), so
// no two workers draw the same row while the file lasts.
func (s Segment) Rows() (offset, stride uint64) {
	if !s.Split() {
		return 0, 1
	}
	return uint64(s.Index - 1), uint64(s.Count)
}

// ParseEnv is Parse with one more form, "env:NAME/n": the worker's number
// is the 0-based index in the environment variable NAME, plus one. It lets
// an indexed Kubernetes Job name each pod's segment with JOB_COMPLETION_INDEX.
func ParseEnv(s string, getenv func(string) string) (Segment, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), "env:")
	if !ok {
		return Parse(s)
	}
	name, ns, ok := strings.Cut(rest, "/")
	if !ok || name == "" {
		return Segment{}, fmt.Errorf("%q: want env:NAME/n, for example env:JOB_COMPLETION_INDEX/6", s)
	}
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return Segment{}, fmt.Errorf("%q: the environment variable %s is not set", s, name)
	}
	i, err := strconv.Atoi(v)
	if err != nil || i < 0 {
		return Segment{}, fmt.Errorf("%q: %s is %q, want a whole number from 0", s, name, v)
	}
	return Parse(fmt.Sprintf("%d/%s", i+1, ns))
}
