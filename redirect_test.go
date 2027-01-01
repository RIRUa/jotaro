package jotaro

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/internal/memnet"
	"github.com/RIRUa/jotaro/record"
)

// redirectServer serves /login (302 to /home, sets a cookie), /keep (307 to /echo),
// /loop (redirects to itself), /away (302 to a closed port) and /home and /echo.
func redirectServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "s1"})
		w.Header().Set("Location", "/home")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "moved")
	})
	mux.HandleFunc("/home", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		if c, err := r.Cookie("session"); err == nil {
			_, _ = io.WriteString(w, r.Method+" "+c.Value)
		}
	})
	mux.HandleFunc("/keep", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/echo", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
	})
	// /stall answers 302 with one body byte of the 100 it declares, then waits for the client to give up.
	mux.HandleFunc("/stall", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/home")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "x")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// redirectExecutor returns an executor against srv and the records it produces.
func redirectExecutor(srv *httptest.Server) (*executor, *[]record.Record) {
	jar, _ := cookiejar.New(nil)
	client := srv.Client()
	client.Jar = jar
	recs := &[]record.Record{}
	return &executor{
		ctx:     context.Background(),
		client:  client,
		baseURL: srv.URL,
		sink:    func(r record.Record) { *recs = append(*recs, r) },
	}, recs
}

func TestRedirectHopsAreRecorded(t *testing.T) {
	srv := redirectServer(t)
	e, recs := redirectExecutor(srv)
	sched := time.Now().Add(-time.Second)
	e.sched = &schedSlot{}
	e.sched.set(sched)

	resp := newRequest(e, http.MethodPost, "/login").Body("a=1").Do()
	if resp.Err() != nil || resp.Code != 200 || string(resp.Body) != "GET s1" {
		t.Fatalf("response = %d %q %v, want 200 \"GET s1\"", resp.Code, resp.Body, resp.Err())
	}
	if len(*recs) != 2 {
		t.Fatalf("%d records, want 2", len(*recs))
	}
	first, second := (*recs)[0], (*recs)[1]
	if first.Method != "POST" || first.Code != 302 || first.BytesOut != 3 || first.BytesIn != 5 ||
		!strings.HasSuffix(first.URL, "/login") || first.Err != record.ErrNone {
		t.Errorf("first hop = %+v", first)
	}
	if second.Method != "GET" || second.Code != 200 || second.BytesOut != 0 || second.BytesIn != 6 ||
		!strings.HasSuffix(second.URL, "/home") {
		t.Errorf("second hop = %+v", second)
	}
	if !first.Scheduled.Equal(sched) || !second.Scheduled.Equal(second.Start) {
		t.Errorf("scheduled = %v and %v, want only the first to take the arrival time", first.Scheduled, second.Scheduled)
	}
	// Each hop has its own phases: the connection of the first is new, and the server delay is in the second only.
	if first.Conn != record.ConnNew || second.Conn != record.ConnReused || second.Connect != 0 {
		t.Errorf("conn = %q then %q (connect %v)", first.Conn, second.Conn, second.Connect)
	}
	if second.TTFB < 20*time.Millisecond || second.TTFB > second.Latency {
		t.Errorf("second hop ttfb = %v, latency %v", second.TTFB, second.Latency)
	}
	if first.Start.Add(first.Latency).After(second.Start) {
		t.Errorf("hops overlap")
	}
}

func TestNoRedirect(t *testing.T) {
	srv := redirectServer(t)
	for _, c := range []struct {
		name    string
		plan    Redirects
		build   func(*Request) *Request
		status  int
		records int
	}{
		{"default follows", RedirectDefault, func(r *Request) *Request { return r }, 200, 2},
		{"request", RedirectDefault, (*Request).NoRedirect, 302, 1},
		{"plan", NoRedirects, func(r *Request) *Request { return r }, 302, 1},
		{"request overrides plan", NoRedirects, (*Request).FollowRedirect, 200, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, recs := redirectExecutor(srv)
			e.redirects = c.plan
			resp := c.build(newRequest(e, http.MethodGet, "/login")).Do()
			if err := resp.ExpectStatus(c.status); err != nil {
				t.Fatal(err)
			}
			if c.status == 302 {
				if err := resp.ExpectHeader("Location", "/home"); err != nil {
					t.Error(err)
				}
				if string(resp.Body) != "moved" {
					t.Errorf("body = %q", resp.Body)
				}
			}
			if len(*recs) != c.records {
				t.Errorf("%d records, want %d", len(*recs), c.records)
			}
			if e.client.CheckRedirect != nil {
				t.Error("the shared client was modified")
			}
		})
	}
}

