package report

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/RIRUa/jotaro/record"
)

// Print writes the report to w in a human-readable form.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintln(w, "=== Summary ===")
	for _, row := range metaRows(r.Meta) {
		fmt.Fprintf(w, "%-11s %s\n", row.Name+":", row.Value)
	}
	fmt.Fprintf(w, "elapsed:    %s\n", fmtDur(r.Elapsed))
	fmt.Fprintf(w, "requests:   %d (%.2f/s)\n", r.Requests.Count, r.RPS())
	fmt.Fprintf(w, "status:     %s\n", fmtStatus(r.Requests.Status))
	fmt.Fprintf(w, "errors:     %s\n", fmtErrors(r.Requests.Errors))
	fmt.Fprintf(w, "latency:    %s\n", fmtPercentiles(r.Requests.Latency))
	if r.Open {
		fmt.Fprintf(w, "corrected:  %s (from scheduled start)\n", fmtPercentiles(r.Requests.Corrected))
		fmt.Fprintf(w, "dropped:    %d\n", r.Dropped)
		if r.Dropped > 0 {
			// Make drops hard to miss: the concurrency cap (Plan.MaxUsers) was reached.
			fmt.Fprintf(w, "warning:    I'll tell you exactly what just happened: %d arrivals were dropped because the concurrency cap (Plan.MaxUsers) was reached\n", r.Dropped)
		}
	}
	fmt.Fprintf(w, "ttfb:       %s\n", fmtPercentiles(r.Requests.TTFB))
	if q := r.Requests; q.NewConns+q.ReusedConns > 0 {
		fmt.Fprintf(w, "conns:      new=%d reused=%d (%.1f%% reused)\n", q.NewConns, q.ReusedConns, q.ReuseRate()*100)
		fmt.Fprintf(w, "dns:        %s\n", fmtPercentiles(q.DNS))
		fmt.Fprintf(w, "connect:    %s\n", fmtPercentiles(q.Connect))
		fmt.Fprintf(w, "tls:        %s\n", fmtPercentiles(q.TLS))
	}
	fmt.Fprintf(w, "bytes:      in %s, out %s\n", fmtBytes(r.Requests.BytesIn), fmtBytes(r.Requests.BytesOut))
	if h, ok := summarizeHealth(r.Health); ok {
		fmt.Fprintf(w, "loadgen:    %s\n", h)
		if h.Hot() {
			fmt.Fprintf(w, "warning:    %s\n", h.warning())
		}
	}

	for _, sc := range r.Scenarios {
		fmt.Fprintf(w, "\n=== Scenario: %s ===\n", sc.Name)
		it := sc.Iterations
		fmt.Fprintf(w, "iterations: %d (%.2f/s), failed %d\n",
			it.Count, perSecond(it.Count, r.Elapsed), it.Failed)
		fmt.Fprintf(w, "errors:     %s\n\n", fmtErrors(it.Errors))

		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "\tmin\tmean\tp50\tp90\tp95\tp99\tmax")
		writeLatencyRow(tw, "active (excl. think)", it.Active)
		writeLatencyRow(tw, "total", it.Total)
		tw.Flush()

		if len(sc.Steps) == 0 {
			continue
		}

		fmt.Fprintln(w, "\nsteps (duration):")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "step\tcount\tfail\tfailures\tmin\tmean\tp50\tp90\tp95\tp99\tmax")
		for _, s := range sc.Steps {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\n", s.Name, s.Count, s.Failed, fmtErrors(s.Errors), latencyCells(s.Duration))
		}
		tw.Flush()

		fmt.Fprintln(w, "\nsteps (requests):")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "step\treqs\tstatus\tnet errors\tp50\tp95\tp99\tttfb p50\tttfb p95")
		for _, s := range sc.Steps {
			q := s.Requests
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				s.Name, q.Count, fmtStatus(q.Status), fmtErrors(q.Errors),
				fmtDur(q.Latency.P50), fmtDur(q.Latency.P95), fmtDur(q.Latency.P99),
				fmtDur(q.TTFB.P50), fmtDur(q.TTFB.P95))
		}
		tw.Flush()
	}
}

// writeLatencyRow writes one tab-separated row (label, then the seven latency cells)
// for a tabwriter owned by the caller.
func writeLatencyRow(w io.Writer, label string, l Latency) {
	fmt.Fprintf(w, "%s\t%s\n", label, latencyCells(l))
}

// latencyCells joins min, mean, p50, p90, p95, p99 and max with tabs.
func latencyCells(l Latency) string {
	return strings.Join([]string{
		fmtDur(l.Min), fmtDur(l.Mean), fmtDur(l.P50), fmtDur(l.P90),
		fmtDur(l.P95), fmtDur(l.P99), fmtDur(l.Max),
	}, "\t")
}

// fmtPercentiles is a one-line summary such as "p50=12ms p90=... max=...", or "-" with no observations.
// It includes p99.9 when there are enough observations for it (see Latency.tail).
func fmtPercentiles(l Latency) string {
	if l.Count == 0 {
		return "-"
	}
	tail := ""
	if d, ok := l.tail(); ok {
		tail = " p99.9=" + fmtDur(d)
	}
	return fmt.Sprintf("p50=%s p90=%s p95=%s p99=%s%s max=%s",
		fmtDur(l.P50), fmtDur(l.P90), fmtDur(l.P95), fmtDur(l.P99), tail, fmtDur(l.Max))
}

// fmtStatus lists status classes as "2xx=10 5xx=1", sorted by name, or "-" when empty.
func fmtStatus(m map[string]int) string {
	if len(m) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

// fmtErrors lists error kinds as "timeout=3 dns=1", sorted by name, or "-" when empty.
func fmtErrors(m map[record.ErrKind]int) string {
	if len(m) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, string(k))
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[record.ErrKind(k)])
	}
	return strings.Join(parts, " ")
}

// fmtDur formats a duration for display, rounding to keep about three significant digits:
// microseconds below 1ms, 10µs below 1s, otherwise milliseconds. Zero means "no data" and shows as "-".
func fmtDur(d time.Duration) string {
	switch {
	case d == 0:
		return "-"
	case d < time.Millisecond:
		return d.Round(time.Microsecond).String()
	case d < time.Second:
		return d.Round(10 * time.Microsecond).String()
	default:
		return d.Round(time.Millisecond).String()
	}
}

// fmtBytes formats a byte count with binary units (1KB = 1024B), such as "1.5MB".
func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	f, suffix := float64(n), ""
	for _, s := range []string{"KB", "MB", "GB", "TB"} {
		f /= unit
		suffix = s
		if f < unit {
			break
		}
	}
	return fmt.Sprintf("%.1f%s", f, suffix)
}
