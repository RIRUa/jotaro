package report

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/RIRUa/jotaro/record"
)

// mergeMeta combines the Meta of the reports as described on MergeReports. It returns nil when none has one.
func mergeMeta(reps []*Report) *record.Meta {
	if len(reps) == 1 {
		return reps[0].Meta.Clone() // a merge of one result is that result
	}
	metas := make([]*record.Meta, len(reps))
	known := false
	for i, r := range reps {
		metas[i] = r.Meta
		known = known || r.Meta != nil
		if r.Meta == nil {
			metas[i] = &record.Meta{}
		}
	}
	if !known {
		return nil
	}

	out := metas[0].Clone()
	var (
		reasons           []string
		aborted, canceled bool
		inputs            []map[string]string
	)
	for _, m := range metas {
		keepCommon(&out.JotaroVersion, m.JotaroVersion)
		keepCommon(&out.GoVersion, m.GoVersion)
		keepCommon(&out.OS, m.OS)
		keepCommon(&out.Arch, m.Arch)
		keepCommon(&out.GOMAXPROCS, m.GOMAXPROCS)
		keepCommon(&out.BaseURL, m.BaseURL)
		keepCommon(&out.Model, m.Model)
		keepCommon(&out.Outcome, m.Outcome)
		if !samePlan(out.Plan, m.Plan) {
			out.Plan = nil
		}
		if !sameScenarios(out.Scenarios, m.Scenarios) {
			out.Scenarios = nil
		}
		maps.DeleteFunc(out.Labels, func(k, v string) bool {
			w, ok := m.Labels[k]
			return !ok || w != v
		})

		aborted = aborted || m.Outcome == record.OutcomeAborted
		canceled = canceled || m.Outcome == record.OutcomeCanceled
		if m.AbortReason != "" && !slices.Contains(reasons, m.AbortReason) {
			reasons = append(reasons, m.AbortReason)
		}
		// An input that is itself merged contributes the labels of its own inputs, one entry each. Nothing is
		// sized from Inputs, which comes from a file and can be anything.
		own := m.InputLabels
		if len(own) == 0 {
			own = []map[string]string{m.Labels}
		}
		for _, l := range own {
			inputs = append(inputs, maps.Clone(l))
		}
	}
	switch {
	case aborted:
		out.Outcome = record.OutcomeAborted
	case canceled:
		out.Outcome = record.OutcomeCanceled
	}
	out.AbortReason = strings.Join(reasons, "; ")
	// A merge always lists one entry per input, empty when an input has no labels, so the positions are kept.
	out.InputLabels, out.Inputs = inputs, len(inputs)
	return out.Clone()
}

// inputCount is how many runs m stands for: 1 unless it is itself the product of a merge. It is only compared,
// never used as a size, because it comes from the file.
func inputCount(m *record.Meta) int {
	return max(m.Inputs, 1)
}

// sameScenarios reports whether a and b are the same mix, whatever the order.
func sameScenarios(a, b []record.ScenarioInfo) bool {
	byName := func(x, y record.ScenarioInfo) int { return strings.Compare(x.Name, y.Name) }
	return slices.Equal(slices.SortedFunc(slices.Values(a), byName), slices.SortedFunc(slices.Values(b), byName))
}

// keepCommon clears *dst when v differs from it.
func keepCommon[T comparable](dst *T, v T) {
	if *dst != v {
		var zero T
		*dst = zero
	}
}

// samePlan reports whether a and b are both nil or describe the same load.
func samePlan(a, b *record.PlanInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return len(planDiff(a, b)) == 0
}

// planDiff names the fields in which the two plans differ.
func planDiff(a, b *record.PlanInfo) []string {
	var out []string
	for _, f := range []struct {
		name string
		same bool
	}{
		{"duration", a.DurationNS == b.DurationNS},
		{"users", a.Users == b.Users},
		{"start users", a.StartUsers == b.StartUsers},
		{"user stages", slices.Equal(a.UserStages, b.UserStages)},
		{"arrival", a.Arrival == b.Arrival},
		{"max users", a.MaxUsers == b.MaxUsers},
		{"timeout", a.TimeoutNS == b.TimeoutNS},
		{"grace", a.GraceNS == b.GraceNS},
	} {
		if !f.same {
			out = append(out, f.name)
		}
	}
	return out
}

