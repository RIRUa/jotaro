// Package report aggregates and outputs the results (Report) of a load test.
//
// It aggregates records (record.Record and so on) in one go (BuildReport / FromRaw) or incrementally while a run is
// in progress (Aggregator), writes them as text, JSON or HTML (Write), combines several results (MergeReports),
// compares two results (Compare), and checks them against thresholds (Threshold / Report.Check).
// A result can also be exported as a vegeta-compatible record stream (WriteVegeta) or as a per-second CSV
// (Report.WriteSeriesCSV).
package report

import (
	"fmt"
	"slices"
	"time"

	"github.com/RIRUa/jotaro/internal/histogram"
	"github.com/RIRUa/jotaro/record"
)

// Latency is a distribution of durations.
//
// Count, Min, Max and Mean are always exact. Whether P50 to P99 are exact depends on how the Report was built:
//
//   - BuildReport and FromRaw see every record. They use the nearest-rank method, so each percentile
//     is an actually observed value.
//   - Run aggregates with an Aggregator (with or without Plan.Raw), and MergeReports adds histograms.
//     There each percentile is the representative value of a histogram bucket, within 1% relative error of the true value
//     and clamped to [Min, Max]. It is generally not an observed value. (MergeReports has a less precise
//     fallback for reports without a histogram, and leaves a Latency unchanged when the others are empty;
//     see MergeReports.)
//
// A Report read from JSON keeps the kind of percentiles it was written with.
// For exact percentiles of a run, write Plan.Raw and aggregate it again with FromRaw.
//
// Other percentiles, such as p99.9, are not stored; Percentile computes them from the histogram.
//
// A Latency with Count 0 has every other field at 0.
type Latency struct {
	// Count is the number of observations.
	Count int
	Min   time.Duration
	Mean  time.Duration
	// P50 to P99 are the 50th, 90th, 95th and 99th percentiles.
	P50 time.Duration
	P90 time.Duration
	P95 time.Duration
	P99 time.Duration
	Max time.Duration

	// hist is the histogram of the distribution. MergeReports uses it to recompute percentiles.
	hist histogram.H
}

// Percentile returns the p-th percentile, for 0 < p <= 100.
//
// For 50, 90, 95 and 99 it returns P50, P90, P95 and P99, and for 100 it returns Max. Any other percentile
// is computed from the histogram, so it is an approximation within 1% relative error, even for a Report built
// from raw data whose stored percentiles are exact. It is clamped between the neighbouring known values
// (Min, P50, P90, P95, P99, Max), so the percentiles never come out of order: p99.9 is never below P99.
//
// ok is false when there is nothing to answer from: Count is 0, p is out of range, or p needs the histogram
// and there is none (for example a Latency read from version 1 JSON).
func (l Latency) Percentile(p float64) (d time.Duration, ok bool) {
	// The negated form also rejects NaN.
	if l.Count == 0 || !(p > 0 && p <= 100) {
		return 0, false
	}
	switch p {
	case 50:
		return l.P50, true
	case 90:
		return l.P90, true
	case 95:
		return l.P95, true
	case 99:
		return l.P99, true
	case 100:
		return l.Max, true
	}
	// A histogram that does not match Count would give the percentile of some other distribution.
	if l.hist.Total() != l.Count {
		return 0, false
	}
	// The true value lies between the known values on either side, so clamping to them never adds error
	// and keeps the order of the percentiles even when the stored ones are exact and this one is not.
	lo, hi := l.Min, l.P50
	switch {
	case p > 99:
		lo, hi = l.P99, l.Max
	case p > 95:
		lo, hi = l.P95, l.P99
	case p > 90:
		lo, hi = l.P90, l.P95
	case p > 50:
		lo, hi = l.P50, l.P90
	}
	return min(max(l.hist.Percentile(p), lo), max(lo, hi)), true
}

// tailSamples is the number of observations from which a summary shows p99.9. With fewer,
// its nearest-rank position is the last one, so it would only repeat max.
const tailSamples = 1000

// tail returns p99.9 when there are enough observations for it to be worth showing.
func (l Latency) tail() (time.Duration, bool) {
	if l.Count < tailSamples {
		return 0, false
	}
	return l.Percentile(99.9)
}

// newLatency summarizes ds without modifying it.
func newLatency(ds []time.Duration) Latency {
	return newLatencyOwned(slices.Clone(ds))
}

