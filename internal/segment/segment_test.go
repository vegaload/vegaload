package segment

import "testing"

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    Segment
		wantErr bool
	}{
		{"1/1", Segment{1, 1}, false},
		{"2/5", Segment{2, 5}, false},
		{" 3 / 3 ", Segment{3, 3}, false},
		{"0/3", Segment{}, true},
		{"4/3", Segment{}, true},
		{"1/0", Segment{}, true},
		{"x/3", Segment{}, true},
		{"1/y", Segment{}, true},
		{"2", Segment{}, true},
	} {
		got, err := Parse(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("Parse(%q) error = %v, want error %v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("Parse(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestShareAddsUpToTotal(t *testing.T) {
	for _, total := range []int{0, 1, 2, 7, 10, 11, 100, 101} {
		for n := 1; n <= 7; n++ {
			sum := 0
			for i := 1; i <= n; i++ {
				share := Segment{i, n}.Share(total)
				sum += share
				if diff := share - total/n; diff < 0 || diff > 1 {
					t.Fatalf("Share(%d) of %d/%d = %d: not an even split", total, i, n, share)
				}
			}
			if sum != total {
				t.Fatalf("shares of %d over %d workers add up to %d", total, n, sum)
			}
		}
	}
}

func TestShareUnsplit(t *testing.T) {
	if got := (Segment{}).Share(9); got != 9 {
		t.Fatalf("zero segment Share(9) = %d, want 9", got)
	}
	if got := (Segment{}).Rate(4.5); got != 4.5 {
		t.Fatalf("zero segment Rate(4.5) = %g, want 4.5", got)
	}
}

func TestRate(t *testing.T) {
	if got := (Segment{2, 4}).Rate(100); got != 25 {
		t.Fatalf("Rate(100) of 2/4 = %g, want 25", got)
	}
}

func TestRows(t *testing.T) {
	if off, stride := (Segment{}).Rows(); off != 0 || stride != 1 {
		t.Fatalf("zero segment Rows() = %d, %d, want 0, 1", off, stride)
	}
	if off, stride := (Segment{3, 4}).Rows(); off != 2 || stride != 4 {
		t.Fatalf("3/4 Rows() = %d, %d, want 2, 4", off, stride)
	}
}

func TestString(t *testing.T) {
	if got := (Segment{2, 5}).String(); got != "2/5" {
		t.Fatalf("String() = %q", got)
	}
}

func TestParseEnv(t *testing.T) {
	env := map[string]string{"IDX": "2", "BAD": "x", "NEG": "-1"}
	get := func(k string) string { return env[k] }
	if got, err := ParseEnv("env:IDX/6", get); err != nil || got != (Segment{Index: 3, Count: 6}) {
		t.Errorf("env:IDX/6 = %v, %v", got, err)
	}
	if got, err := ParseEnv("2/5", get); err != nil || got != (Segment{Index: 2, Count: 5}) {
		t.Errorf("plain 2/5 = %v, %v", got, err)
	}
	for _, s := range []string{"env:IDX", "env:/3", "env:MISSING/3", "env:BAD/3", "env:NEG/3", "env:IDX/0", "env:IDX/2"} {
		if _, err := ParseEnv(s, get); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
