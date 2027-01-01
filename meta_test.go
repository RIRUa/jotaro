package jotaro

import (
	"bytes"
	"context"
	"errors"
	"runtime/debug"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RIRUa/jotaro/record"
)

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                                "",
		"http://localhost:8080/api":       "http://localhost:8080/api",
		"https://alice:s3cret@host/p?q=1": "https://host/p",
		"https://token@host":              "https://host",
		"https://host/hook?token=SECRET":  "https://host/hook",
		"https://host/p?a=1#frag":         "https://host/p",
		"https://host/p?":                 "https://host/p",
		"/hook?token=SECRET":              "",
		"alice:s3cret@host":               "",
		"http://alice:s3%zz@host":         "",
	} {
		if got := redactURL(in); got != want {
			t.Errorf("redactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJotaroVersion(t *testing.T) {
	dep := &debug.Module{Path: modulePath, Version: "v0.2.0"}
	for name, tc := range map[string]struct {
		info debug.BuildInfo
		want string
	}{
		"dependency": {debug.BuildInfo{Main: debug.Module{Path: "example.com/load"}, Deps: []*debug.Module{dep}}, "v0.2.0"},
		"main":       {debug.BuildInfo{Main: *dep}, "v0.2.0"},
		"devel":      {debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "(devel)"}}, ""},
		"absent":     {debug.BuildInfo{Main: debug.Module{Path: "example.com/load"}}, ""},
	} {
		if got := jotaroVersion(&tc.info, true); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestArrivalString(t *testing.T) {
	a := Stages(Stage{Arrival: Rate(10, time.Second), For: time.Second}, Stage{Arrival: Ramp(1, 5, time.Second, 2*time.Second), For: time.Minute})
	const want = "Stages({Rate(10, 1s), 1s}, {Ramp(1, 5, 1s, 2s), 1m0s})"
	if got := a.(interface{ String() string }).String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestRunRecordsMeta(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		labels := map[string]string{"env": "test"}
		var raw bytes.Buffer
		p := Plan{
			Scenario: &Scenario{Name: "s", Fn: func(_ context.Context, u *User) error { u.Think(time.Second); return nil }},
			BaseURL:  "http://user:pass@example.test",
			Users:    2,
			Duration: 3*time.Second + 5*time.Millisecond,
			Labels:   labels,
			Raw:      &raw,
		}
		rep, err := run(context.Background(), p, nil)
		if err != nil {
			t.Fatal(err)
		}
		labels["env"] = "changed"
		m := rep.Meta
		if m.Model != record.ModelUsers || m.Outcome != record.OutcomeCompleted || m.BaseURL != "http://example.test" ||
			m.Labels["env"] != "test" || m.Plan.Users != 2 || m.Plan.TimeoutNS != int64(defaultTimeout) {
			t.Errorf("Meta = %+v, plan %+v", m, m.Plan)
		}
		got, err := record.ReadRaw(&raw)
		if err != nil {
			t.Fatal(err)
		}
		if got.Meta == nil || got.Meta.Outcome != record.OutcomeCompleted || got.Meta.Labels["env"] != "test" {
			t.Errorf("raw Meta = %+v", got.Meta)
		}
	})
}

func TestRunRecordsOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := Plan{
			Scenario: &Scenario{Name: "s", Fn: func(_ context.Context, u *User) error {
				u.Think(time.Second)
				return errors.New("fail")
			}},
			Users:    1,
			Duration: 30*time.Second + 5*time.Millisecond,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		rep, err := run(ctx, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Meta.Outcome != record.OutcomeCanceled {
			t.Errorf("outcome = %q, want canceled", rep.Meta.Outcome)
		}

		p.AbortOn = []AbortRule{{When: "iteration_fail_rate>50%"}}
		rep, err = run(context.Background(), p, nil)
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("err = %v, want ErrAborted", err)
		}
		if rep.Meta.Outcome != record.OutcomeAborted || rep.Meta.AbortReason == "" {
			t.Errorf("outcome = %q, reason = %q", rep.Meta.Outcome, rep.Meta.AbortReason)
		}
	})
}
