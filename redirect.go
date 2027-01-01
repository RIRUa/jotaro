package jotaro

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/RIRUa/jotaro/record"
)

// Redirects says what a request does when the server answers with a redirect.
// It is set for a whole run in [Plan.Redirects] and for one request in [RequestSpec.Redirects]
// (usually with [Request.NoRedirect] or [Request.FollowRedirect]).
type Redirects int

// The values of Redirects.
const (
	// RedirectDefault leaves the choice to the level above: a request does what Plan.Redirects says,
	// and Plan.Redirects itself means FollowRedirects. It is the zero value.
	RedirectDefault Redirects = iota
	// FollowRedirects follows redirects as User.Client does (up to 10, or as its CheckRedirect says).
	// Every round trip is recorded as a request of its own.
	FollowRedirects
	// NoRedirects does not follow: the 3xx response is the response of the request.
	NoRedirects
)

// maxRedirects is the limit of net/http for a client without CheckRedirect.
const maxRedirects = 10

// valid reports whether r is one of the values above.
func (r Redirects) valid() error {
	if r < RedirectDefault || r > NoRedirects {
		return fmt.Errorf("jotaro: unknown Redirects value %d", int(r))
	}
	return nil
}

// useLastResponse is the CheckRedirect of a request that does not follow redirects.
func useLastResponse(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// exchange is the state of one Do, which is one round trip or, when redirects are followed, several.
type exchange struct {
	tracer // the phases of the round trip in flight

	exec *executor
	// rec is the record of the round trip in flight.
	rec record.Record
	// client is a private copy of User.Client, so that CheckRedirect can be set for this request only:
	// requests of one step share the client and can run concurrently.
	client http.Client
}

// setRedirects prepares x.client, a copy of the client of the executor, for the given mode.
func (x *exchange) setRedirects(mode Redirects) {
	x.client = *x.exec.client
	if mode == NoRedirects {
		x.client.CheckRedirect = useLastResponse
		return
	}
	next := x.client.CheckRedirect
	x.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// The hop ends when its redirect response arrives, not after the user's CheckRedirect has run.
		now := time.Now()
		// An error, including http.ErrUseLastResponse, ends the chain: the round trip in flight is
		// then the last one, and do records it.
		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
		} else if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects") // the message of net/http
		}
		return x.nextHop(req, now)
	}
}

// nextHop records the round trip that was answered with a redirect (it ended at now) and starts the record of
// req, which follows it. It returns an error that ends the chain when the body of the redirect response cannot
// be read because the deadline passed or the run was cancelled: net/http would send nothing for req and fail at
// once, and do then records the hop once, with the error.
func (x *exchange) nextHop(req *http.Request, now time.Time) error {
	// net/http reads only the start of this body; read all of it, as for any other response.
	n, err := io.Copy(io.Discard, req.Response.Body)
	if kind := classify(err); kind == record.ErrTimeout || kind == record.ErrCanceled {
		return err
	}
	x.rec.Code = req.Response.StatusCode
	x.rec.BytesIn = n
	x.rec.Latency = now.Sub(x.rec.Start)
	x.fill(&x.rec)
	if err != nil {
		x.rec.Err = classify(err) // net/http follows the redirect all the same
	}
	x.exec.emit(x.rec)

	x.rec = x.exec.tag
	x.rec.Method = req.Method
	x.rec.URL = req.URL.Redacted()
	x.rec.BytesOut = req.ContentLength
	// The scheduled arrival time belongs to the first round trip only.
	x.rec.Start, x.rec.Scheduled = now, now
	x.restart(now)
	return nil
}