// newLatencyOwned is like newLatency, but sorts s in place (no copy).
// Pass it temporary slices built during aggregation to avoid huge copies.
func newLatencyOwned(s []time.Duration) Latency {
	if len(s) == 0 {
		return Latency{}
	}
	slices.Sort(s)

	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	return Latency{
		Count: len(s),
		Min:   s[0],
		Mean:  sum / time.Duration(len(s)),
		P50:   percentile(s, 50),
		P90:   percentile(s, 90),
		P95:   percentile(s, 95),
		P99:   percentile(s, 99),
		Max:   s[len(s)-1],
		hist:  histogram.New(s),
	}
}

// percentile returns the p-th percentile of the ascending-sorted s by the nearest-rank method.
func percentile(s []time.Duration, p int) time.Duration {
	rank := (p*len(s) + 99) / 100 // ceil(p/100 * n)
	return s[max(rank, 1)-1]
}

// RequestStats is the aggregate per request.
type RequestStats struct {
	Count   int
	Latency Latency // includes requests that ended in a network error
	TTFB    Latency // only requests that received a response
	// DNS / Connect / TLS cover only requests in which that phase actually happened
	// (requests that reused a connection, and TLS over plain http, are not included).
	DNS     Latency
	Connect Latency
	TLS     Latency
	// NewConns is the number of connections that were opened, counted on the request that used the connection
	// first, and ReusedConns the number of requests that used a connection some earlier request had already used.
	// So NewConns is the number of connections that carried at least one request, which is what a server
	// counts as accepted connections that served something. It does not use net/http's "reused" flag, which also
	// marks a freshly dialed connection that was parked in the idle pool before any request used it.
	// A connection that was dialed but never carried a request is not counted: one still idle when the run ends,
	// one that failed to connect (which shows up as an error instead), and, with HTTP/2, the extra connections
	// that net/http dials at start-up and closes unused. So the number of connections a server accepts can be
	// higher than NewConns, by many with HTTP/2. Requests that failed before getting a connection are in neither.
	// With HTTP/2 one connection serves many requests, so NewConns stays small.
	// A transport that dials TLS by itself falls back to net/http's flag, which undercounts.
	NewConns    int
	ReusedConns int
	// Corrected is the time since the scheduled start (after Coordinated Omission correction).
	// In the closed model it is the same as Latency.
	Corrected Latency

	Status map[string]int         // count per status class such as "2xx"
	Errors map[record.ErrKind]int // breakdown of network errors

	BytesIn  int64
	BytesOut int64
}

// ReuseRate is the share of requests that reused a connection (0 to 1). It is 0 when there is no connection record.
func (q RequestStats) ReuseRate() float64 {
	if n := q.NewConns + q.ReusedConns; n > 0 {
		return float64(q.ReusedConns) / float64(n)
	}
	return 0
}

// StepStats is the aggregate per u.Step.
type StepStats struct {
	Name     string
	Count    int
	Failed   int
	Duration Latency
	Errors   map[record.ErrKind]int // breakdown of step failures
	Requests RequestStats
}

// IterationStats is the aggregate for one run of a scenario.
type IterationStats struct {
	Count  int
	Failed int
	Active Latency // time without Think
	Total  Latency // time including Think
	Errors map[record.ErrKind]int
}

// ScenarioReport is the aggregate per scenario.
type ScenarioReport struct {
	Name       string
	Iterations IterationStats
	Steps      []StepStats // in the order they first ran
}

// Report is the aggregated result of the whole run.
type Report struct {
	// Open reports whether the run used Arrival (the open model).
	Open bool
	// Dropped is the number of arrivals that were not run because of the concurrency cap.
	Dropped int

	// StartedAt is when the run started (UTC). Zero if unknown.
	StartedAt time.Time
	Elapsed   time.Duration
	Requests  RequestStats
	Scenarios []ScenarioReport // in the order they first ran
	// Series is the per-second aggregate since StartedAt. nil when there is no StartedAt.
	Series []SeriesPoint
	// Health is the per-second health of the load generator since StartedAt. Only set when the run was done with Run.
	Health []record.HealthPoint
	// Meta describes what was run. nil if unknown: Run sets it, and results of older versions and those
	// of BuildReport do not have it.
	Meta *record.Meta
}

