package record

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// RawVersion is the version of the raw data format that WriteRaw emits. It is raised on every change that breaks compatibility.
// ReadRaw can read every version from 1 on.
const RawVersion = 1

// Raw is the raw data of a run. It holds the records of requests, steps and iterations before aggregation.
//
// An aggregated Report keeps its size however many requests there are, while raw data grows in proportion to the count.
// Use it to re-aggregate from another angle later, or to visualize with other tools.
type Raw struct {
	// Open reports whether the run used Arrival (the open model).
	Open bool
	// Dropped is the number of arrivals that were not run because of the concurrency cap.
	Dropped int
	// StartedAt is when the run started. Zero if unknown.
	StartedAt time.Time
	// Elapsed is the run time. If 0, it is derived from the records (same as BuildReport).
	Elapsed time.Duration

	// Truncated reports whether the stream ended in the middle of its last line (ReadRaw only; WriteRaw ignores it).
	// A run that was killed before it could finish leaves such a file. The records before the cut line are all
	// in Requests, Steps and Iterations, but the final meta and health lines are missing and anything that
	// was in the cut line is lost, so the data may be slightly incomplete at the end.
	Truncated bool

	Requests   []Record
	Steps      []StepRecord
	Iterations []IterationRecord
	// Health is the health of the load generator. nil if there are no records.
	Health []HealthPoint
	// Meta describes what was run. nil if unknown, such as in data written by an older version.
	Meta *Meta
}

// Types for output. One per line, told apart by type.
// As in the aggregated JSON, durations are integer nanoseconds (field names end in _ns).
// Zero and empty values are omitted (they read back as zero and empty).

