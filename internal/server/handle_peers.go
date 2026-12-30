package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/resulthandle"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	// peerHandlePath follows a profile's path. A copy of this server answers another copy there
	// with a result handle it holds, under the same bearer token as the profile's MCP endpoint.
	peerHandlePath = "/handles/"
	// peerStoredAtHeader carries when the value was stored, as RFC 3339. It is absent when the
	// answering copy does not know the stored time.
	peerStoredAtHeader = "Pneumatube-Stored-At"
	// peerLookupTimeout bounds the whole search across peers, so a lost handle costs a script a
	// moment rather than its wall time.
	peerLookupTimeout = 2 * time.Second
	// maxPeerHandleBytes is the most a peer may send: the store's own limit on one value.
	maxPeerHandleBytes = 1 << 20
	// logKeyFailure names the category of a failed request to a peer.
	logKeyFailure = "failure"
)

// hostResolver is the part of net.Resolver that peer lookup uses, so tests can name the peers.
type hostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// handlePeers finds result handles that another copy of this server holds. Every copy behind a
// load balancer sees the same clients, but a handle lives in the memory of the copy that stored
// it, so the next script that reads it may reach a different copy.
type handlePeers struct {
	target   string
	client   *http.Client
	resolver hostResolver
	logger   *slog.Logger
	observer *observability.Observer
}

func newHandlePeers(target string, logger *slog.Logger, observer *observability.Observer) *handlePeers {
	// Result lookups carry a profile's bearer credential and stay on the deployment network.
	transport := &http.Transport{MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second}
	return &handlePeers{
		target:   target,
		client:   &http.Client{Timeout: peerLookupTimeout, Transport: transport},
		resolver: net.DefaultResolver,
		logger:   logger,
		observer: observer,
	}
}

// storedValue is a handle's value and when it was stored; a zero time means that is unknown.
type storedValue struct {
	value    json.RawMessage
	storedAt time.Time
}

var errPeerValue = errors.New("the peer sent a value that is not a stored result")

// peerStatusError is the status of a peer that answered neither with a value nor with not found.
type peerStatusError int

func (e peerStatusError) Error() string { return fmt.Sprintf("the peer answered status %d", int(e)) }

// peerFailure is what a warning says about a failed request to a peer. It names a category and
// never the error's own text: that can quote the request URL, which ends with the handle ID a
// script supplied, and a script can put any value there.
func peerFailure(err error) []any {
	var status peerStatusError
	var netErr net.Error
	switch {
	case errors.As(err, &status):
		return []any{logKeyFailure, "status", "status", int(status)}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return []any{logKeyFailure, "timeout"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return []any{logKeyFailure, "refused"}
	case errors.Is(err, errPeerValue):
		return []any{logKeyFailure, "invalid_reply"}
	}
	return []any{logKeyFailure, "other"}
}

// fetch asks every address target resolves to for id, and returns the first copy that holds it.
// The addresses include this copy's own, which answers not found: telling them apart would cost a
// lookup of the interfaces for no change in the result. A peer that fails is logged and skipped.
func (h *handlePeers) fetch(ctx context.Context, profilePath string, token secret.Value, id string) (storedValue, bool) {
	ctx, cancel := context.WithTimeout(ctx, peerLookupTimeout)
	defer cancel()
	host, port, err := net.SplitHostPort(h.target)
	if err != nil {
		h.logger.Warn("result handle peers are not host:port", "error", err)
		h.observer.CountHandlePeerLookup(observability.HandlePeerFailed)
		return storedValue{}, false
	}
	addrs, err := h.resolver.LookupHost(ctx, host)
	if err != nil {
		h.logger.Warn("looking up result handle peers", "error", err)
		h.observer.CountHandlePeerLookup(observability.HandlePeerFailed)
		return storedValue{}, false
	}
	found := make(chan storedValue, len(addrs))
	var wg sync.WaitGroup
	var failed atomic.Int32
	for _, addr := range addrs {
		wg.Go(func() {
			url := "http://" + net.JoinHostPort(addr, port) + profilePath + peerHandlePath + id
			held, err := h.ask(ctx, url, token)
			switch {
			case err != nil:
				failed.Add(1)
				// The search ends once one peer answers, which cancels the others: that is no fault.
				if !errors.Is(err, context.Canceled) {
					h.logger.Warn("asking a peer for a result handle", append([]any{"peer", addr}, peerFailure(err)...)...)
				}
			case held.value != nil:
				found <- held
			}
		})
	}
	go func() { wg.Wait(); close(found) }()
	if value, ok := <-found; ok {
		h.observer.CountHandlePeerLookup(observability.HandlePeerFound)
		return value, true
	}
	if failed.Load() > 0 {
		h.observer.CountHandlePeerLookup(observability.HandlePeerFailed)
	} else {
		h.observer.CountHandlePeerLookup(observability.HandlePeerMissing)
	}
	return storedValue{}, false
}

// ask returns the value, a nil value for a peer that does not hold it, or an error.
func (h *handlePeers) ask(ctx context.Context, url string, token secret.Value) (storedValue, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return storedValue{}, fmt.Errorf("building the peer request: %w", err)
	}
	if !token.IsEmpty() {
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return storedValue{}, fmt.Errorf("calling the peer: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return storedValue{}, nil
	default:
		return storedValue{}, peerStatusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPeerHandleBytes+1))
	if err != nil {
		return storedValue{}, fmt.Errorf("reading the peer's reply: %w", err)
	}
	if len(body) > maxPeerHandleBytes || !json.Valid(body) {
		return storedValue{}, errPeerValue
	}
	// A time that does not parse is left zero, which is reported as unknown.
	storedAt, err := time.Parse(time.RFC3339, resp.Header.Get(peerStoredAtHeader))
	if err != nil {
		storedAt = time.Time{}
	}
	return storedValue{value: body, storedAt: storedAt}, nil
}

// peerHandleHandler answers another copy of this server with a handle this copy holds. The
// bearer check in front of it gives the request the caller identity the handle was stored under,
// so a peer reads only what that token's own scripts stored. It reads this copy's store alone and
// never asks further, so two copies cannot send a request round between them.
func (p *profile) peerHandleHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := r.Context().Value(handlePrincipalKey{}).(string)
		value, storedAt, found := p.srv.handles.Get(resulthandle.Scope{Profile: p.cfg.Name, Principal: principal}, r.PathValue("id"))
		if !found {
			http.NotFound(w, r)
			return
		}
		if !storedAt.IsZero() {
			w.Header().Set(peerStoredAtHeader, storedAt.UTC().Format(time.RFC3339Nano))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// The value is JSON the store validated, sent as JSON to another copy of this server, which
		// validates it again; no browser renders it. A failed write is best effort: a peer that has
		// gone stops reading, and its own timeout reports it.
		_, _ = w.Write(value) //nolint:gosec // G705: JSON to a peer, not HTML; see above
	})
}
