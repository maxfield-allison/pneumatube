package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sync/atomic"
)

// errResponseTooLarge is returned by a response body that passes its byte limit.
var errResponseTooLarge = errors.New("response body larger than the limit")

// overflowKey carries a flag that a response body sets when it passes the size limit. The SDK
// reports a failed body read without its cause, so this is how a call learns that the response
// was too large.
type overflowKey struct{}

// withOverflowFlag returns a context whose requests report a body overflow in the returned flag.
func withOverflowFlag(ctx context.Context) (context.Context, *atomic.Bool) {
	flag := new(atomic.Bool)
	return context.WithValue(ctx, overflowKey{}, flag), flag
}

// roundTripper adds the configured headers to every request, caps every response body and
// handles a refused credential. It never modifies the request it is given, as the
// http.RoundTripper contract requires.
//
// An answer of 401 is returned as an error that wraps ErrUnauthorized, and the response body is
// dropped, so the upstream's own text about the refusal never reaches a log or a script. The MCP
// transport treats an error from here as a request that did not run, so the session stays usable
// once the credential is right again. Before it gives up, it asks the credentials for fresh
// values and sends the request once more when they differ from the refused ones.
type roundTripper struct {
	base     http.RoundTripper
	creds    *credentials
	maxBytes int64
	// streams leaves a text/event-stream response without a total byte limit, because such a
	// response stays open for as long as the session and any total would end it. The MCP transport
	// bounds each event on it instead. Every other response is still capped.
	streams bool
}

// errRequestNotSent marks a request that failed before the upstream answered it: no connection,
// a connection that dropped, or a failed handshake.
var errRequestNotSent = errors.New("the request could not be sent")

func (t *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	sent := t.creds.current()
	resp, err := t.send(req, sent, req.Body)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		resp, err = t.retryRefused(req, sent, resp)
	}
	if err != nil {
		return nil, err
	}
	if t.streams && isEventStream(resp) {
		return resp, nil
	}
	flag, _ := req.Context().Value(overflowKey{}).(*atomic.Bool)
	resp.Body = &cappedBody{body: resp.Body, left: t.maxBytes, overflow: flag}
	return resp, nil
}

// send makes one attempt with the given headers and body.
func (t *roundTripper) send(req *http.Request, headers []Header, body io.ReadCloser) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Body = body
	for _, h := range headers {
		out.Header.Set(h.Name, h.Value.Reveal())
	}
	resp, err := t.base.RoundTrip(out)
	if err != nil && req.Context().Err() == nil {
		err = fmt.Errorf("%w: %w", errRequestNotSent, err)
	}
	return resp, err
}

// retryRefused answers a 401 to a request sent with the headers sent. It repeats the request once
// when the credentials have a different value to offer, which is safe because the upstream
// refused the request before running it. Otherwise it returns the refusal as an error.
func (t *roundTripper) retryRefused(req *http.Request, sent []Header, refused *http.Response) (*http.Response, error) {
	closeResponse(refused)
	fresh, changed := t.creds.refreshed(sent)
	if !changed {
		return nil, errCredentialRefused
	}
	body, replayable := replayBody(req)
	if !replayable {
		return nil, errCredentialRefused
	}
	resp, err := t.send(req, fresh, body)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		closeResponse(resp)
		return nil, errCredentialRefused
	}
	return resp, err
}

// errCredentialRefused is what a 401 becomes. The status is in the text for the operator's log.
var errCredentialRefused = fmt.Errorf("%w: HTTP %d", ErrUnauthorized, http.StatusUnauthorized)

// replayBody returns a fresh copy of the request body, and false when there is none to give.
func replayBody(req *http.Request) (io.ReadCloser, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return req.Body, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, err := req.GetBody()
	return body, err == nil
}

// closeResponse releases a response that will not be read.
func closeResponse(resp *http.Response) {
	// Best effort: the body is being dropped, so a failed read or close changes nothing.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscardedBytes))
	_ = resp.Body.Close()
}

// maxDiscardedBytes bounds how much of a dropped response is read, so that the connection can be
// reused without waiting for an upstream that sends a long body.
const maxDiscardedBytes = 4 << 10

func isEventStream(resp *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && mediaType == "text/event-stream"
}

// cappedBody fails the read that would pass the byte limit.
type cappedBody struct {
	body     io.ReadCloser
	left     int64
	overflow *atomic.Bool // nil when the request carries no flag
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, b.tooLarge()
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.body.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return 0, b.tooLarge()
	}
	return n, err
}

func (b *cappedBody) tooLarge() error {
	if b.overflow != nil {
		b.overflow.Store(true)
	}
	return errResponseTooLarge
}

func (b *cappedBody) Close() error { return b.body.Close() }
