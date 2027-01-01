package jotaro

import (
	"fmt"
	"net/url"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/RIRUa/jotaro/record"
)

// modulePath is the module whose version is recorded as record.Meta.JotaroVersion.
const modulePath = "github.com/RIRUa/jotaro"

// meta describes the run of p for the report and the raw data. timeout and grace are the effective
// limits. The outcome is not known yet.
func (p Plan) meta(timeout, grace time.Duration) *record.Meta {
	m := &record.Meta{
		JotaroVersion: jotaroVersion(debug.ReadBuildInfo()),
		GoVersion:     runtime.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		GOMAXPROCS:    runtime.GOMAXPROCS(0),
		BaseURL:       redactURL(p.BaseURL),
		Labels:        p.Labels,
		Plan: &record.PlanInfo{
			DurationNS: p.Duration.Nanoseconds(),
			TimeoutNS:  timeout.Nanoseconds(),
			GraceNS:    grace.Nanoseconds(),
		},
	}
	switch {
	case p.Arrival != nil:
		m.Model = record.ModelArrival
		m.Plan.Arrival = fmt.Sprint(p.Arrival)
		m.Plan.MaxUsers = p.maxConcurrency()
	case p.UserStages != nil:
		m.Model = record.ModelUserStages
		m.Plan.StartUsers = p.StartUsers
		for _, st := range p.UserStages {
			m.Plan.UserStages = append(m.Plan.UserStages, record.StageInfo{Target: st.Target, ForNS: st.For.Nanoseconds()})
		}
	default:
		m.Model = record.ModelUsers
		m.Plan.Users = p.Users
	}
	if p.Scenarios == nil {
		m.Scenarios = []record.ScenarioInfo{{Name: p.Scenario.Name, Weight: 1}}
	}
	for _, w := range p.Scenarios {
		m.Scenarios = append(m.Scenarios, record.ScenarioInfo{Name: w.Scenario.Name, Weight: w.Weight})
	}
	return m.Clone() // detach Labels from the caller's map
}

// redactURL returns raw without its userinfo, query and fragment, the places where credentials and tokens
// usually are (https://user:pass@host/path?token=...). When it cannot tell where they are (the URL does not
// parse, or has no host) and there may be one, it returns "" rather than risk writing a secret.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" {
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String()
	}
	if strings.ContainsAny(raw, "@?#") {
		return ""
	}
	return raw
}

// jotaroVersion finds the version of this module in the build information of the running program.
// It returns "" when it is not recorded.
func jotaroVersion(info *debug.BuildInfo, ok bool) string {
	if !ok {
		return ""
	}
	mod := &info.Main
	if mod.Path != modulePath {
		mod = nil
		for _, d := range info.Deps {
			if d.Path == modulePath {
				mod = d
				break
			}
		}
	}
	if mod == nil {
		return ""
	}
	if mod.Replace != nil {
		mod = mod.Replace
	}
	if mod.Version == "(devel)" {
		return ""
	}
	return mod.Version
}
