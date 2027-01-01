package report

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// millis returns 1ms, 2ms, ... n ms, so the nearest-rank value of any percentile is easy to tell.
func millis(n int) []time.Duration {
	ds := make([]time.Duration, n)
	for i := range ds {
		ds[i] = time.Duration(i+1) * time.Millisecond
	}
	return ds
}

// withinAlpha reports whether got is within the histogram's 1% relative error of want.
func withinAlpha(got, want time.Duration) bool {
	return (got - want).Abs() <= want/100
}

func TestLatencyPercentile(t *testing.T) {
	l := newLatency(millis(10000))
	for _, c := range []struct {
		p    float64
		want time.Duration
	}{
		{75, 7500 * time.Millisecond},
		{99.9, 9990 * time.Millisecond},
		{99.99, 9999 * time.Millisecond},
	} {
		got, ok := l.Percentile(c.p)
		if !ok || !withinAlpha(got, c.want) {
			t.Errorf("Percentile(%v) = %v, %t, want about %v", c.p, got, ok, c.want)
		}
	}
	// The stored percentiles and max stay exact.
	for p, want := range map[float64]time.Duration{50: l.P50, 90: l.P90, 95: l.P95, 99: l.P99, 100: l.Max} {
		if got, ok := l.Percentile(p); !ok || got != want {
			t.Errorf("Percentile(%v) = %v, %t, want exactly %v", p, got, ok, want)
		}
	}
	for _, p := range []float64{0, -1, 100.1} {
		if _, ok := l.Percentile(p); ok {
			t.Errorf("Percentile(%v) must not be ok", p)
		}
	}
	if _, ok := (Latency{}).Percentile(99); ok {
		t.Error("an empty Latency must not be ok")
	}

	// Without a histogram (version 1 JSON) only the stored values can be answered.
	l.hist = nil
	if _, ok := l.Percentile(99.9); ok {
		t.Error("Percentile(99.9) without a histogram must not be ok")
	}
	if got, ok := l.Percentile(99); !ok || got != l.P99 {
		t.Errorf("Percentile(99) without a histogram = %v, %t, want %v", got, ok, l.P99)
	}
}

func TestPercentileThresholds(t *testing.T) {
	for _, s := range []string{
		"p75<1s", "p99.9<1s", "p99.99{step=login}<1s", "corrected_p99.9<1s", "ttfb_p99.9<1s",
		"iteration_p99.9<1s", "iteration_active_p99.9{scenario=a}<1s",
	} {
		th, err := ParseThreshold(s)
		if err != nil {
			t.Errorf("ParseThreshold(%q): %v", s, err)
		} else if th.String() != s {
			t.Errorf("String() = %q, want %q", th.String(), s)
		}
	}
	for _, s := range []string{"p<1s", "p0<1s", "p100<1s", "p101<1s", "p-1<1s", "p+9<1s", "p1e1<1s", "p.5<1s", "p5.<1s", "p9.9.9<1s", "pNaN<1s"} {
		if _, err := ParseThreshold(s); err == nil {
			t.Errorf("ParseThreshold(%q) must fail", s)
		}
	}

	th, err := ParseThreshold("p99.9<9s")
	if err != nil {
		t.Fatal(err)
	}
	r := &Report{Requests: RequestStats{Count: 10000, Latency: newLatency(millis(10000))}}
	if got := r.Check(th)[0]; got.Pass || got.Note != "" || !withinAlpha(time.Duration(got.Actual), 9990*time.Millisecond) {
		t.Errorf("Check = %+v, want a failure with about 9.99s", got)
	}
	r.Requests.Latency.hist = nil
	if got := r.Check(th)[0]; got.Pass || got.Note != "no data" {
		t.Errorf("Check without a histogram = %+v, want no data", got)
	}
}

func TestSummaryShowsTailPercentile(t *testing.T) {
	for _, c := range []struct {
		n    int
		want bool
	}{{999, false}, {1000, true}} {
		r := &Report{Requests: RequestStats{Count: c.n, Latency: newLatency(millis(c.n))}}
		var text, page bytes.Buffer
		r.Print(&text)
		if err := r.WriteHTML(&page); err != nil {
			t.Fatal(err)
		}
		for name, out := range map[string]string{"text": text.String(), "html": page.String()} {
			if got := strings.Contains(out, "p99.9"); got != c.want {
				t.Errorf("%s with %d requests: p99.9 shown = %t, want %t", name, c.n, got, c.want)
			}
		}
	}
}

// The stored percentiles of a report built from raw data are exact and p99.9 comes from the histogram, which is
// off by up to 1%, so without clamping to the neighbouring values p99.9 could come out below p99.
func TestPercentileKeepsOrder(t *testing.T) {
	var ps []float64
	for p := 1.0; p < 100; p += 0.5 {
		ps = append(ps, p)
	}
	ps = append(ps, 99.9, 99.99)
	bad := 0
	for ms := 1; ms <= 2000; ms++ {
		main := time.Duration(ms) * time.Millisecond
		ds := make([]time.Duration, 1000)
		for i := range ds {
			ds[i] = main
		}
		ds[0], ds[999] = main/2, main*2
		l := newLatency(ds)
		prev := time.Duration(0)
		for _, p := range ps {
			got, ok := l.Percentile(p)
			if !ok || got < prev {
				bad++
				t.Errorf("main=%v: Percentile(%v) = %v after %v", main, p, got, prev)
				break
			}
			prev = got
		}
		if got, _ := l.Percentile(99.9); got < l.P99 || got > l.Max {
			t.Errorf("main=%v: p99.9 = %v is outside [P99 %v, Max %v]", main, got, l.P99, l.Max)
		}
		if bad > 5 {
			return
		}
	}
	// The case from the review: 744ms, 998 of 1.488s, 2.976s.
	ds := make([]time.Duration, 1000)
	for i := range ds {
		ds[i] = 1488 * time.Millisecond
	}
	ds[0], ds[999] = 744*time.Millisecond, 2976*time.Millisecond
	l := newLatency(ds)
	if got, _ := l.Percentile(99.9); got < l.P99 {
		t.Errorf("p99.9 = %v is below p99 = %v", got, l.P99)
	}
}
