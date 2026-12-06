package report

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/record"
)

// failedBodyRecords are requests whose status line arrived but whose body read failed (#149), next to
// ordinary ones. The raw record keeps Code, but a failed request has no status class.
func failedBodyRecords(t0 time.Time) []record.Record {
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	return []record.Record{
		{Scenario: "s", Step: "a", Start: at(0), Latency: time.Millisecond, Code: 200},
		{Scenario: "s", Step: "a", Start: at(10), Latency: time.Millisecond, Code: 200, Err: record.ErrTimeout, TTFB: time.Millisecond / 2},
		{Scenario: "s", Step: "a", Start: at(20), Latency: time.Millisecond, Code: 503},
		{Scenario: "s", Step: "a", Start: at(30), Latency: time.Millisecond, Code: 503, Err: record.ErrOther, TTFB: time.Millisecond / 2},
		{Scenario: "s", Step: "a", Start: at(40), Latency: time.Millisecond, Err: record.ErrConnRefused},
	}
}

// checkDisjoint asserts the rule: every request is counted in Status or in Errors, never in both.
func checkDisjoint(t *testing.T, name string, q RequestStats) {
	t.Helper()
	status, errs := 0, 0
	for _, n := range q.Status {
		status += n
	}
	for _, n := range q.Errors {
		errs += n
	}
	if status+errs != q.Count {
		t.Errorf("%s: sum(Status)=%d + sum(Errors)=%d != Count=%d (status %v, errors %v)", name, status, errs, q.Count, q.Status, q.Errors)
	}
	if q.Status["2xx"] != 1 || q.Status["5xx"] != 1 || len(q.Status) != 2 {
		t.Errorf("%s: Status = %v, want 2xx=1 5xx=1", name, q.Status)
	}
	if q.Errors[record.ErrTimeout] != 1 || q.Errors[record.ErrOther] != 1 || q.Errors[record.ErrConnRefused] != 1 {
		t.Errorf("%s: Errors = %v, want timeout=1 other=1 connection_refused=1", name, q.Errors)
	}
}

func TestFailedBodyHasNoStatusClass(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reqs := failedBodyRecords(t0)

	t.Run("FromRaw", func(t *testing.T) {
		rep := FromRaw(&record.Raw{StartedAt: t0, Requests: reqs})
		checkDisjoint(t, "requests", rep.Requests)
		if got := rep.Requests.TTFB.Count; got != 2 {
			t.Errorf("TTFB count = %d, want 2 (the two failed bodies keep their TTFB)", got)
		}
		for i, p := range rep.Series {
			if p.HTTP5xx != 1 || p.Errors != 3 {
				t.Errorf("series[%d]: http_5xx=%d errors=%d, want 1 and 3", i, p.HTTP5xx, p.Errors)
			}
		}
	})

	t.Run("Aggregator", func(t *testing.T) {
		a := NewAggregator(t0)
		for _, r := range reqs {
			a.ObserveRequest(r)
		}
		rep := a.Report(time.Second)
		checkDisjoint(t, "requests", rep.Requests)
		for i, p := range rep.Series {
			if p.HTTP5xx != 1 || p.Errors != 3 {
				t.Errorf("series[%d]: http_5xx=%d errors=%d, want 1 and 3", i, p.HTTP5xx, p.Errors)
			}
		}
	})

	t.Run("thresholds", func(t *testing.T) {
		rep := FromRaw(&record.Raw{StartedAt: t0, Requests: reqs})
		// 1 of 5 requests is a 5xx response; the 503 whose body failed is an error, not a 5xx.
		if r := rep.Check(Threshold{Metric: "http_5xx_rate", Op: "<", Value: 0.25}); !r.Passed() {
			t.Errorf("http_5xx_rate<25%% failed: %+v", r)
		}
		if r := rep.Check(Threshold{Metric: "http_5xx_rate", Op: "<", Value: 0.15}); r.Passed() {
			t.Errorf("http_5xx_rate<15%% passed, want 1/5 = 20%%: %+v", r)
		}
	})

	t.Run("vegeta", func(t *testing.T) {
		var buf bytes.Buffer
		if err := WriteVegeta(&buf, &record.Raw{StartedAt: t0, Requests: reqs}); err != nil {
			t.Fatal(err)
		}
		var codes []uint16
		for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			var v vegetaResult
			if err := json.Unmarshal([]byte(l), &v); err != nil {
				t.Fatal(err)
			}
			if (v.Error != "") != (v.Code == 0) {
				t.Errorf("code %d with error %q: a failed request must have code 0 and an error, a successful one the opposite", v.Code, v.Error)
			}
			codes = append(codes, v.Code)
		}
		if want := []uint16{200, 0, 503, 0, 0}; !slices.Equal(codes, want) {
			t.Errorf("codes = %v, want %v", codes, want)
		}
	})
}