// RPS is the number of requests per second.
func (r *Report) RPS() float64 {
	return perSecond(r.Requests.Count, r.Elapsed)
}

// perSecond is n divided by elapsed in seconds, or 0 when no time has passed.
func perSecond(n int, elapsed time.Duration) float64 {
	if elapsed <= 0 {
		return 0
	}
	return float64(n) / elapsed.Seconds()
}

// FromRaw aggregates raw data.
//
// Counts, errors and the time series match the Report that Run returned for the same run, but the
// percentiles do not: FromRaw sees every record, so its percentiles are exact, while Run's are approximate
// (see Latency). The two differ by up to 1%.
func FromRaw(raw *record.Raw) *Report {
	rep := BuildReport(raw.Requests, raw.Steps, raw.Iterations, raw.Elapsed)
	rep.Open = raw.Open
	rep.Dropped = raw.Dropped
	if !raw.StartedAt.IsZero() {
		rep.StartedAt = wallUTC(raw.StartedAt)
	}
	rep.Health = raw.Health
	rep.Meta = raw.Meta.Clone()
	return rep
}

// BuildReport aggregates from records.
//
// Scenarios and steps are listed in the order they first started, and each step's requests
// are matched to it by scenario and step name.
// When elapsed is 0, the run time is taken from the first start to the last end among the records.
func BuildReport(reqs []record.Record, steps []record.StepRecord, iters []record.IterationRecord, elapsed time.Duration) *Report {
	if elapsed == 0 {
		elapsed = observedSpan(reqs, iters)
	}
	// The series is built from origin as is: if the records carry a monotonic clock reading, so does origin, and
	// start offsets are then measured on the same clock as Duration. A wall-clock-only origin would mix the two,
	// and consecutive iterations of one user could overlap by a few microseconds (the wall and the monotonic
	// reading are taken separately), which counts one more running iteration. Only the reported StartedAt is wall-only.
	origin := observedStart(reqs, steps, iters)
	rep := &Report{StartedAt: wallUTC(origin), Elapsed: elapsed, Requests: requestStats(reqs, nil)}
	rep.Series = buildSeries(origin, reqs, iters)

	type stepKey struct{ scenario, step string }
	var (
		scenarios []*ScenarioReport
		byName    = map[string]*ScenarioReport{}
		stepDurs  = map[stepKey][]time.Duration{}
		stepAt    = map[stepKey]int{}   // index into sc.Steps; not held as a pointer because append can move it
		stepReqs  = map[stepKey][]int{} // indexes into reqs; the records themselves are not copied
	)
	scenario := func(name string) *ScenarioReport {
		sc, ok := byName[name]
		if !ok {
			sc = &ScenarioReport{Name: name}
			byName[name] = sc
			scenarios = append(scenarios, sc)
		}
		return sc
	}

	for i, r := range reqs {
		k := stepKey{r.Scenario, r.Step}
		stepReqs[k] = append(stepReqs[k], i)
	}

	// Sort by start time to decide the order in which things first ran.
	sortedIters := slices.Clone(iters)
	slices.SortStableFunc(sortedIters, func(a, b record.IterationRecord) int { return a.Start.Compare(b.Start) })
	sortedSteps := slices.Clone(steps)
	slices.SortStableFunc(sortedSteps, func(a, b record.StepRecord) int { return a.Start.Compare(b.Start) })

	var (
		activeDurs = map[string][]time.Duration{}
		totalDurs  = map[string][]time.Duration{}
	)
	for _, it := range sortedIters {
		sc := scenario(it.Scenario)
		sc.Iterations.Count++
		if it.Err != record.ErrNone {
			sc.Iterations.Failed++
			sc.Iterations.Errors = count(sc.Iterations.Errors, it.Err)
		}
		activeDurs[it.Scenario] = append(activeDurs[it.Scenario], it.Active())
		totalDurs[it.Scenario] = append(totalDurs[it.Scenario], it.Duration)
	}
	for _, st := range sortedSteps {
		sc := scenario(st.Scenario)
		k := stepKey{st.Scenario, st.Step}
		i, ok := stepAt[k]
		if !ok {
			sc.Steps = append(sc.Steps, StepStats{Name: st.Step})
			i = len(sc.Steps) - 1
			stepAt[k] = i
		}
		ss := &sc.Steps[i]
		ss.Count++
		if st.Err != record.ErrNone {
			ss.Failed++
			ss.Errors = count(ss.Errors, st.Err)
		}
		stepDurs[k] = append(stepDurs[k], st.Duration)
	}
	// Also pick up scenarios that have requests but no step records.
	for k := range stepReqs {
		scenario(k.scenario)
	}

	for _, sc := range scenarios {
		sc.Iterations.Active = newLatencyOwned(activeDurs[sc.Name])
		sc.Iterations.Total = newLatencyOwned(totalDurs[sc.Name])
		for i := range sc.Steps {
			ss := &sc.Steps[i]
			k := stepKey{sc.Name, ss.Name}
			ss.Duration = newLatencyOwned(stepDurs[k])
			ss.Requests = requestStats(reqs, stepReqs[k])
		}
		rep.Scenarios = append(rep.Scenarios, *sc)
	}
	return rep
}

