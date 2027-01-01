package histogram

import (
	"math"
	"testing"
	"time"
)

func within(got, want time.Duration, rel float64) bool {
	return math.Abs(float64(got-want)) <= rel*float64(want)
}

func TestNewEmpty(t *testing.T) {
	if h := New(nil); h != nil {
		t.Errorf("New(nil) = %v, want nil", h)
	}
	if n := H(nil).Total(); n != 0 {
		t.Errorf("Total = %d", n)
	}
}

func TestPercentileWithinAlpha(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 1000; i++ {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}
	h := New(ds)
	if h.Total() != 1000 {
		t.Fatalf("Total = %d", h.Total())
	}
	for _, p := range []int{50, 90, 95, 99, 100} {
		want := time.Duration(p*10) * time.Millisecond // exact nearest-rank value
		if got := h.Percentile(float64(p)); !within(got, want, Alpha) {
			t.Errorf("p%d = %v, want %v ± %.0f%%", p, got, want, Alpha*100)
		}
	}
}

func TestSmallValuesShareBucketZero(t *testing.T) {
	h := New([]time.Duration{0, 1, -5})
	if len(h) != 1 || h[0] != 3 {
		t.Errorf("h = %v; everything at or below 1ns should fall into bucket 0", h)
	}
}

func TestMergeIsSumAndKeepsInputs(t *testing.T) {
	a := New([]time.Duration{time.Millisecond, time.Millisecond, time.Second})
	b := New([]time.Duration{time.Millisecond, time.Minute})
	got := Merge(a, b)

	if got.Total() != a.Total()+b.Total() {
		t.Errorf("Total = %d", got.Total())
	}
	for i, c := range got {
		if c != a[i]+b[i] {
			t.Errorf("bucket %d: %d, want %d", i, c, a[i]+b[i])
		}
	}
	if a.Total() != 3 || b.Total() != 2 {
		t.Error("Merge modified its argument")
	}
	// The same regardless of order.
	if m := Merge(b, a); m.Total() != got.Total() || len(m) != len(got) {
		t.Error("the result of Merge depends on order")
	}
	// Either side may be nil.
	if Merge(nil, a).Total() != a.Total() {
		t.Error("merge with nil")
	}
}

// Add one by one must give the same histogram as New over the same values.
func TestAddMatchesNew(t *testing.T) {
	ds := []time.Duration{time.Millisecond, 2 * time.Millisecond, 2 * time.Millisecond, 5 * time.Second, 0}
	var h H
	for _, d := range ds {
		h.Add(d)
	}
	want := New(ds)
	if len(h) != len(want) {
		t.Fatalf("got %v, want %v", h, want)
	}
	for i, c := range want {
		if h[i] != c {
			t.Errorf("bucket %d = %d, want %d", i, h[i], c)
		}
	}
}

// TestPercentileSaturates checks that a bucket whose representative does not fit in a Duration gives the largest
// Duration, not a wrapped (negative) one. The bucket of math.MaxInt64 has a representative above it, and a bucket number
// from a hand-edited result can be anything.
func TestPercentileSaturates(t *testing.T) {
	for name, h := range map[string]H{
		"MaxInt64":         New([]time.Duration{math.MaxInt64}),
		"MaxInt64 and one": New([]time.Duration{math.MaxInt64, math.MaxInt64 - 1}),
		"huge bucket":      {1 << 40: 1},
		"max bucket":       {math.MaxInt: 1},
	} {
		for _, p := range []int{1, 50, 100} {
			if got := h.Percentile(float64(p)); got != math.MaxInt64 {
				t.Errorf("%s: Percentile(%d) = %v, want the largest Duration", name, p, got)
			}
		}
	}
}

// A decimal percentile is not exact in binary; the rank must not move up because of the rounding error.
func TestRank(t *testing.T) {
	for _, c := range []struct {
		p    float64
		n    int
		want int
	}{
		{99.9, 1000, 999},
		{99.99, 10000, 9999},
		{99.9, 1001, 1000},
		{99.9, 999, 999},
		{50, 3, 2},
		{100, 7, 7},
		{0, 7, 1},
	} {
		if got := Rank(c.p, c.n); got != c.want {
			t.Errorf("Rank(%v, %d) = %d, want %d", c.p, c.n, got, c.want)
		}
	}
}
