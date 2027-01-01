package jotaro

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPlanValidateFields(t *testing.T) {
	sc := NewScenario("s", func(context.Context, *User) error { return nil })
	closed := Plan{Scenario: sc, Users: 1, Duration: time.Second}
	tests := []struct {
		name string
		edit func(*Plan)
		want string // a part of the error; empty means the Plan is valid
	}{
		{"defaults", func(*Plan) {}, ""},
		{"negative Timeout", func(p *Plan) { p.Timeout = -time.Second }, "Plan.Timeout"},
		{"negative Grace", func(p *Plan) { p.Grace = -time.Second }, "Plan.Grace"},
		{"MaxUsers with Users", func(p *Plan) { p.MaxUsers = 5 }, "Plan.MaxUsers"},
		{"MaxUsers with UserStages", func(p *Plan) {
			p.Users, p.UserStages, p.MaxUsers = 0, []UserStage{{Target: 1, For: time.Second}}, 5
		}, "Plan.MaxUsers"},
		{"MaxUsers with Arrival", func(p *Plan) {
			p.Users, p.Arrival, p.MaxUsers = 0, Rate(1, time.Second), 5
		}, ""},
		{"http BaseURL", func(p *Plan) { p.BaseURL = "http://localhost:8080" }, ""},
		{"https BaseURL with a path", func(p *Plan) { p.BaseURL = "https://example.com/api/" }, ""},
		{"upper case scheme", func(p *Plan) { p.BaseURL = "HTTP://localhost" }, ""},
		{"IPv6 BaseURL", func(p *Plan) { p.BaseURL = "http://[::1]:8080" }, ""},
		{"BaseURL without a scheme", func(p *Plan) { p.BaseURL = "localhost:8080" }, `"localhost:8080"`},
		{"BaseURL with an address and no scheme", func(p *Plan) { p.BaseURL = "127.0.0.1:8080" }, `"127.0.0.1:8080"`},
		{"misspelled scheme", func(p *Plan) { p.BaseURL = "htp://localhost" }, `"htp://localhost"`},
		{"BaseURL without a host", func(p *Plan) { p.BaseURL = "http:///api" }, `"http:///api"`},
		{"BaseURL that is a path", func(p *Plan) { p.BaseURL = "/api" }, `"/api"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := closed
			tt.edit(&p)
			err := p.validate()
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("validate() = %v, want nil", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("validate() = %v, want an error containing %s", err, tt.want)
			}
		})
	}
}

// A relative path without Plan.BaseURL can never be sent, so it is reported as a mistake in the test code and
// is not counted as a failed request of the target.
func TestRunRelativePathWithoutBaseURL(t *testing.T) {
	for _, path := range []string{"/x", "x", ""} {
		t.Run(path, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var got error
				sc := NewScenario("s", func(ctx context.Context, u *User) error {
					time.Sleep(10 * time.Millisecond) // let the fake clock move: nothing is sent
					got = u.Step("a", func(s *Step) error { return s.Get(path).Do().ExpectStatus(200) })
					return got
				})
				rep, err := run(context.Background(), Plan{Scenario: sc, Users: 1, Duration: 55 * time.Millisecond}, fakeServerAfter(time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
				if got == nil || !strings.Contains(got.Error(), "Plan.BaseURL") {
					t.Errorf("error = %v, want one that names Plan.BaseURL", got)
				}
				if rep.Requests.Count != 0 {
					t.Errorf("requests = %d, want 0", rep.Requests.Count)
				}
			})
		})
	}
}

// An absolute URL does not need Plan.BaseURL.
func TestRunAbsoluteURLWithoutBaseURL(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		sc := NewScenario("s", func(ctx context.Context, u *User) error {
			return u.Step("a", func(s *Step) error { return s.Get("http://stub.test/x").Do().ExpectStatus(200) })
		})
		rep, err := run(context.Background(), Plan{Scenario: sc, Users: 1, Duration: 55 * time.Millisecond}, fakeServerAfter(10*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		if rep.Requests.Count == 0 || len(rep.Requests.Errors) != 0 {
			t.Errorf("requests = %d, errors = %v, want requests without errors", rep.Requests.Count, rep.Requests.Errors)
		}
	})
}