// requestStats aggregates the entries of reqs at the positions in at, or all of them if at is nil.
func requestStats(reqs []record.Record, at []int) RequestStats {
	n := len(reqs)
	if at != nil {
		n = len(at)
	}
	st := RequestStats{Count: n}
	lat, corrected := make([]time.Duration, 0, n), make([]time.Duration, 0, n)
	var ttfb, dns, connect, tlsd []time.Duration
	for j := 0; j < n; j++ {
		i := j
		if at != nil {
			i = at[j]
		}
		r := &reqs[i]
		lat = append(lat, r.Latency)
		corrected = append(corrected, r.Corrected())
		if r.TTFB > 0 {
			ttfb = append(ttfb, r.TTFB)
		}
		for _, p := range []struct {
			d   time.Duration
			dst *[]time.Duration
		}{{r.DNS, &dns}, {r.Connect, &connect}, {r.TLS, &tlsd}} {
			if p.d > 0 {
				*p.dst = append(*p.dst, p.d)
			}
		}
		switch r.Conn {
		case record.ConnNew:
			st.NewConns++
		case record.ConnReused:
			st.ReusedConns++
		}
		// A failed request has no status class (see reqAcc.add).
		if r.Err != record.ErrNone {
			st.Errors = count(st.Errors, r.Err)
		} else if r.Code > 0 {
			if st.Status == nil {
				st.Status = map[string]int{}
			}
			st.Status[fmt.Sprintf("%dxx", r.Code/100)]++
		}
		st.BytesIn += r.BytesIn
		st.BytesOut += r.BytesOut
	}
	st.Latency = newLatencyOwned(lat)
	st.TTFB = newLatencyOwned(ttfb)
	st.Corrected = newLatencyOwned(corrected)
	st.DNS, st.Connect, st.TLS = newLatencyOwned(dns), newLatencyOwned(connect), newLatencyOwned(tlsd)
	return st
}

// count adds one to the tally of k. The map is created on first use,
// so a stats value with no errors keeps a nil map (and is left out of JSON).
func count(m map[record.ErrKind]int, k record.ErrKind) map[record.ErrKind]int {
	if m == nil {
		m = map[record.ErrKind]int{}
	}
	m[k]++
	return m
}

// observedSpan estimates the run time from the records.
func observedSpan(reqs []record.Record, iters []record.IterationRecord) time.Duration {
	var first, last time.Time
	extend := func(start time.Time, d time.Duration) {
		if first.IsZero() || start.Before(first) {
			first = start
		}
		if end := start.Add(d); end.After(last) {
			last = end
		}
	}
	for _, r := range reqs {
		extend(r.Start, r.Latency)
	}
	for _, it := range iters {
		extend(it.Start, it.Duration)
	}
	if first.IsZero() {
		return 0
	}
	return last.Sub(first)
}

// observedStart returns the earliest start time among the records, or zero if there are none.
// It keeps the monotonic clock reading of that record; use wallUTC for a value to report.
func observedStart(reqs []record.Record, steps []record.StepRecord, iters []record.IterationRecord) time.Time {
	var first time.Time
	extend := func(t time.Time) {
		if !t.IsZero() && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	for _, r := range reqs {
		extend(r.Start)
	}
	for _, st := range steps {
		extend(st.Start)
	}
	for _, it := range iters {
		extend(it.Start)
	}
	return first
}

// wallUTC drops the monotonic clock and the time zone, so the value is the same after a JSON round trip.
func wallUTC(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Round(0).UTC()
}
