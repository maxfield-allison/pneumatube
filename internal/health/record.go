// Package health keeps the small in-memory record of how each upstream is doing.
//
// The record has no loop and makes no call of its own. The upstream client reports into it from
// the places where it already learns something: a call that came back, a call that failed, a
// catalogue refresh, a session that was replaced. A reader asks for a Snapshot, which is also what
// the status endpoint, the metrics and the status block of an error reply are built from.
//
// An upstream is in one of four states, decided by this order:
//
//  1. credential_refused: the last answer the upstream gave was a refusal of the credential.
//  2. unreachable: the last attempt failed because the upstream could not be reached, and nothing
//     has come back since.
//  3. degraded: the upstream answers, but the last catalogue refresh failed, or a call timed out
//     or lost its connection within the degraded window, which is Options.DegradedWindow.
//  4. ok: none of the above.
//
// Any answer from the upstream (a result, a tool's own error, a protocol rejection) ends
// credential_refused and unreachable. A state that is only degraded for a window lapses on its own
// when the window ends, and Since then says when it did.
package health

import (
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

// DefaultDegradedWindow is how long a call that timed out or lost its connection keeps an upstream
// degraded, when Options.DegradedWindow is zero.
const DefaultDegradedWindow = time.Minute

// State says how an upstream is doing.
type State string

// The states, from healthy to worst.
const (
	StateOK                State = "ok"
	StateDegraded          State = "degraded"
	StateUnreachable       State = "unreachable"
	StateCredentialRefused State = "credential_refused" //nolint:gosec // G101: the name of a state, not a credential
)

// States lists every state, from healthy to worst.
func States() []State {
	return []State{StateOK, StateDegraded, StateUnreachable, StateCredentialRefused}
}

// Usable reports whether calls to an upstream in this state can be expected to work: it is ok or
// degraded.
func (s State) Usable() bool { return s == StateOK || s == StateDegraded }

// rank orders the states for picking the worst of several.
func (s State) rank() int {
	for i, state := range States() {
		if s == state {
			return i
		}
	}
	return 0
}

// Results of a catalogue refresh, as the record reports them.
const (
	RefreshOK     = "ok"
	RefreshFailed = "failed"
)

// FailureOther names a refresh failure that is none of the kinds in the guidance package, such as
// a tool list that was too long to follow.
const FailureOther = "other"

// Options configures a Record.
type Options struct {
	// DegradedWindow is how long a timeout or a lost connection keeps an upstream degraded. Zero
	// means DefaultDegradedWindow.
	DegradedWindow time.Duration
	// Now returns the current time. Nil means time.Now; a test sets it to move the clock.
	Now func() time.Time
}

// Record is the health of every upstream. A nil *Record accepts every report and remembers
// nothing, so a client built without one needs no checks. It is safe for concurrent use.
type Record struct {
	window time.Duration
	now    func() time.Time

	mu        sync.Mutex
	upstreams map[string]*entry
}

// New returns an empty Record.
func New(opts Options) *Record {
	r := &Record{window: opts.DegradedWindow, now: opts.Now, upstreams: map[string]*entry{}}
	if r.window <= 0 {
		r.window = DefaultDegradedWindow
	}
	if r.now == nil {
		r.now = time.Now
	}
	return r
}

// entry is what the record holds about one upstream.
type entry struct {
	state State
	since time.Time
	// lapses is when the state ends by itself, or zero when only an event can end it.
	lapses time.Time

	// The facts the state is decided from.
	unreachable   bool
	refused       bool
	transientAt   time.Time
	refreshFailed bool

	lastSuccess time.Time
	// refreshAt is the last attempt at a catalogue refresh, whatever its result; goodRefreshAt is
	// the last one that worked.
	refreshAt     time.Time
	refreshResult string
	refreshKind   string
	goodRefreshAt time.Time
	tools         int

	refusals, replacements, retries uint64
}

// derive decides the state at the given moment from the facts, and when that state ends by itself.
func (e *entry) derive(at time.Time, window time.Duration) (State, time.Time) {
	switch {
	case e.refused:
		return StateCredentialRefused, time.Time{}
	case e.unreachable:
		return StateUnreachable, time.Time{}
	case e.refreshFailed:
		return StateDegraded, time.Time{}
	}
	if !e.transientAt.IsZero() {
		if end := e.transientAt.Add(window); at.Before(end) {
			return StateDegraded, end
		}
	}
	return StateOK, time.Time{}
}

// move recomputes the state at the given moment and notes when it changed.
func (e *entry) move(at time.Time, window time.Duration) {
	state, lapses := e.derive(at, window)
	if state != e.state {
		e.state, e.since = state, at
	}
	e.lapses = lapses
}

// settle lets a state that has lapsed end at the moment it ended, then brings the state up to
// the given moment.
func (e *entry) settle(at time.Time, window time.Duration) {
	for !e.lapses.IsZero() && !at.Before(e.lapses) {
		e.move(e.lapses, window)
	}
	e.move(at, window)
}

// update applies one report to the named upstream, registering it first when it is new.
func (r *Record) update(name string, apply func(e *entry, now time.Time)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	e := r.entryLocked(name, now)
	e.settle(now, r.window)
	apply(e, now)
	e.move(now, r.window)
}

// entryLocked returns the entry of an upstream, adding it as ok when it is new.
func (r *Record) entryLocked(name string, now time.Time) *entry {
	e, ok := r.upstreams[name]
	if !ok {
		e = &entry{state: StateOK, since: now}
		r.upstreams[name] = e
	}
	return e
}

// Register adds an upstream, which starts out ok. Reporting on an unknown name registers it too.
func (r *Record) Register(name string) { r.update(name, func(*entry, time.Time) {}) }

// Reached reports that the upstream answered: a connection was made, or a request got a reply of
// any kind.
func (r *Record) Reached(name string) {
	r.update(name, func(e *entry, _ time.Time) { e.answered() })
}

// CallSucceeded reports a call that returned a result.
func (r *Record) CallSucceeded(name string) {
	r.update(name, func(e *entry, now time.Time) {
		e.answered()
		e.lastSuccess = now
	})
}

// CallFailed reports a call that failed, by the kind of its failure. An unavailable call leaves
// the upstream unreachable until something answers, a timeout degrades it for the window, and an
// unauthorized call marks the credential as refused. A tool's own error, a rejection and a response
// over the limit are answers, so they show the upstream is reachable. Any other kind says nothing
// about the upstream and is ignored.
func (r *Record) CallFailed(name string, kind guidance.Kind) {
	r.update(name, func(e *entry, now time.Time) { e.failed(kind, now) })
}

// CatalogueRefreshed reports a catalogue refresh that worked, and how many tools it listed.
func (r *Record) CatalogueRefreshed(name string, tools int) {
	r.update(name, func(e *entry, now time.Time) {
		e.answered()
		e.refreshFailed = false
		e.refreshAt, e.goodRefreshAt = now, now
		e.refreshResult, e.refreshKind = RefreshOK, ""
		e.tools = tools
	})
}

// CatalogueFailed reports a catalogue refresh that failed. kind is how it failed, or empty when
// that is not one of the guidance kinds; the last catalogue stays in use either way.
func (r *Record) CatalogueFailed(name string, kind guidance.Kind) {
	r.update(name, func(e *entry, now time.Time) {
		e.refreshFailed = true
		e.refreshAt = now
		e.refreshResult = RefreshFailed
		e.refreshKind = string(kind)
		if kind == "" {
			e.refreshKind = FailureOther
			return
		}
		e.failed(kind, now)
	})
}

// SessionReplaced reports that a broken session was replaced by a new one.
func (r *Record) SessionReplaced(name string) {
	r.update(name, func(e *entry, _ time.Time) { e.replacements++ })
}

// ReadRetried reports a read that was sent again after its connection failed.
func (r *Record) ReadRetried(name string) {
	r.update(name, func(e *entry, _ time.Time) { e.retries++ })
}

// answered clears what only silence or a refusal can have set.
func (e *entry) answered() { e.unreachable, e.refused = false, false }

// failed applies a failed call or refresh of the given kind.
func (e *entry) failed(kind guidance.Kind, now time.Time) {
	switch kind {
	case guidance.KindUnavailable:
		e.unreachable, e.refused = true, false
		e.transientAt = now
	case guidance.KindTimeout:
		e.transientAt = now
	case guidance.KindUnauthorized:
		e.refused, e.unreachable = true, false
		e.refusals++
	case guidance.KindTooLarge, guidance.KindRejected, guidance.KindToolError:
		e.answered()
	case guidance.KindRefused:
		// Turned away before it reached the upstream: nothing was learned about it.
	}
}

// Snapshot returns every upstream's health, ordered by name.
func (r *Record) Snapshot() []Upstream {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	names := make([]string, 0, len(r.upstreams))
	for name := range r.upstreams {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Upstream, 0, len(names))
	for _, name := range names {
		e := r.upstreams[name]
		e.settle(now, r.window)
		out = append(out, e.report(name, now))
	}
	return out
}

// Upstream returns one upstream's health, and false when the record has none by that name.
func (r *Record) Upstream(name string) (Upstream, bool) {
	if r == nil {
		return Upstream{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.upstreams[name]
	if !ok {
		return Upstream{}, false
	}
	now := r.now()
	e.settle(now, r.window)
	return e.report(name, now), true
}

// Worst returns the upstream that is doing worst among the named ones, or among all of them when
// names is nil; of equal states it returns the first by name. It reports false when none of the
// names is known.
func (r *Record) Worst(names []string) (Upstream, bool) {
	var worst Upstream
	found := false
	for _, u := range r.Snapshot() {
		if names != nil && !slices.Contains(names, u.Name) {
			continue
		}
		if !found || u.State.rank() > worst.State.rank() {
			worst, found = u, true
		}
	}
	return worst, found
}
