package server

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// A script calls a function the catalogue lists, and the upstream answers that it has no such
// tool: the catalogue is out of date, because the tool was removed or renamed and nothing has
// announced it yet. The call still fails, and repeating it cannot help, but waiting for the next
// scheduled refresh would let the next script meet the same stale name. So the server reads the
// tool list at once, at most once in Options.UnknownToolRefreshInterval, and says in the call's
// error that it did.

const (
	// catalogueRefreshedMarker starts the text an error gets when the catalogue was refreshed
	// because the upstream did not know the tool. The hint chooser matches on it.
	catalogueRefreshedMarker = "the catalogue was refreshed because the upstream did not know this tool"
	// catalogueRefreshedText is that sentence with what to do about it.
	catalogueRefreshedText = catalogueRefreshedMarker + "; call search or describe for the functions it has now"
	// directRefreshedText is what a direct tool's failure says in its place: the client needs the
	// tool list again, not a search.
	directRefreshedText = "the upstream no longer has this tool and the catalogue was refreshed; list the tools again"
	// unknownToolRefreshTimeout bounds one such refresh. Every call that waits on it shares the one.
	unknownToolRefreshTimeout = 10 * time.Second
)

// unknownToolRefresh holds the one refresh that may be running and when the last one started.
type unknownToolRefresh struct {
	mu     sync.Mutex
	flight *refreshFlight
	last   time.Time
}

// refreshFlight is one refresh that calls can wait on.
type refreshFlight struct {
	done chan struct{}
	// err is the refresh's result, and is set before done closes.
	err error
}

// unknownToolError is the error of a call the upstream did not know the tool of, after the
// catalogue was refreshed. Its text says so first, and what the upstream said follows.
type unknownToolError struct{ err error }

func (e *unknownToolError) Error() string { return catalogueRefreshedText + ": " + e.err.Error() }
func (e *unknownToolError) Unwrap() error { return e.err }

// refreshOnUnknownTool wraps a call handler so that a call the upstream answers with "unknown
// tool" refreshes the catalogue and then fails with an error that says so. Any other result passes
// through unchanged. With no lister or an interval of zero it does nothing.
func (p *profile) refreshOnUnknownTool(next runner.CallHandler) runner.CallHandler {
	s := p.srv
	if s.opts.Lister == nil || s.opts.UnknownToolRefreshInterval <= 0 {
		return next
	}
	return func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		value, err := next(ctx, seq, name, args)
		if err == nil || !upstream.IsUnknownTool(err) || !s.refreshForUnknownTool(ctx) {
			return value, err
		}
		return value, &unknownToolError{err: err}
	}
}

// refreshForUnknownTool refreshes the catalogue for a call that met an unknown tool, and reports
// whether the catalogue was refreshed when it returns. A refresh already running is waited for and
// shared, so a burst of such calls costs one listing; one that started less than the interval ago
// is not repeated, and the call gets false.
func (s *Server) refreshForUnknownTool(ctx context.Context) bool {
	u := &s.unknown
	u.mu.Lock()
	if flight := u.flight; flight != nil {
		u.mu.Unlock()
		s.countUnknownToolRefresh(observability.RefreshJoined)
		return awaitRefresh(ctx, flight)
	}
	now := s.now()
	if !u.last.IsZero() && now.Sub(u.last) < s.opts.UnknownToolRefreshInterval {
		u.mu.Unlock()
		s.countUnknownToolRefresh(observability.RefreshLimited)
		return false
	}
	flight := &refreshFlight{done: make(chan struct{})}
	u.flight, u.last = flight, now
	u.mu.Unlock()

	// The refresh outlives the call that started it, so that the calls waiting on it are not
	// failed by that one call's deadline. It ends with the server, and the shutdown waits for it
	// because the call that started it is still in flight.
	s.inFlight.Add(1)
	go func() {
		defer s.inFlight.Done()
		refreshCtx, cancel := context.WithTimeout(s.killCtx, unknownToolRefreshTimeout)
		defer cancel()
		flight.err = s.Refresh(refreshCtx, s.opts.Lister)
		result := observability.RefreshRan
		if flight.err != nil {
			result = observability.RefreshFailed
		}
		u.mu.Lock()
		u.flight = nil
		u.mu.Unlock()
		close(flight.done)
		s.countUnknownToolRefresh(result)
	}()
	return awaitRefresh(ctx, flight)
}

// awaitRefresh waits for a refresh and reports whether it worked. A caller that gives up first
// gets false.
func awaitRefresh(ctx context.Context, flight *refreshFlight) bool {
	select {
	case <-flight.done:
		return flight.err == nil
	case <-ctx.Done():
		return false
	}
}

func (s *Server) countUnknownToolRefresh(result string) {
	if s.opts.Observer != nil {
		s.opts.Observer.CountUnknownToolRefresh(result)
	}
}