func TestRedirectKeepsBodyOn307(t *testing.T) {
	e, recs := redirectExecutor(redirectServer(t))
	resp := newRequest(e, http.MethodPost, "/keep").Body("hello").Do()
	if resp.Err() != nil || string(resp.Body) != "hello" {
		t.Fatalf("response = %q %v", resp.Body, resp.Err())
	}
	if len(*recs) != 2 || (*recs)[1].Method != "POST" || (*recs)[1].BytesOut != 5 {
		t.Fatalf("records = %+v", *recs)
	}
}

func TestRedirectFailures(t *testing.T) {
	srv := redirectServer(t)

	t.Run("too many", func(t *testing.T) {
		e, recs := redirectExecutor(srv)
		err := newRequest(e, http.MethodGet, "/loop").Do().Err()
		if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
			t.Fatalf("err = %v", err)
		}
		if len(*recs) != maxRedirects {
			t.Fatalf("%d records, want %d", len(*recs), maxRedirects)
		}
		if last := (*recs)[maxRedirects-1]; last.Err != record.ErrOther {
			t.Errorf("last record err = %q", last.Err)
		}
	})

	t.Run("target unreachable", func(t *testing.T) {
		e, recs := redirectExecutor(srv)
		if newRequest(e, http.MethodGet, "/away").Do().Err() == nil {
			t.Fatal("no error")
		}
		if len(*recs) != 2 || (*recs)[0].Code != 302 || (*recs)[0].Err != record.ErrNone || (*recs)[1].Err == record.ErrNone {
			t.Fatalf("records = %+v", *recs)
		}
	})

	// A hop whose body cannot be read in time ends the chain there: the next hop was never sent, so it is not recorded.
	t.Run("timeout while reading a redirect body", func(t *testing.T) {
		e, recs := redirectExecutor(srv)
		e.client.Timeout = 200 * time.Millisecond
		if err := newRequest(e, http.MethodGet, "/stall").Do().Err(); err == nil {
			t.Fatal("no error")
		}
		if len(*recs) != 1 || !strings.HasSuffix((*recs)[0].URL, "/stall") || (*recs)[0].Err != record.ErrTimeout {
			t.Fatalf("records = %+v", *recs)
		}
	})

	t.Run("cancel while reading a redirect body", func(t *testing.T) {
		e, recs := redirectExecutor(srv)
		ctx, cancel := context.WithCancel(context.Background())
		e.ctx = ctx
		time.AfterFunc(100*time.Millisecond, cancel)
		if err := newRequest(e, http.MethodGet, "/stall").Do().Err(); err == nil {
			t.Fatal("no error")
		}
		if len(*recs) != 1 || !strings.HasSuffix((*recs)[0].URL, "/stall") || (*recs)[0].Err != record.ErrCanceled {
			t.Fatalf("records = %+v", *recs)
		}
	})

	t.Run("CheckRedirect of the client", func(t *testing.T) {
		e, recs := redirectExecutor(srv)
		stop := errors.New("no")
		e.client.CheckRedirect = func(*http.Request, []*http.Request) error { return stop }
		if err := newRequest(e, http.MethodGet, "/login").Do().Err(); !errors.Is(err, stop) {
			t.Fatalf("err = %v", err)
		}
		if len(*recs) != 1 {
			t.Fatalf("%d records, want 1", len(*recs))
		}
	})
}

// memRedirectServer serves, over memnet, /moved (a 302 to /next) and /next. nextCalls counts the requests
// that reached /next.
func memRedirectServer(nextCalls *atomic.Int64) *memnet.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/moved", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/next")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "moved")
	})
	mux.HandleFunc("/next", func(http.ResponseWriter, *http.Request) { nextCalls.Add(1) })
	return memnet.Start(mux)
}

