package jotaro

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// RequestSpec describes a request.
// It is kept as data separate from execution so that it can later be built from YAML and the like.
type RequestSpec struct {
	Method string
	Path   string
	Query  url.Values // added to the query of Path
	Header http.Header
	Body   []byte
	// Redirects overrides Plan.Redirects for this request. The zero value, RedirectDefault, does not.
	Redirects Redirects
}

// Request is a request builder. Send it with Do.
//
// Builder methods return the Request so calls can be chained. A failure while building
// (for example JSON that cannot be encoded) is stored and returned later by the Response,
// which keeps the chain free of error checks.
type Request struct {
	// Spec is the data form of the request. It can be edited directly before Do.
	Spec RequestSpec

	exec *executor
	// err is the first build error. Do returns it in the Response without sending anything.
	err error
}

// newRequest starts a request of the given method and path. The path is resolved against the base URL in Do.
func newRequest(exec *executor, method, path string) *Request {
	return &Request{
		Spec: RequestSpec{Method: method, Path: path, Header: http.Header{}},
		exec: exec,
	}
}

// JSON sets the body as JSON.
func (r *Request) JSON(v any) *Request {
	b, err := json.Marshal(v)
	if err != nil {
		r.err = fmt.Errorf("jotaro: failed to encode JSON: %w", err)
		return r
	}
	r.Spec.Body = b
	r.Spec.Header.Set("Content-Type", "application/json")
	return r
}

// Body sets the body according to its type.
//
//	[]byte / string  sent as is. Content-Type is not set; add it with Header if you need it
//	io.Reader        read to the end and sent as is. Content-Type is not set
//	url.Values       same as Form
//	anything else    same as JSON (structs, maps, slices, ...)
//
// nil sets nothing. Use JSON when you want to make it explicit that the body is JSON
// (also when you want to send a string as a JSON string).
func (r *Request) Body(v any) *Request {
	switch b := v.(type) {
	case nil:
		return r
	case []byte:
		r.Spec.Body = b
	case string:
		r.Spec.Body = []byte(b)
	case io.Reader:
		data, err := io.ReadAll(b)
		if err != nil {
			r.err = fmt.Errorf("jotaro: failed to read body: %w", err)
			return r
		}
		r.Spec.Body = data
	case url.Values:
		return r.Form(b)
	default:
		return r.JSON(v)
	}
	return r
}

// Form sets the body as application/x-www-form-urlencoded.
func (r *Request) Form(v url.Values) *Request {
	r.Spec.Body = []byte(v.Encode())
	r.Spec.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// Query adds a query parameter. Repeating a key gives multiple values.
// Unlike writing it directly into Path, the value is escaped. A query written into Path
// is sent as is: if it contains a space or a control character, Do returns an error and
// sends nothing. (The path part of Path is escaped by net/http.)
func (r *Request) Query(key, value string) *Request {
	if r.Spec.Query == nil {
		r.Spec.Query = url.Values{}
	}
	r.Spec.Query.Add(key, value)
	return r
}

// Queries adds several query parameters at once.
func (r *Request) Queries(v url.Values) *Request {
	for k, vs := range v {
		for _, x := range vs {
			r.Query(k, x)
		}
	}
	return r
}

// Headers sets several headers at once. An existing key is overwritten.
func (r *Request) Headers(h map[string]string) *Request {
	for k, v := range h {
		r.Header(k, v)
	}
	return r
}

// Header sets a header.
//
// Header("Host", v) sets the Host header that is sent (net/http would otherwise ignore it),
// so a request can go to an IP address or a load balancer while selecting a virtual host.
// It does not change the address that is connected to, nor the TLS server name
// (SNI and certificate verification); that is a separate setting of the TLS configuration.
func (r *Request) Header(key, value string) *Request {
	r.Spec.Header.Set(key, value)
	return r
}

// Host sets the Host header that is sent. It is the same as Header("Host", host).
// See Header for what it does not change.
func (r *Request) Host(host string) *Request {
	return r.Header("Host", host)
}

// Bearer sets a Bearer token in the Authorization header.
func (r *Request) Bearer(token string) *Request {
	return r.Header("Authorization", "Bearer "+token)
}

// Basic sets Basic authentication in the Authorization header.
func (r *Request) Basic(user, pass string) *Request {
	return r.Header("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
}

// NoRedirect makes this request not follow redirects, so the 3xx response itself can be checked:
//
//	s.Post("/login").Form(creds).NoRedirect().Do().ExpectStatus(http.StatusFound)
//
// It overrides Plan.Redirects.
func (r *Request) NoRedirect() *Request {
	r.Spec.Redirects = NoRedirects
	return r
}

// FollowRedirect makes this request follow redirects even when Plan.Redirects is NoRedirects.
func (r *Request) FollowRedirect() *Request {
	r.Spec.Redirects = FollowRedirects
	return r
}

// checkRawQuery returns an error when the query written into path (the part after "?", up to
// a "#") holds a space, a control character or a DEL. net/http escapes the path component itself,
// but it sends the query as written, so such a byte would go out raw and be rejected by most
// servers with 400, which looks like a server problem. Nothing is sent instead.
func checkRawQuery(path string) error {
	_, q, ok := strings.Cut(path, "?")
	if !ok {
		return nil
	}
	q, _, _ = strings.Cut(q, "#")
	for i := 0; i < len(q); i++ {
		if c := q[i]; c <= ' ' || c == 0x7f {
			return fmt.Errorf("jotaro: the query in path %q has a byte that is not valid in a request target (%#02x at index %d of the query); "+
				"add query values with Query, or escape them with url.QueryEscape", path, c, i)
		}
	}
	return nil
}

// Do sends the request.
// A network error is kept in the response and returned by Decode or ExpectStatus.
func (r *Request) Do() *Response {
	return r.exec.do(r)
}

// withQuery returns rawURL with q added. If rawURL already has a query, q is appended after it.
func withQuery(rawURL string, q url.Values) string {
	if len(q) == 0 {
		return rawURL
	}
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return rawURL + sep + q.Encode()
}
