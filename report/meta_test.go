package report

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/record"
)

func metaReport(users int, outcome record.Outcome, labels map[string]string) *Report {
	return &Report{Meta: &record.Meta{
		GoVersion: "go1.25", BaseURL: "http://example.test", Model: record.ModelUsers,
		Plan:      &record.PlanInfo{DurationNS: int64(time.Minute), Users: users},
		Scenarios: []record.ScenarioInfo{{Name: "s", Weight: 1}},
		Outcome:   outcome, Labels: labels,
	}}
}

func TestMetaRoundTrip(t *testing.T) {
	rep := metaReport(3, record.OutcomeCompleted, map[string]string{"env": "a"})
	var buf bytes.Buffer
	if err := rep.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Meta, rep.Meta) {
		t.Errorf("Meta = %+v, want %+v", got.Meta, rep.Meta)
	}

	buf.Reset()
	if err := record.WriteRaw(&buf, &record.Raw{Meta: rep.Meta}); err != nil {
		t.Fatal(err)
	}
	raw, err := record.ReadRaw(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if m := FromRaw(raw).Meta; !reflect.DeepEqual(m, rep.Meta) {
		t.Errorf("FromRaw Meta = %+v, want %+v", m, rep.Meta)
	}
}

func TestMergeMeta(t *testing.T) {
	a := metaReport(3, record.OutcomeCompleted, map[string]string{"env": "x", "host": "a"})
	b := metaReport(5, record.OutcomeAborted, map[string]string{"env": "x", "host": "b"})
	b.Meta.AbortReason = "error_rate>50%"
	got, err := MergeReports(a, b)
	if err != nil {
		t.Fatal(err)
	}
	m := got.Meta
	if m.Plan != nil || m.BaseURL != "http://example.test" || m.Outcome != record.OutcomeAborted || m.AbortReason != "error_rate>50%" {
		t.Errorf("Meta = %+v", m)
	}
	if !reflect.DeepEqual(m.Labels, map[string]string{"env": "x"}) || len(m.InputLabels) != 2 || m.InputLabels[1]["host"] != "b" {
		t.Errorf("labels = %v, inputs = %v", m.Labels, m.InputLabels)
	}
	if len(a.Meta.Labels) != 2 {
		t.Errorf("the input was modified: %v", a.Meta.Labels)
	}

	again, err := MergeReports(got, a)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(again.Meta.InputLabels); n != 3 {
		t.Errorf("merging a merged report: %d inputs, want 3", n)
	}

	unknown, err := MergeReports(a, &Report{})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Meta.Outcome != "" || unknown.Meta.Plan != nil {
		t.Errorf("with a report without Meta: %+v", unknown.Meta)
	}
	none, err := MergeReports(&Report{}, &Report{})
	if err != nil {
		t.Fatal(err)
	}
	if none.Meta != nil {
		t.Errorf("Meta = %+v, want nil", none.Meta)
	}
}