// TestRedirectChainEndsAfterBody checks that the request following a redirect is not recorded when the
// request is canceled or times out after the body of the redirect has arrived.
func TestRedirectChainEndsAfterBody(t *testing.T) {
	const limit = time.Second
	for _, c := range []struct {
		name    string
		timeout time.Duration
		cause   error
		err     record.ErrKind
	}{
		{"canceled", 0, nil, record.ErrCanceled},
		{"canceled with a cause", 0, errors.New("shutdown"), record.ErrCanceled},
		{"client timeout", limit, nil, record.ErrTimeout},
	} {
		t.Run(c.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var nextCalls atomic.Int64
				srv := memRedirectServer(&nextCalls)
				defer srv.Close()
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				client := &http.Client{Timeout: c.timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
					time.Sleep(2 * limit)
					if c.timeout == 0 {
						cancel(c.cause)
					}
					return nil
				}}
				var recs []record.Record
				e := &executor{ctx: ctx, client: client, baseURL: srv.URL,
					sink: func(r record.Record) { recs = append(recs, r) }}

				if newRequest(e, http.MethodGet, "/moved").Do().Err() == nil {
					t.Fatal("no error")
				}
				if len(recs) != 1 || nextCalls.Load() != 0 {
					t.Fatalf("records = %+v, %d requests to /next, want the redirect only", recs, nextCalls.Load())
				}
				if r := recs[0]; !strings.HasSuffix(r.URL, "/moved") || r.Err != c.err || r.Latency != memnet.Latency {
					t.Errorf("record = %+v, want error %q and latency %v", r, c.err, memnet.Latency)
				}
			})
		})
	}
}

// TestRedirectLatencyExcludesCheckRedirect checks that the time a CheckRedirect of the client takes belongs to
// neither of the round trips around it.
func TestRedirectLatencyExcludesCheckRedirect(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  error
		records int
	}{
		{"followed", nil, 2},
		{"last response", http.ErrUseLastResponse, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var nextCalls atomic.Int64
				srv := memRedirectServer(&nextCalls)
				defer srv.Close()
				client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
					time.Sleep(time.Second)
					return c.answer
				}}
				var recs []record.Record
				e := &executor{ctx: context.Background(), client: client, baseURL: srv.URL,
					sink: func(r record.Record) { recs = append(recs, r) }}

				resp := newRequest(e, http.MethodGet, "/moved").Do()
				if resp.Err() != nil || len(recs) != c.records {
					t.Fatalf("err = %v, records = %+v", resp.Err(), recs)
				}
				if c.answer != nil && string(resp.Body) != "moved" {
					t.Errorf("body = %q", resp.Body)
				}
				for i, r := range recs {
					// Each round trip takes the latency of the network and nothing else.
					if r.Latency != memnet.Latency {
						t.Errorf("record %d: latency = %v, want %v", i, r.Latency, memnet.Latency)
					}
				}
			})
		})
	}
}

func TestUnknownRedirectsValue(t *testing.T) {
	sc := NewScenario("s", func(context.Context, *User) error { return nil })
	_, err := Run(context.Background(), Plan{Scenario: sc, Users: 1, Duration: time.Second, Redirects: 9})
	if err == nil || !strings.Contains(err.Error(), "unknown Redirects value 9") {
		t.Errorf("Run: err = %v", err)
	}
	e := &executor{ctx: context.Background(), client: &http.Client{}}
	r := newRequest(e, http.MethodGet, "http://127.0.0.1:1/")
	r.Spec.Redirects = -1
	if err := r.Do().Err(); err == nil || !strings.Contains(err.Error(), "unknown Redirects value -1") {
		t.Errorf("Do: err = %v", err)
	}
}

// TestPlanRedirectsReachesRequests checks the way from the Plan to the request of a step.
func TestPlanRedirectsReachesRequests(t *testing.T) {
	srv := redirectServer(t)
	sc := NewScenario("s", func(_ context.Context, u *User) error {
		return u.Step("login", func(s *Step) error {
			return s.Get("/login").Do().ExpectStatus(http.StatusFound)
		})
	})
	rep, err := Run(context.Background(), Plan{
		Scenario: sc, BaseURL: srv.URL, Users: 1, Duration: 100 * time.Millisecond, Redirects: NoRedirects,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Requests.Count == 0 || rep.Requests.Status["3xx"] != rep.Requests.Count {
		t.Errorf("requests = %d, status = %v", rep.Requests.Count, rep.Requests.Status)
	}
}
