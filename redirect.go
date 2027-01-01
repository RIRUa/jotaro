package jotaro

import (
	"context"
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
	// hook is the time the CheckRedirect of User.Client took after the round trip in flight was answered.
	// It is not part of the latency of that round trip.
	hook time.Duration
	// deadline is when Client.Timeout ends the whole chain, or zero. net/http does not show it to CheckRedirect.
	deadline time.Time
}

// setRedirects prepares x.client, a copy of the client of the executor, for the given mode.
func (x *exchange) setRedirects(mode Redirects) {
	x.client = *x.exec.client
	if x.client.Timeout > 0 {
		x.deadline = time.Now().Add(x.client.Timeout)
	}
	if mode == NoRedirects {
		x.client.CheckRedirect = useLastResponse
		return
	}
	next := x.client.CheckRedirect
	x.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// An error, including http.ErrUseLastResponse, ends the chain: the round trip in flight is
		// then the last one, and do records it.
		if next != nil {
			called := time.Now()
			err := next(req, via)
			x.hook = time.Since(called)
			if err != nil {
				return err
			}
		} else if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects") // the message of net/http
		}
		return x.nextHop(req)
	}
}

// latency returns how long the round trip in flight has taken.
func (x *exchange) latency(now time.Time) time.Duration { return now.Sub(x.rec.Start) - x.hook }

// chainOver returns the error that ends the chain when req, the request that follows a redirect, cannot be
// sent any more, and nil when it can. readErr is the error of reading the body of the redirect, if any.
func (x *exchange) chainOver(req *http.Request, now time.Time, readErr error) error {
	// A timeout or a cancellation while reading the body covers the whole chain.
	if kind := classify(readErr); kind == record.ErrTimeout || kind == record.ErrCanceled {
		return readErr
	}
	// The context or the client timeout can also end after the body has arrived, and the context can be
	// canceled with a cause that classify does not know.
	err := req.Context().Err()
	if err == nil && !x.deadline.IsZero() && !now.Before(x.deadline) {
		err = fmt.Errorf("jotaro: Client.Timeout exceeded before following the redirect: %w", context.DeadlineExceeded)
	}
	if err != nil && readErr != nil {
		return readErr
	}
	return err
}

// nextHop records the round trip that was answered with a redirect and starts the record of req, which
// follows it. It returns an error that ends the chain, and records nothing, when req cannot be sent any more
// because the request timed out or was canceled: net/http would send nothing for it and fail at once, and do
// then records the hop once, with the error.
func (x *exchange) nextHop(req *http.Request) error {
	// net/http reads only the start of this body; read all of it, as for any other response.
	n, err := io.Copy(io.Discard, req.Response.Body)
	now := time.Now()
	if over := x.chainOver(req, now, err); over != nil {
		return over
	}
	x.rec.Code = req.Response.StatusCode
	x.rec.BytesIn = n
	x.rec.Latency = x.latency(now)
	x.fill(&x.rec)
	if err != nil {
		x.rec.Err = classify(err) // net/http follows the redirect all the same
	}
	x.exec.emit(x.rec)

	now = time.Now()
	x.rec = x.exec.tag
	x.rec.Method = req.Method
	x.rec.URL = req.URL.Redacted()
	x.rec.BytesOut = req.ContentLength
	// The scheduled arrival time belongs to the first round trip only.
	x.rec.Start, x.rec.Scheduled = now, now
	x.restart(now)
	x.hook = 0
	return nil
}