func TestCompareWarnsAboutPlans(t *testing.T) {
	base := metaReport(10, record.OutcomeCompleted, nil)
	if w := Compare(base, metaReport(10, record.OutcomeCompleted, nil)).Warnings; w != nil {
		t.Errorf("same plan: %v", w)
	}
	if w := Compare(base, &Report{}).Warnings; w != nil {
		t.Errorf("unknown plan: %v", w)
	}
	var out bytes.Buffer
	Compare(base, metaReport(500, record.OutcomeAborted, nil)).Print(&out)
	for _, want := range []string{"different plans (users)", "the new run was aborted"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestMetaInTextAndHTML(t *testing.T) {
	rep := metaReport(3, record.OutcomeAborted, map[string]string{"commit": "<abc>"})
	var text, html bytes.Buffer
	rep.Print(&text)
	if err := rep.WriteHTML(&html); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"users 3; duration 1m0s", "http://example.test", "aborted"} {
		if !strings.Contains(text.String(), want) || !strings.Contains(html.String(), want) {
			t.Errorf("text or HTML lacks %q", want)
		}
	}
	if strings.Contains(html.String(), "<abc>") {
		t.Error("label is not escaped in HTML")
	}
}

func TestMergeMetaInputs(t *testing.T) {
	a, b := metaReport(10, record.OutcomeCompleted, nil), metaReport(10, record.OutcomeCompleted, nil)
	merged, err := MergeReports(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Meta.Inputs != 2 || merged.Meta.Plan.Users != 10 {
		t.Errorf("Meta = %+v", merged.Meta)
	}
	if again, _ := MergeReports(merged, a); again.Meta.Inputs != 3 {
		t.Errorf("inputs of a merge of a merge = %d, want 3", again.Meta.Inputs)
	}
	var out bytes.Buffer
	merged.Print(&out)
	if !strings.Contains(out.String(), "2 results") {
		t.Errorf("text report does not say the result is merged:\n%s", out.String())
	}
	w := Compare(a, merged).Warnings
	if len(w) != 1 || !strings.Contains(w[0], "number of merged inputs") {
		t.Errorf("warnings = %v", w)
	}
	if w := Compare(merged, merged).Warnings; w != nil {
		t.Errorf("two merges of the same size: %v", w)
	}
}

func TestScenarioOrderDoesNotMatter(t *testing.T) {
	a, b := metaReport(1, "", nil), metaReport(1, "", nil)
	a.Meta.Scenarios = []record.ScenarioInfo{{Name: "a", Weight: 7}, {Name: "b", Weight: 3}}
	b.Meta.Scenarios = []record.ScenarioInfo{{Name: "b", Weight: 3}, {Name: "a", Weight: 7}}
	if w := Compare(a, b).Warnings; w != nil {
		t.Errorf("warnings = %v", w)
	}
	if m, _ := MergeReports(a, b); len(m.Meta.Scenarios) != 2 {
		t.Errorf("merged scenarios = %v", m.Meta.Scenarios)
	}
	b.Meta.Scenarios[0].Weight = 4
	if w := Compare(a, b).Warnings; len(w) != 1 {
		t.Errorf("a different weight: %v", w)
	}
}

func TestLabelWithNewlineStaysOnOneLine(t *testing.T) {
	rep := metaReport(1, record.OutcomeCompleted, map[string]string{"note": "x\nerrors:     none"})
	var out bytes.Buffer
	rep.Print(&out)
	if strings.Contains(out.String(), "\nerrors:     none") || !strings.Contains(out.String(), `note="x\nerrors:     none"`) {
		t.Errorf("label not quoted:\n%s", out.String())
	}
}

func TestInputLabelsKeepPositions(t *testing.T) {
	a, b := metaReport(10, "", nil), metaReport(10, "", nil)
	ab, _ := MergeReports(a, b) // two inputs, no labels
	c := metaReport(10, "", map[string]string{"host": "c"})
	got, _ := MergeReports(ab, c)
	in := got.Meta.InputLabels
	if got.Meta.Inputs != 3 || len(in) != 3 || in[2]["host"] != "c" {
		t.Errorf("inputs = %d, input labels = %v", got.Meta.Inputs, in)
	}
	d := metaReport(20, "", nil)
	mixed, _ := MergeReports(a, d)
	var out bytes.Buffer
	mixed.Print(&out)
	if !strings.Contains(out.String(), "2 results") || strings.Contains(out.String(), "load above") {
		t.Errorf("without a common plan:\n%s", out.String())
	}
}

func TestMergeHugeInputs(t *testing.T) {
	for _, in := range []string{
		`{"version":3,"meta":{"inputs":1000000000000000000}}`,
		`{"version":3,"meta":{"inputs":-5}}`,
	} {
		rep, err := ReadJSON(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		m, err := MergeReports(rep, rep)
		if err != nil {
			t.Fatal(err)
		}
		if m.Meta.Inputs != 2 || len(m.Meta.InputLabels) != 2 {
			t.Errorf("%s: Inputs = %d, InputLabels = %v", in, m.Meta.Inputs, m.Meta.InputLabels)
		}
	}
}

func TestUnlabeledInputsAreWrittenAsEmptyObjects(t *testing.T) {
	m, _ := MergeReports(metaReport(1, "", nil), metaReport(1, "", nil))
	var buf bytes.Buffer
	if err := m.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "null") || !strings.Contains(buf.String(), `"input_labels": [`) {
		t.Errorf("JSON has null or no input_labels:\n%s", buf.String())
	}
}
