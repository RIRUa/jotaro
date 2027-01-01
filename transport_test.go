package jotaro

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RIRUa/jotaro/report"
)

// protoServer is a TLS server that offers HTTP/2 and remembers which protocols the requests used.
type protoServer struct {
	*httptest.Server
	pool *x509.CertPool

	mu     sync.Mutex
	protos map[string]bool
}

func newProtoServer(t *testing.T) *protoServer {
	t.Helper()
	s := &protoServer{pool: x509.NewCertPool(), protos: map[string]bool{}}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.protos[r.Proto] = true
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	s.pool.AddCert(s.Certificate())
	return s
}

func (s *protoServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for p := range s.protos {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// runGet runs one user that sends GETs to url for a short time with the given settings.
func runGet(t *testing.T, url string, p Plan) *report.Report {
	t.Helper()
	p.BaseURL = url
	p.Users = 1
	p.Duration = 100 * time.Millisecond
	p.Scenario = NewScenario("s", func(_ context.Context, u *User) error {
		return u.Step("get", func(s *Step) error {
			err := s.Get("/").Do().Err()
			u.Think(5 * time.Millisecond)
			return err
		})
	})
	rep, err := Run(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestPlanTransportProtocol(t *testing.T) {
	// replace assigns a new TLS config, amend changes the one of the prepared transport.
	replace := func(tr *http.Transport, pool *x509.CertPool) {
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	amend := func(tr *http.Transport, pool *x509.CertPool) {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	forceOff := func(tr *http.Transport) { tr.ForceAttemptHTTP2 = false }
	only := func(set func(*http.Protocols, bool)) func(*http.Transport) {
		return func(tr *http.Transport) {
			tr.Protocols = new(http.Protocols)
			set(tr.Protocols, true)
		}
	}
	http1, http2 := only((*http.Protocols).SetHTTP1), only((*http.Protocols).SetHTTP2)
	keep := func(*http.Transport) {}
	tests := []struct {
		name  string
		trust func(*http.Transport, *x509.CertPool)
		set   func(*http.Transport)
		want  string
	}{
		{"new config, defaults", replace, keep, "HTTP/2.0"},
		{"new config, ForceAttemptHTTP2 off", replace, forceOff, "HTTP/1.1"},
		{"amended config, defaults", amend, keep, "HTTP/2.0"},
		{"amended config, ForceAttemptHTTP2 off", amend, forceOff, "HTTP/1.1"},
		{"amended config, HTTP/1 only", amend, http1, "HTTP/1.1"},
		{"amended config, HTTP/2 only", amend, http2, "HTTP/2.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newProtoServer(t)
			rep := runGet(t, s.URL, Plan{Transport: func(tr *http.Transport) {
				tt.trust(tr, s.pool)
				tt.set(tr)
			}})
			if got := s.seen(); !slices.Equal(got, []string{tt.want}) {
				t.Errorf("protocols = %v, want [%s] (errors: %v)", got, tt.want, rep.Requests.Errors)
			}
		})
	}
}

func TestPlanTransportIsPreparedAndCalledOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	var calls, dials atomic.Int64
	var maxIdle, maxIdlePerHost int
	rep := runGet(t, "http://jotaro.invalid", Plan{Transport: func(tr *http.Transport) {
		calls.Add(1)
		maxIdle, maxIdlePerHost = tr.MaxIdleConns, tr.MaxIdleConnsPerHost
		tr.Proxy = nil
		// Pin every request to the test server.
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(srv.URL, "http://"))
		}
	}})

	if calls.Load() != 1 {
		t.Errorf("Transport was called %d times, want 1", calls.Load())
	}
	if maxIdle != 2 || maxIdlePerHost != 1 {
		t.Errorf("pool = (%d, %d), want (2, 1)", maxIdle, maxIdlePerHost)
	}
	if dials.Load() != 1 {
		t.Errorf("dials = %d, want 1", dials.Load())
	}
	// The dialer of the hook is wrapped by the connection tracking.
	if rep.Requests.NewConns != 1 || rep.Requests.ReusedConns != rep.Requests.Count-1 {
		t.Errorf("conns: new=%d reused=%d of %d requests", rep.Requests.NewConns, rep.Requests.ReusedConns, rep.Requests.Count)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPlanRoundTripper(t *testing.T) {
	var calls atomic.Int64
	rep := runGet(t, "http://jotaro.invalid", Plan{RoundTripper: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})})
	if calls.Load() == 0 || int(calls.Load()) != rep.Requests.Count {
		t.Errorf("RoundTripper calls = %d, requests = %d", calls.Load(), rep.Requests.Count)
	}
}

func TestPlanTransportAndRoundTripperTogether(t *testing.T) {
	_, err := Run(context.Background(), Plan{
		Scenario:     NewScenario("s", func(context.Context, *User) error { return nil }),
		Users:        1,
		Duration:     time.Second,
		Transport:    func(*http.Transport) {},
		RoundTripper: http.DefaultTransport,
	})
	if err == nil || !strings.Contains(err.Error(), "cannot be set together") {
		t.Fatalf("err = %v", err)
	}
}

// newOfferedServer is a protoServer that also records the ALPN list of each client hello, in the order offered.
func newOfferedServer(t *testing.T) (*protoServer, func() [][]string) {
	t.Helper()
	s := newProtoServer(t)
	var mu sync.Mutex
	var offered [][]string
	s.TLS.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		offered = append(offered, slices.Clone(h.SupportedProtos))
		return nil, nil
	}
	return s, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(offered)
	}
}

