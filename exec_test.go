package jotaro

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/record"
	"github.com/RIRUa/jotaro/report"
)

// testExec returns an executor that collects the resulting record.Record values into records.
func testExec(t *testing.T, baseURL string, client *http.Client) (*executor, *[]record.Record) {
	t.Helper()
	var (
		mu      sync.Mutex
		records []record.Record
	)
	if client == nil {
		client = &http.Client{}
	}
	e := &executor{
		ctx:     context.Background(),
		client:  client,
		baseURL: baseURL,
		tag:     record.Record{Scenario: "s", Step: "st", UserID: 7, Iteration: 3},
		sink: func(r record.Record) {
			mu.Lock()
			records = append(records, r)
			mu.Unlock()
		},
	}
	return e, &records
}

func TestDoRecordsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"token":"abc"}`))
	}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, nil)
	var out struct{ Token string }
	if err := newRequest(e, "GET", "/login").Do().Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Token != "abc" {
		t.Fatalf("token = %q", out.Token)
	}

	if len(*recs) != 1 {
		t.Fatalf("records = %d, want 1", len(*recs))
	}
	r := (*recs)[0]
	if r.Code != 200 || r.Err != record.ErrNone {
		t.Fatalf("Code=%d Err=%q", r.Code, r.Err)
	}
	if r.Scenario != "s" || r.Step != "st" || r.UserID != 7 || r.Iteration != 3 {
		t.Fatalf("tag was not carried over: %+v", r)
	}
	if r.URL != srv.URL+"/login" || r.Method != "GET" {
		t.Fatalf("URL/Method = %q %q", r.Method, r.URL)
	}
	if r.TTFB < 0 || r.TTFB > r.Latency {
		t.Fatalf("Latency=%v TTFB=%v", r.Latency, r.TTFB)
	}
	// Windows has a coarse clock, and a loopback request can be measured as 0.
	if runtime.GOOS != "windows" && (r.Latency <= 0 || r.TTFB <= 0) {
		t.Fatalf("Latency=%v TTFB=%v", r.Latency, r.TTFB)
	}
	if r.BytesIn != int64(len(`{"token":"abc"}`)) {
		t.Fatalf("BytesIn = %d", r.BytesIn)
	}
	if !r.Scheduled.Equal(r.Start) {
		t.Fatalf("Scheduled should equal Start in the Users model")
	}
}

func TestDoSendsJSONAndBearer(t *testing.T) {
	var gotAuth, gotType string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &gotBody)
		w.WriteHeader(201)
	}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, nil)
	err := newRequest(e, "POST", "/orders").
		Bearer("tok").JSON(map[string]any{"item": "x"}).Do().ExpectStatus(201)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" || gotType != "application/json" || gotBody["item"] != "x" {
		t.Fatalf("auth=%q type=%q body=%v", gotAuth, gotType, gotBody)
	}
	if (*recs)[0].BytesOut != int64(len(`{"item":"x"}`)) {
		t.Fatalf("BytesOut = %d", (*recs)[0].BytesOut)
	}
}

func TestHTTPErrorStatusIsNotAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, nil)
	resp := newRequest(e, "GET", "/nope").Do()
	if resp.Err() != nil || resp.Code != 404 {
		t.Fatalf("Err=%v Code=%d", resp.Err(), resp.Code)
	}
	if r := (*recs)[0]; r.Code != 404 || r.Err != record.ErrNone {
		t.Fatalf("Code=%d Err=%q", r.Code, r.Err)
	}

	err := resp.ExpectStatus(200)
	var ee *ExpectError
	if !errors.As(err, &ee) || ee.Want != 200 || ee.Got != 404 {
		t.Fatalf("err = %v", err)
	}
	if classify(err) != record.ErrExpect {
		t.Fatalf("classify = %q", classify(err))
	}
}

func TestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	e, recs := testExec(t, url, nil)
	resp := newRequest(e, "GET", "/").Do()
	if resp.Err() == nil {
		t.Fatal("an error should be returned")
	}
	r := (*recs)[0]
	if r.Err != record.ErrConnRefused || r.Code != 0 {
		t.Fatalf("Err=%q Code=%d", r.Err, r.Code)
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, &http.Client{Timeout: 50 * time.Millisecond})
	newRequest(e, "GET", "/").Do()
	if r := (*recs)[0]; r.Err != record.ErrTimeout {
		t.Fatalf("Err = %q, want timeout", r.Err)
	}
}

func TestCanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx = ctx
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	newRequest(e, "GET", "/").Do()
	if r := (*recs)[0]; r.Err != record.ErrCanceled {
		t.Fatalf("Err = %q, want canceled", r.Err)
	}
}

func TestResolve(t *testing.T) {
	e := &executor{baseURL: "http://h:8080/"}
	cases := map[string]string{
		"/a":                  "http://h:8080/a",
		"a":                   "http://h:8080/a",
		"":                    "http://h:8080/",
		"https://other/x?y=1": "https://other/x?y=1",
		"/a?b=1":              "http://h:8080/a?b=1",
	}
	for in, want := range cases {
		if got := e.resolve(in); got != want {
			t.Errorf("resolve(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJSONEncodeErrorIsNotRecorded(t *testing.T) {
	e, recs := testExec(t, "http://unused", nil)
	resp := newRequest(e, "POST", "/").JSON(make(chan int)).Do()
	if resp.Err() == nil {
		t.Fatal("an unencodable value should be an error")
	}
	if len(*recs) != 0 {
		t.Fatalf("nothing was sent, so no record should remain: %d", len(*recs))
	}
}

// From the second request on, the same client reuses the connection, and DNS / Connect / TLS are not measured.
func TestConnReuse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	e, recs := testExec(t, srv.URL, srv.Client())
	for i := 0; i < 2; i++ {
		if err := newRequest(e, "GET", "/").Do().ExpectStatus(200); err != nil {
			t.Fatal(err)
		}
	}
	got := *recs
	if len(got) != 2 {
		t.Fatalf("records = %d", len(got))
	}
	if got[0].Conn != record.ConnNew {
		t.Errorf("the first should be a new connection: %+v", got[0])
	}
	// Windows has a coarse clock, and a loopback connect can be measured as 0.
	if runtime.GOOS != "windows" && (got[0].Connect <= 0 || got[0].TLS <= 0) {
		t.Errorf("the first should be a new connection with Connect/TLS: %+v", got[0])
	}
	if got[1].Conn != record.ConnReused || got[1].Connect != 0 || got[1].TLS != 0 || got[1].DNS != 0 {
		t.Errorf("the second should reuse the connection with no phases: %+v", got[1])
	}
}

// A request whose status line arrived but whose body read failed is a failed request: the report counts it under
// its error kind only, never in a status class as well (#149). The raw record keeps the code for diagnosis.
func TestFailedBodyIsNotInAStatusClass(t *testing.T) {
	// Each handler promises 100 bytes, sends 7 and then either stalls until the client gives up or hangs up.
	handler := func(status int, stall bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(status)
			w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			if stall {
				<-r.Context().Done()
			}
		})
	}
	cases := []struct {
		name  string
		h     http.Handler
		kind  record.ErrKind
		code  int
		which string // the status class the request would have been counted in before the fix
	}{
		{"timeout while reading the body", handler(200, true), record.ErrTimeout, 200, "2xx"},
		{"truncated body", handler(200, false), record.ErrOther, 200, "2xx"},
		{"5xx with a truncated body", handler(503, false), record.ErrOther, 503, "5xx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()

			var raw bytes.Buffer
			rep, err := Run(context.Background(), Plan{
				BaseURL: srv.URL, Users: 2, Timeout: 100 * time.Millisecond, Duration: 250 * time.Millisecond,
				Raw: &raw,
				Scenario: NewScenario("s", func(ctx context.Context, u *User) error {
					return u.Step("a", func(s *Step) error { return s.Get("/").Do().ExpectStatus(200) })
				}),
			})
			if err != nil {
				t.Fatal(err)
			}

			q := rep.Requests
			if q.Count == 0 {
				t.Fatal("no requests were made")
			}
			if len(q.Status) != 0 {
				t.Errorf("Status = %v, want none: every request failed (%s would have been %d)", q.Status, tc.which, q.Count)
			}
			if q.Errors[tc.kind] != q.Count || len(q.Errors) != 1 {
				t.Errorf("Errors = %v, want %s=%d", q.Errors, tc.kind, q.Count)
			}
			for _, p := range rep.Series {
				if p.HTTP5xx != 0 {
					t.Errorf("series second %d: http_5xx = %d, want 0 (a failed request is not a 5xx response)", p.Second, p.HTTP5xx)
				}
			}

			// The raw data keeps the status that was received, and aggregating it again gives the same answer.
			rr, err := record.ReadRaw(&raw)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rr.Requests {
				if r.Code != tc.code || r.Err != tc.kind {
					t.Errorf("raw record: Code=%d Err=%q, want %d and %q", r.Code, r.Err, tc.code, tc.kind)
				}
			}
			if again := report.FromRaw(rr).Requests; len(again.Status) != 0 || again.Errors[tc.kind] != q.Count {
				t.Errorf("FromRaw: Status=%v Errors=%v, want no status and %s=%d", again.Status, again.Errors, tc.kind, q.Count)
			}
		})
	}
}