// rawMeta is the first line of the stream. It carries the run-wide fields of Raw
// and the format version, which ReadRaw checks before trusting the rest.
type rawMeta struct {
	Type      string     `json:"type"` // "meta"
	Version   int        `json:"version"`
	Open      bool       `json:"open"`
	Dropped   int        `json:"dropped"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	ElapsedNS int64      `json:"elapsed_ns"`
	Meta      *Meta      `json:"meta,omitempty"`
}

// rawRequest is the line form of Record. Durations are nanoseconds (the _ns fields),
// and optional fields are left out when zero to keep large files small.
type rawRequest struct {
	Type      string     `json:"type"` // "request"
	Scenario  string     `json:"scenario"`
	Step      string     `json:"step"`
	UserID    int        `json:"user_id"`
	Iteration int        `json:"iteration"`
	Method    string     `json:"method"`
	URL       string     `json:"url"`
	Code      int        `json:"code,omitempty"`
	Err       string     `json:"err,omitempty"`
	Scheduled *time.Time `json:"scheduled,omitempty"`
	Start     time.Time  `json:"start"`
	LatencyNS int64      `json:"latency_ns"`
	Conn      string     `json:"conn,omitempty"`
	DNSNS     int64      `json:"dns_ns,omitempty"`
	ConnectNS int64      `json:"connect_ns,omitempty"`
	TLSNS     int64      `json:"tls_ns,omitempty"`
	TTFBNS    int64      `json:"ttfb_ns,omitempty"`
	BytesOut  int64      `json:"bytes_out,omitempty"`
	BytesIn   int64      `json:"bytes_in,omitempty"`
}

// rawStep is the line form of StepRecord.
type rawStep struct {
	Type       string    `json:"type"` // "step"
	Scenario   string    `json:"scenario"`
	Step       string    `json:"step"`
	UserID     int       `json:"user_id"`
	Iteration  int       `json:"iteration"`
	Start      time.Time `json:"start"`
	DurationNS int64     `json:"duration_ns"`
	Err        string    `json:"err,omitempty"`
}

// rawIteration is the line form of IterationRecord.
type rawIteration struct {
	Type       string    `json:"type"` // "iteration"
	Scenario   string    `json:"scenario"`
	UserID     int       `json:"user_id"`
	Iteration  int       `json:"iteration"`
	Start      time.Time `json:"start"`
	DurationNS int64     `json:"duration_ns"`
	ThinkNS    int64     `json:"think_ns,omitempty"`
	Err        string    `json:"err,omitempty"`
}

// rawHealth is the line form of HealthPoint. CPU is always written because -1 (unavailable) is meaningful.
type rawHealth struct {
	Type       string  `json:"type"` // "health"
	Second     int     `json:"second"`
	Goroutines int     `json:"goroutines"`
	CPU        float64 `json:"cpu"`
}

// Timestamps are written as UTC RFC 3339. A zero time is omitted (hence the pointer).
//
// utcPtr is for optional timestamps: nil makes omitempty drop the field.
func utcPtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// utc converts a required timestamp to UTC. The zero time is kept as is so it round-trips unchanged.
func utc(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}

// derefTime is the reading counterpart of utcPtr: a missing field becomes the zero time.
func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// ns converts d to integer nanoseconds.
func ns(d time.Duration) int64 { return d.Nanoseconds() }

// rawEncoder writes the lines of a raw data stream. It is shared by WriteRaw and RawWriter,
// so both produce the same bytes for the same record.
type rawEncoder struct {
	bw  *bufio.Writer
	enc *json.Encoder
}

func newRawEncoder(w io.Writer) *rawEncoder {
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	return &rawEncoder{bw: bw, enc: enc}
}

func (e *rawEncoder) meta(open bool, dropped int, startedAt time.Time, elapsed time.Duration, m *Meta) error {
	return e.enc.Encode(rawMeta{
		Type: "meta", Version: RawVersion, Open: open, Dropped: dropped,
		StartedAt: utcPtr(startedAt), ElapsedNS: ns(elapsed), Meta: m,
	})
}

func (e *rawEncoder) request(r Record) error {
	return e.enc.Encode(rawRequest{
		Type: "request", Scenario: r.Scenario, Step: r.Step, UserID: r.UserID, Iteration: r.Iteration,
		Method: r.Method, URL: r.URL, Code: r.Code, Err: string(r.Err),
		Scheduled: utcPtr(r.Scheduled), Start: utc(r.Start), LatencyNS: ns(r.Latency), Conn: string(r.Conn),
		DNSNS: ns(r.DNS), ConnectNS: ns(r.Connect), TLSNS: ns(r.TLS), TTFBNS: ns(r.TTFB),
		BytesOut: r.BytesOut, BytesIn: r.BytesIn,
	})
}

func (e *rawEncoder) step(s StepRecord) error {
	return e.enc.Encode(rawStep{
		Type: "step", Scenario: s.Scenario, Step: s.Step, UserID: s.UserID, Iteration: s.Iteration,
		Start: utc(s.Start), DurationNS: ns(s.Duration), Err: string(s.Err),
	})
}

func (e *rawEncoder) iteration(it IterationRecord) error {
	return e.enc.Encode(rawIteration{
		Type: "iteration", Scenario: it.Scenario, UserID: it.UserID, Iteration: it.Iteration,
		Start: utc(it.Start), DurationNS: ns(it.Duration), ThinkNS: ns(it.Think), Err: string(it.Err),
	})
}

func (e *rawEncoder) health(h HealthPoint) error {
	return e.enc.Encode(rawHealth{Type: "health", Second: h.Second, Goroutines: h.Goroutines, CPU: h.CPU})
}

// WriteRaw writes the raw data to w as JSON Lines (one record per line).
//
// The first line holds information about the whole run (type "meta"), followed by request / step / iteration / health lines.
// It returns an error if writing fails; what was written until then stays in w.
func WriteRaw(w io.Writer, raw *Raw) error {
	e := newRawEncoder(w)
	if err := e.meta(raw.Open, raw.Dropped, raw.StartedAt, raw.Elapsed, raw.Meta); err != nil {
		return err
	}
	for _, r := range raw.Requests {
		if err := e.request(r); err != nil {
			return err
		}
	}
	for _, s := range raw.Steps {
		if err := e.step(s); err != nil {
			return err
		}
	}
	for _, it := range raw.Iterations {
		if err := e.iteration(it); err != nil {
			return err
		}
	}
	for _, h := range raw.Health {
		if err := e.health(h); err != nil {
			return err
		}
	}
	return e.bw.Flush()
}

// ErrNotRaw is wrapped by the error ReadRaw returns when its input is not raw data at all:
// the input is empty, or a line has no "type" field (an aggregated JSON result, for example).
// Test for it with errors.Is.
var ErrNotRaw = errors.New("not raw data")

// ReadRaw reads JSON Lines written by WriteRaw.
//
// Lines of an unknown type are skipped (they are added by a newer version, and older readers must not break).
// It can read data without a meta line (the run time is then derived from the records).
//
// Every line must carry a "type" field, so an input of another shape, such as an aggregated JSON result,
// is an error that wraps ErrNotRaw instead of reading as an empty run. An empty input is an error too:
// WriteRaw and RawWriter always write a meta line first, so a valid stream is never empty.
// A run that made no requests is still valid, because its stream holds the meta line.
//
// A stream whose last line is cut off (the process that wrote it was killed, see RawWriter) is not an error:
// ReadRaw returns the records before the cut line and sets Raw.Truncated. A broken line anywhere else is an error,
// and so is a cut in the first line, because nothing can be read from it.
func ReadRaw(r io.Reader) (*Raw, error) {
	dec := json.NewDecoder(bufio.NewReader(r))
	raw := &Raw{}
	for n := 1; ; n++ {
		var line json.RawMessage
		if err := dec.Decode(&line); err == io.EOF {
			if n == 1 {
				return nil, fmt.Errorf("jotaro: read raw: input is empty: %w", ErrNotRaw)
			}
			return raw, nil
		} else if errors.Is(err, io.ErrUnexpectedEOF) && n > 1 && !hasNewline(dec) {
			// The input ended inside a value that has no newline: the last line was cut. Every line is one
			// JSON object, so this cannot be a complete line that merely lacks its newline. With a newline
			// inside, a broken line in the middle swallowed the lines after it (the decoder treats newlines
			// as whitespace), and that stays an error.
			raw.Truncated = true
			return raw, nil
		} else if err != nil {
			return nil, fmt.Errorf("jotaro: read raw: record %d: %w", n, err)
		}
		if err := raw.addLine(line); err != nil {
			return nil, fmt.Errorf("jotaro: read raw: record %d: %w", n, err)
		}
	}
}

// hasNewline reports whether the value the decoder failed on contains a newline.
// After an error, the decoder's buffer starts at that value, so what is left of the input is checked.
func hasNewline(dec *json.Decoder) bool {
	rest, _ := io.ReadAll(dec.Buffered())
	return bytes.IndexByte(bytes.TrimLeft(rest, " \t\r\n"), '\n') >= 0
}

// addLine decodes one line and appends it to the matching slice of raw.
// It peeks at "type" first, and a meta line with an unsupported version is an error.
// An unknown type is ignored on purpose (see ReadRaw).
func (raw *Raw) addLine(line json.RawMessage) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return err
	}
	if head.Type == "" {
		return fmt.Errorf(`no "type" field: %w`, ErrNotRaw)
	}
	switch head.Type {
	case "meta":
		var m rawMeta
		if err := json.Unmarshal(line, &m); err != nil {
			return err
		}
		if m.Version < 1 || m.Version > RawVersion {
			return fmt.Errorf("unsupported raw version %d (want 1..%d)", m.Version, RawVersion)
		}
		// A stream written by RawWriter has several meta lines (see RawWriter); the last one wins.
		raw.Open, raw.Dropped = m.Open, m.Dropped
		raw.StartedAt, raw.Elapsed = derefTime(m.StartedAt), time.Duration(m.ElapsedNS)
		if m.Meta != nil {
			raw.Meta = m.Meta.Clone()
		}
	case "request":
		var q rawRequest
		if err := json.Unmarshal(line, &q); err != nil {
			return err
		}
		raw.Requests = append(raw.Requests, Record{
			Scenario: q.Scenario, Step: q.Step, UserID: q.UserID, Iteration: q.Iteration,
			Method: q.Method, URL: q.URL, Code: q.Code, Err: ErrKind(q.Err),
			Scheduled: derefTime(q.Scheduled), Start: q.Start, Latency: time.Duration(q.LatencyNS), Conn: ConnKind(q.Conn),
			DNS: time.Duration(q.DNSNS), Connect: time.Duration(q.ConnectNS), TLS: time.Duration(q.TLSNS), TTFB: time.Duration(q.TTFBNS),
			BytesOut: q.BytesOut, BytesIn: q.BytesIn,
		})
	case "step":
		var s rawStep
		if err := json.Unmarshal(line, &s); err != nil {
			return err
		}
		raw.Steps = append(raw.Steps, StepRecord{
			Scenario: s.Scenario, Step: s.Step, UserID: s.UserID, Iteration: s.Iteration,
			Start: s.Start, Duration: time.Duration(s.DurationNS), Err: ErrKind(s.Err),
		})
	case "iteration":
		var it rawIteration
		if err := json.Unmarshal(line, &it); err != nil {
			return err
		}
		raw.Iterations = append(raw.Iterations, IterationRecord{
			Scenario: it.Scenario, UserID: it.UserID, Iteration: it.Iteration,
			Start: it.Start, Duration: time.Duration(it.DurationNS), Think: time.Duration(it.ThinkNS), Err: ErrKind(it.Err),
		})
	case "health":
		var h rawHealth
		if err := json.Unmarshal(line, &h); err != nil {
			return err
		}
		raw.Health = append(raw.Health, HealthPoint{Second: h.Second, Goroutines: h.Goroutines, CPU: h.CPU})
	}
	return nil
}
