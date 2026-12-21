package jotaro

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Arrival is how scenarios arrive in the open model.
// Arrival times are decided independently of how long a scenario takes.
type Arrival interface {
	// at is the time since the start of the i-th arrival (0-based).
	// It is false when there is no arrival from the i-th on (the rate has dropped to 0).
	at(i int) (time.Duration, bool)
	// validate reports a misconfigured Arrival (non-positive counts or periods, and so on).
	// Run calls it before starting, so at never sees an invalid value.
	validate() error
}

// Rate starts scenarios at a rate of n per per.
// For example, Rate(10, time.Second) is 10 per second.
func Rate(n int, per time.Duration) Arrival {
	return rate{n: n, per: per}
}

// rate is the Arrival behind Rate: n arrivals evenly spaced across every per.
type rate struct {
	n   int
	per time.Duration
}

// String describes the arrival as the call that makes it, such as "Rate(10, 1s)".
func (r rate) String() string { return fmt.Sprintf("Rate(%d, %s)", r.n, r.per) }

// validate rejects counts below 1, non-positive periods, and rates so high
// that the spacing between arrivals would round down to 0ns.
func (r rate) validate() error {
	switch {
	case r.n <= 0:
		return errors.New("jotaro: Rate count must be at least 1")
	case r.per <= 0:
		return errors.New("jotaro: Rate period must be positive")
	case r.per/time.Duration(r.n) <= 0:
		return errors.New("jotaro: Rate is so high that the interval is under 1ns")
	}
	return nil
}

// at places the i-th arrival at i times the fixed interval per/n. A constant rate never ends.
func (r rate) at(i int) (time.Duration, bool) {
	return time.Duration(i) * (r.per / time.Duration(r.n)), true
}

// Ramp changes the arrival rate linearly from from to to over over.
// The rate is a count per per; after over has passed it stays at to (if to is 0, arrivals stop there).
// For example, Ramp(0, 50, time.Second, 30*time.Second) raises the rate from 0 to 50 per second over 30 seconds.
//
// The length of the whole run is set by Plan.Duration. If over is longer than Duration, to is never reached.
func Ramp(from, to int, per, over time.Duration) Arrival {
	return ramp{from: from, to: to, per: per, over: over}
}

// ramp is the Arrival behind Ramp: the rate moves linearly from from to to
// (both counts per per) over the duration over, then stays at to.
type ramp struct {
	from, to  int
	per, over time.Duration
}

// String describes the arrival as the call that makes it, such as "Ramp(1, 10, 1s, 30s)".
func (r ramp) String() string {
	return fmt.Sprintf("Ramp(%d, %d, %s, %s)", r.from, r.to, r.per, r.over)
}

// validate rejects negative counts, a ramp that is 0 at both ends (it would never arrive),
// non-positive durations, and rates so high that the interval would round down to 0ns.
func (r ramp) validate() error {
	switch {
	case r.from < 0 || r.to < 0:
		return errors.New("jotaro: Ramp counts must be at least 0")
	case r.from == 0 && r.to == 0:
		return errors.New("jotaro: Ramp with both counts 0 never arrives")
	case r.per <= 0:
		return errors.New("jotaro: Ramp period must be positive")
	case r.over <= 0:
		return errors.New("jotaro: Ramp slope duration must be positive")
	case r.per/time.Duration(max(r.from, r.to)) <= 0:
		return errors.New("jotaro: Ramp is so high that the interval is under 1ns")
	}
	return nil
}

// at finds the time t at which the cumulative number of arrivals N(t) since the start reaches i.
//
//	rate r(t) = from + (to-from)·t/over   (0 ≤ t ≤ over, in 1/second)
//	N(t) = from·t + (to-from)·t²/(2·over)
//
// After over has passed, the rate stays constant at to.
//
// Inside the ramp this solves a·t² + from·t = i for t with the quadratic formula
// (a straight division when the slope is flat, where a is about 0). The discriminant is clamped at 0
// so that rounding at the end of a descending ramp cannot turn the root into NaN.
// After the ramp it continues at the constant rate to; if to is 0 there are no more arrivals.
func (r ramp) at(i int) (time.Duration, bool) {
	per, over := r.per.Seconds(), r.over.Seconds()
	from, to := float64(r.from)/per, float64(r.to)/per
	n := float64(i)

	a := (to - from) / (2 * over)     // N(t) = a·t² + from·t
	inRamp := a*over*over + from*over // N(over)
	var t float64
	switch {
	case n <= inRamp:
		if math.Abs(a) < 1e-12 {
			t = n / from
		} else {
			// On a descending ramp the discriminant reaches 0 exactly at the end of the ramp,
			// and rounding can push it slightly below 0, which would make the root NaN.
			disc := math.Max(from*from+4*a*n, 0)
			t = (-from + math.Sqrt(disc)) / (2 * a)
		}
	case to == 0:
		return 0, false
	default:
		t = over + (n-inRamp)/to
	}
	return time.Duration(t * float64(time.Second)), true
}

