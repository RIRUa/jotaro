package jotaro

import (
	"net/http"
	"slices"
)

// runTransport returns the round tripper that all users of a run share, and a function that releases it
// when the run ends.
//
// With Plan.RoundTripper it is that value, which belongs to the caller: it is neither changed nor closed.
// Otherwise it is a private transport (newTransport) with the pool sized for the plan, then configured by
// Plan.Transport. The dial tracking is installed last, so that it also wraps a dialer set by the hook.
func (p Plan) runTransport() (http.RoundTripper, func()) {
	if p.RoundTripper != nil {
		return p.RoundTripper, func() {}
	}
	t := newTransport()
	t.MaxIdleConns = p.maxConcurrency() * 2
	t.MaxIdleConnsPerHost = p.maxConcurrency()
	if p.Transport != nil {
		forgetAutoHTTP2(t)
		p.Transport(t)
	}
	trackDials(t)
	return t, t.CloseIdleConnections
}

// forgetAutoHTTP2 removes what net/http's automatic HTTP/2 set-up left in a cloned transport, so that the
// protocol follows the settings Plan.Transport makes.
//
// Clone initializes the source transport, which adds "h2" to its TLSClientConfig.NextProtos, and copies
// that config without the HTTP/2 implementation. If HTTP/2 were then turned off, the clone would still
// offer "h2" in the TLS handshake and fail to read the HTTP/2 server's answer. The list is dropped when it
// is exactly an automatic one ("h2" with or without "http/1.1"), so that net/http rebuilds it on first use in its normal order ("h2" first,
// which is the client's preference in ALPN); removing only "h2" would make it append "h2" after "http/1.1".
// A list that was customized, and a transport whose TLSNextProto is set, were configured by hand and are
// left alone.
func forgetAutoHTTP2(t *http.Transport) {
	if t.TLSNextProto != nil || t.TLSClientConfig == nil {
		return
	}
	// "h2" alone is the automatic list of a default transport limited to HTTP/2 (Protocols).
	if protos := t.TLSClientConfig.NextProtos; slices.Equal(protos, []string{"h2", "http/1.1"}) || slices.Equal(protos, []string{"h2"}) {
		t.TLSClientConfig.NextProtos = nil
	}
}