// A hook that does nothing about TLS or the protocol must not change the order in which the protocols are
// offered: a server that honors the client's order would otherwise pick HTTP/1.1.
func TestPlanTransportKeepsALPNOrder(t *testing.T) {
	for name, hook := range map[string]func(*http.Transport, *x509.CertPool){
		"no hook": nil,
		"proxy only": func(tr *http.Transport, pool *x509.CertPool) {
			tr.Proxy = nil
			tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, offered := newOfferedServer(t)
			p := Plan{}
			if hook != nil {
				p.Transport = func(tr *http.Transport) { hook(tr, s.pool) }
			} else {
				// Without a hook the plan needs another way to trust the test certificate.
				p.RoundTripper = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: s.pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
			}
			runGet(t, s.URL, p)
			got := offered()
			if len(got) == 0 || !slices.Equal(got[0], []string{"h2", "http/1.1"}) {
				t.Errorf("offered = %v, want [h2 http/1.1] first", got)
			}
		})
	}
}

// With a hook that amends the prepared TLS config (it exists after Clone), the order is the normal one too.
func TestPlanTransportAmendedConfigKeepsALPNOrder(t *testing.T) {
	s, offered := newOfferedServer(t)
	runGet(t, s.URL, Plan{Transport: func(tr *http.Transport) {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = s.pool
		tr.Proxy = nil
	}})
	if got := offered(); len(got) == 0 || !slices.Equal(got[0], []string{"h2", "http/1.1"}) {
		t.Errorf("offered = %v, want [h2 http/1.1] first", got)
	}
}

// closeSpy is a RoundTripper that notices CloseIdleConnections.
type closeSpy struct {
	http.RoundTripper
	closed atomic.Int64
}

func (c *closeSpy) CloseIdleConnections() { c.closed.Add(1) }

// Run does not own a RoundTripper it was given, so it must not close it.
func TestPlanRoundTripperIsNotClosed(t *testing.T) {
	spy := &closeSpy{RoundTripper: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	runGet(t, "http://jotaro.invalid", Plan{RoundTripper: spy})
	if n := spy.closed.Load(); n != 0 {
		t.Errorf("CloseIdleConnections was called %d times on the caller's RoundTripper", n)
	}
}

// When http.DefaultTransport is limited to HTTP/2, the clone's automatic list is just "h2". A hook that
// switches to HTTP/1 only must still work.
func TestPlanTransportFromHTTP2OnlyDefault(t *testing.T) {
	orig := http.DefaultTransport
	dt := orig.(*http.Transport).Clone()
	dt.Protocols = new(http.Protocols)
	dt.Protocols.SetHTTP2(true)
	http.DefaultTransport = dt
	t.Cleanup(func() { http.DefaultTransport = orig })

	s := newProtoServer(t)
	rep := runGet(t, s.URL, Plan{Transport: func(tr *http.Transport) {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = s.pool
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP1(true)
	}})
	if got := s.seen(); !slices.Equal(got, []string{"HTTP/1.1"}) {
		t.Errorf("protocols = %v, want [HTTP/1.1] (errors: %v)", got, rep.Requests.Errors)
	}
}