// Stage is one stage of Stages. It keeps Arrival going for For.
type Stage struct {
	// Arrival decides when scenarios start within this stage, counted from the stage's own start.
	Arrival Arrival
	// For is how long the stage lasts. Arrivals that would fall at or after For are dropped.
	For time.Duration
}

// Stages runs several stages in order.
// The Arrival of each stage runs with the start of that stage as 0 (a Ramp's slope also starts there).
// For example, ramp up to 50/s over 30 seconds, hold for 60 seconds, then ramp down to 0 over 10 seconds:
//
//	Stages(
//		Stage{Ramp(0, 50, time.Second, 30*time.Second), 30 * time.Second},
//		Stage{Rate(50, time.Second), 60 * time.Second},
//		Stage{Ramp(50, 0, time.Second, 10*time.Second), 10 * time.Second},
//	)
//
// Arrivals stop when all stages are over. The length of the whole run is set by Plan.Duration,
// so make it match the sum of the For of every stage.
func Stages(stages ...Stage) Arrival {
	s := stagedArrival{stages: stages}
	var start time.Duration
	for _, st := range stages {
		s.starts = append(s.starts, start)
		s.counts = append(s.counts, st.count())
		start += st.For
	}
	return s
}

// stagedArrival is the Arrival behind Stages. starts and counts are precomputed
// in Stages so that at can find the right stage without searching each time.
type stagedArrival struct {
	stages []Stage
	starts []time.Duration // start time of each stage
	counts []int           // number of arrivals in each stage
}

// maxStageArrivals is the most arrivals count looks for in one stage. A stage with more is cut here, which
// is about a trillion arrivals and not a realistic run.
const maxStageArrivals = 1 << 40

// count is the number of arrivals in the stage (those whose arrival time is before For).
func (st Stage) count() int {
	if st.Arrival == nil || st.For <= 0 || st.Arrival.validate() != nil {
		return 0
	}
	in := func(i int) bool {
		off, ok := st.Arrival.at(i)
		return ok && off < st.For
	}
	// at is monotonically increasing, so binary-search for the first i where in is false.
	hi := 1
	for in(hi) && hi < maxStageArrivals {
		hi *= 2
	}
	lo := 0
	if !in(0) {
		return 0
	}
	for lo+1 < hi { // in(lo) is true, in(hi) is false
		mid := lo + (hi-lo)/2
		if in(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo + 1
}

// String describes the stages, such as "Stages({Rate(10, 1s), 30s}, {Rate(20, 1s), 1m0s})".
func (s stagedArrival) String() string {
	parts := make([]string, len(s.stages))
	for i, st := range s.stages {
		parts[i] = fmt.Sprintf("{%v, %s}", st.Arrival, st.For)
	}
	return "Stages(" + strings.Join(parts, ", ") + ")"
}

// validate requires at least one stage, and a non-nil Arrival and a positive For on every stage.
// An error from a stage's own Arrival is wrapped with the stage number (1-based).
func (s stagedArrival) validate() error {
	if len(s.stages) == 0 {
		return errors.New("jotaro: Stages needs at least one stage")
	}
	for i, st := range s.stages {
		switch {
		case st.Arrival == nil:
			return fmt.Errorf("jotaro: Arrival of stage %d of Stages is not set", i+1)
		case st.For <= 0:
			return fmt.Errorf("jotaro: For of stage %d of Stages must be positive", i+1)
		}
		if err := st.Arrival.validate(); err != nil {
			return fmt.Errorf("stages[%d]: %w", i+1, err)
		}
	}
	return nil
}

// at walks the stages, subtracting each stage's arrival count from i until i falls inside one,
// and then shifts that stage's local time by its start offset.
func (s stagedArrival) at(i int) (time.Duration, bool) {
	for k, st := range s.stages {
		if i < s.counts[k] {
			off, ok := st.Arrival.at(i)
			return s.starts[k] + off, ok
		}
		i -= s.counts[k]
	}
	return 0, false
}