// metaWarnings says why two results may not be comparable. It says nothing about what either does not know.
func metaWarnings(base, cur *record.Meta) []string {
	if base == nil || cur == nil {
		return nil
	}
	var diff []string
	switch {
	case base.Model != "" && cur.Model != "" && base.Model != cur.Model:
		diff = []string{"load model"}
	case base.Plan != nil && cur.Plan != nil:
		diff = planDiff(base.Plan, cur.Plan)
	}
	if base.Scenarios != nil && cur.Scenarios != nil && !sameScenarios(base.Scenarios, cur.Scenarios) {
		diff = append(diff, "scenarios")
	}
	if inputCount(base) != inputCount(cur) {
		diff = append(diff, "number of merged inputs")
	}
	var out []string
	if len(diff) > 0 {
		out = append(out, "the two runs used different plans ("+strings.Join(diff, ", ")+")")
	}
	for _, r := range []struct {
		name string
		m    *record.Meta
	}{{"base", base}, {"new", cur}} {
		if o := r.m.Outcome; o == record.OutcomeAborted || o == record.OutcomeCanceled {
			out = append(out, fmt.Sprintf("the %s run was %s, so it did not run the whole plan", r.name, o))
		}
	}
	return out
}

// metaRow is one line of the description of a run in the text and HTML reports.
type metaRow struct {
	Name, Value string
}

// metaRows describes m for people. Unknown fields have no row.
func metaRows(m *record.Meta) []metaRow {
	if m == nil {
		return nil
	}
	var rows []metaRow
	add := func(name, value string) {
		if value != "" {
			rows = append(rows, metaRow{name, value})
		}
	}
	add("load", formatLoad(m.Plan))
	if len(m.Scenarios) > 1 {
		parts := make([]string, len(m.Scenarios))
		for i, s := range m.Scenarios {
			parts[i] = fmt.Sprintf("%s=%d", s.Name, s.Weight)
		}
		add("scenarios", strings.Join(parts, " "))
	}
	if m.Inputs > 0 {
		note := fmt.Sprintf("%d results", m.Inputs)
		if m.Plan != nil {
			note += "; the load above is that of one of them, not the sum"
		}
		add("merged", note)
	}
	add("target", m.BaseURL)
	outcome := string(m.Outcome)
	if m.AbortReason != "" {
		outcome += ": " + m.AbortReason
	}
	add("outcome", outcome)
	add("labels", formatLabels(m.Labels))
	for i, l := range m.InputLabels {
		add(fmt.Sprintf("input %d", i+1), formatLabels(l))
	}
	var env []string
	if m.JotaroVersion != "" {
		env = append(env, "jotaro "+m.JotaroVersion)
	}
	if m.GoVersion != "" {
		env = append(env, m.GoVersion)
	}
	if m.OS != "" && m.Arch != "" {
		env = append(env, m.OS+"/"+m.Arch)
	}
	if m.GOMAXPROCS > 0 {
		env = append(env, fmt.Sprintf("GOMAXPROCS=%d", m.GOMAXPROCS))
	}
	add("run by", strings.Join(env, ", "))
	return rows
}

// formatLoad is a one-line description of p, or "" when p is nil.
func formatLoad(p *record.PlanInfo) string {
	if p == nil {
		return ""
	}
	var parts []string
	switch {
	case p.Arrival != "":
		parts = append(parts, p.Arrival, fmt.Sprintf("max users %d", p.MaxUsers))
	case len(p.UserStages) > 0:
		stages := make([]string, len(p.UserStages))
		for i, s := range p.UserStages {
			stages[i] = fmt.Sprintf("%d over %s", s.Target, time.Duration(s.ForNS))
		}
		parts = append(parts, fmt.Sprintf("users from %d: %s", p.StartUsers, strings.Join(stages, ", ")))
	default:
		parts = append(parts, fmt.Sprintf("users %d", p.Users))
	}
	parts = append(parts,
		"duration "+time.Duration(p.DurationNS).String(),
		"timeout "+time.Duration(p.TimeoutNS).String(),
		"grace "+time.Duration(p.GraceNS).String())
	return strings.Join(parts, "; ")
}

// quoteIfControl quotes s as a Go string when it has a control character, so that a label cannot add a line
// to the text report or hide the rest of one.
func quoteIfControl(s string) string {
	if strings.ContainsFunc(s, unicode.IsControl) {
		return strconv.Quote(s)
	}
	return s
}

// formatLabels lists labels as "commit=abc env=staging", sorted by key.
func formatLabels(l map[string]string) string {
	parts := make([]string, 0, len(l))
	for _, k := range slices.Sorted(maps.Keys(l)) {
		parts = append(parts, quoteIfControl(k)+"="+quoteIfControl(l[k]))
	}
	return strings.Join(parts, " ")
}
