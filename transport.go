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
// offer "h2" in the TLS handshake and fail to read the HTTP/2 server's answer. net/http adds "h2" again
// when the transport is first used with HTTP/2 enabled. A transport whose TLSNextProto is set was
// configured by hand and is left alone.
func forgetAutoHTTP2(t *http.Transport) {
	if t.TLSNextProto != nil || t.TLSClientConfig == nil {
		return
	}
	// The clone owns its TLSClientConfig, but the slice may still be shared with the source.
	t.TLSClientConfig.NextProtos = slices.DeleteFunc(slices.Clone(t.TLSClientConfig.NextProtos),
		func(proto string) bool { return proto == "h2" })
}
