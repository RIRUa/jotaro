package record

import (
	"maps"
	"slices"
)

// Outcome is how a run ended.
type Outcome string

// The values of Outcome. The empty string means unknown, such as in the raw data of a run that was killed.
const (
	OutcomeCompleted Outcome = "completed" // the run lasted until the end of the plan
	OutcomeAborted   Outcome = "aborted"   // a rule of Plan.AbortOn stopped it
	OutcomeCanceled  Outcome = "canceled"  // the context given to Run was done before the run ended
)

// The values of Meta.Model.
const (
	ModelUsers      = "users"       // a fixed number of users (Plan.Users)
	ModelUserStages = "user_stages" // a changing number of users (Plan.UserStages)
	ModelArrival    = "arrival"     // the open model (Plan.Arrival)
)

// Meta describes what was run: the load, the target, the program that ran it and how the run ended.
// Run fills it in, and it is carried through raw data, aggregated JSON and MergeReports.
//
// A field that is unknown is zero. The JSON tags are the form in both the raw data and the aggregated JSON,
// where all durations are integer nanoseconds.
type Meta struct {
	// JotaroVersion is the version of the jotaro module in the program that ran, such as "v0.2.0".
	// It is empty when the build does not record it (a build inside the jotaro repository, or a test binary).
	JotaroVersion string `json:"jotaro_version,omitempty"`
	GoVersion     string `json:"go_version,omitempty"`
	OS            string `json:"os,omitempty"`
	Arch          string `json:"arch,omitempty"`
	GOMAXPROCS    int    `json:"gomaxprocs,omitempty"`

	// BaseURL is Plan.BaseURL without its userinfo, query and fragment, so that credentials and tokens are not written.
	BaseURL string `json:"base_url,omitempty"`
	// Model is ModelUsers, ModelUserStages or ModelArrival.
	Model     string         `json:"model,omitempty"`
	Plan      *PlanInfo      `json:"plan,omitempty"`
	Scenarios []ScenarioInfo `json:"scenarios,omitempty"`

	Outcome Outcome `json:"outcome,omitempty"`
	// AbortReason says which rule of Plan.AbortOn stopped the run, and when.
	AbortReason string `json:"abort_reason,omitempty"`
	// Labels is Plan.Labels. In a merged result it holds the labels that all inputs share.
	Labels map[string]string `json:"labels,omitempty"`
	// Inputs is the number of results that were merged into this one, counting the inputs of inputs that
	// were merged themselves. It is 0 for a result that is not the product of a merge.
	Inputs int `json:"inputs,omitempty"`
	// InputLabels is set only in a merged result: the labels of each input, in the order they were given.
	InputLabels []map[string]string `json:"input_labels,omitempty"`
}

// PlanInfo is the load of a run. The limits are the effective values, with the defaults applied.
type PlanInfo struct {
	DurationNS int64       `json:"duration_ns"`
	Users      int         `json:"users,omitempty"`
	StartUsers int         `json:"start_users,omitempty"`
	UserStages []StageInfo `json:"user_stages,omitempty"`
	// Arrival describes Plan.Arrival, such as "Rate(10, 1s)".
	Arrival string `json:"arrival,omitempty"`
	// MaxUsers is the concurrency cap of the open model. It is 0 in the closed model.
	MaxUsers  int   `json:"max_users,omitempty"`
	TimeoutNS int64 `json:"timeout_ns"`
	GraceNS   int64 `json:"grace_ns"`
}

// StageInfo is one stage of Plan.UserStages.
type StageInfo struct {
	Target int   `json:"target"`
	ForNS  int64 `json:"for_ns"`
}

// ScenarioInfo is a scenario of the plan and its weight in the mix (1 with Plan.Scenario).
type ScenarioInfo struct {
	Name   string `json:"name"`
	Weight int    `json:"weight"`
}

// Clone returns a deep copy of m. Empty slices and maps become nil. The clone of nil is nil.
func (m *Meta) Clone() *Meta {
	if m == nil {
		return nil
	}
	c := *m
	if m.Plan != nil {
		p := *m.Plan
		p.UserStages = append([]StageInfo(nil), p.UserStages...)
		c.Plan = &p
	}
	c.Scenarios = append([]ScenarioInfo(nil), m.Scenarios...)
	c.Labels = cloneLabels(m.Labels)
	c.InputLabels = slices.Clone(m.InputLabels)
	for i, l := range c.InputLabels {
		c.InputLabels[i] = maps.Clone(l)
		if c.InputLabels[i] == nil {
			c.InputLabels[i] = map[string]string{} // written as {}, not null, like the other empty collections
		}
	}
	if len(c.InputLabels) == 0 {
		c.InputLabels = nil
	}
	return &c
}

func cloneLabels(l map[string]string) map[string]string {
	if len(l) == 0 {
		return nil
	}
	return maps.Clone(l)
}
