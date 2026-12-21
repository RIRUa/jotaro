package report

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/record"
)

// TestWriteJSONPointPerLine checks that each point of series and health takes one line, that the rest stays
// indented, and that a name that looks like the empty array does not confuse the writer.
func TestWriteJSONPointPerLine(t *testing.T) {
	rep := &Report{
		Scenarios: []ScenarioReport{{Name: "\n  \"series\": []"}, {Name: `"health": []`}},
		Series:    []SeriesPoint{{Second: 0, Latency: newLatency([]time.Duration{time.Millisecond})}, {Second: 1}},
		Health:    []record.HealthPoint{{Second: 0, Goroutines: 3, CPU: -1}, {Second: 1, Goroutines: 4, CPU: 0.5}},
	}
	var buf bytes.Buffer
	if err := rep.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		"\n  \"series\": [\n    {\"second\":0,",
		"},\n    {\"second\":1,",
		"}\n  ],\n  \"health\": [\n    {\"second\":0,\"goroutines\":3,\"cpu\":-1},\n    {\"second\":1,\"goroutines\":4,\"cpu\":0.5}\n  ]\n}\n",
		"\n    \"count\": 0,\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if !json.Valid(buf.Bytes()) {
		t.Fatalf("invalid JSON:\n%s", out)
	}

	got, err := ReadJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, rep) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, rep)
	}
}

// TestWriteJSONNoPoints checks that a report without series and health writes them as empty arrays.
func TestWriteJSONNoPoints(t *testing.T) {
	var buf bytes.Buffer
	if err := (&Report{}).WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if want := "\n  \"series\": [],\n  \"health\": []\n}\n"; !strings.HasSuffix(buf.String(), want) {
		t.Errorf("output does not end with %q:\n%s", want, buf.String())
	}
}
