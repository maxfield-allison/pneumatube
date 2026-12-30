package server

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/health"
)

// admission hands out the script slots. There is one pool, whose size is the process-wide
// limit, and each profile may have a lower cap inside it. A script that finds no slot free may wait
// in a queue for one: oldest first, and bounded in how long and how many, per profile.
//
// One lock guards the pool, every profile's counters and the queue, because a grant has to see the
// pool and the profile together. Nothing slow runs under it: the waiting happens outside.
//
// The queue is first come, first served among the scripts that can run. A script held back by its
// own profile's cap does not hold up a script of another profile behind it, but it never falls
// behind a later script of its own profile.
type admission struct {
	mu      sync.Mutex
	size    int
	running int
	// waiting holds the queued scripts, oldest first.
	waiting []*waiter
	// closed is set at shutdown: nothing is granted or queued after it.
	closed bool
}

// slotState is one profile's side of the admission. Its settings never change after the server is
// built; running and queued are guarded by the admission's lock.
type slotState struct {
	// limit is the profile's own cap on running scripts, or zero when only the pool limits it.
	limit int
	// queueWait is how long a script of the profile may wait for a slot. Zero or less, or no
	// maxQueued, means it does not wait.
	queueWait time.Duration
	// maxQueued is how many scripts of the profile may wait at once.
	maxQueued int

	running int
	queued  int
}

// canQueue reports whether the profile's scripts may wait for a slot at all.
func (st *slotState) canQueue() bool { return st.queueWait > 0 && st.maxQueued > 0 }

// waiter is one queued script.
type waiter struct {
	state *slotState
	// ready is closed once the waiter has an outcome: granted slots, or a release at shutdown.
	ready chan struct{}
	// granted is set under the admission's lock, before ready is closed.
	granted bool
}

// refusalKind says why a script got no slot.
type refusalKind int

const (
	// refusedBusy: every slot was taken, and the profile does not queue.
	refusedBusy refusalKind = iota + 1
	// refusedQueueFull: every slot was taken and the profile's queue was full.
	refusedQueueFull
	// refusedTimeout: the script waited its queue_wait and no slot came free.
	refusedTimeout
	// refusedCanceled: the script stopped waiting because its caller went away.
	refusedCanceled
	// refusedShutdown: the server stopped while the script waited, or before it asked.
	refusedShutdown
)

// slotRefusal describes a refusal, with the numbers its message needs.
type slotRefusal struct {
	kind refusalKind
	// profileCap is true when the profile's own cap was the full limit and not the pool.
	profileCap bool
	// slots is the size of the limit that was full.
	slots int
	// queueLimit is the profile's max_queued_scripts, and wait its queue_wait.
	queueLimit int
	wait       time.Duration
}

// slotGrant is what acquire returns: a held slot, or the reason there is none.
type slotGrant struct {
	// release gives the slot back; it is safe to call more than once. Nil when refused.
	release func()
	// queued is true when the script entered the queue, and waited how long it stayed in it.
	queued  bool
	waited  time.Duration
	refusal *slotRefusal
}

func newAdmission(size int) *admission { return &admission{size: size} }

// canRun reports whether a slot is free in the pool and in the profile. The caller holds the lock.
func (a *admission) canRun(st *slotState) bool {
	return a.running < a.size && (st.limit == 0 || st.running < st.limit)
}

func (a *admission) take(st *slotState) {
	a.running++
	st.running++
}

// acquire takes a slot for one script of the profile, waiting in the queue when the profile
// allows it. It returns when the script holds a slot, the wait ran out, ctx ended or the server
// stopped. ctx must also end when the caller goes away, so that a waiter leaves the queue.
func (a *admission) acquire(ctx context.Context, st *slotState) slotGrant {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return slotGrant{refusal: &slotRefusal{kind: refusedShutdown}}
	}
	if a.canRun(st) {
		a.take(st)
		a.mu.Unlock()
		return slotGrant{release: a.releaser(st)}
	}
	switch {
	case !st.canQueue():
		refusal := a.refusal(st, refusedBusy)
		a.mu.Unlock()
		return slotGrant{refusal: refusal}
	case st.queued >= st.maxQueued:
		refusal := a.refusal(st, refusedQueueFull)
		a.mu.Unlock()
		return slotGrant{refusal: refusal}
	}
	w := &waiter{state: st, ready: make(chan struct{})}
	a.waiting = append(a.waiting, w)
	st.queued++
	a.mu.Unlock()
	return a.wait(ctx, w)
}

// tryAcquire takes a slot when one is free and never waits. It returns nil when none is.
func (a *admission) tryAcquire(st *slotState) (release func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || !a.canRun(st) {
		return nil
	}
	a.take(st)
	return a.releaser(st)
}

// wait blocks a queued script until it is granted, its wait ends, ctx ends or the server stops.
func (a *admission) wait(ctx context.Context, w *waiter) slotGrant {
	began := time.Now()
	timer := time.NewTimer(w.state.queueWait)
	defer timer.Stop()
	ended := refusedTimeout
	select {
	case <-w.ready:
	case <-timer.C:
	case <-ctx.Done():
		ended = refusedCanceled
	}
	waited := time.Since(began)

	a.mu.Lock()
	defer a.mu.Unlock()
	select {
	case <-w.ready:
		// The outcome arrived while this goroutine was choosing: it stands, unless the caller is
		// gone, in which case a granted slot goes back to the next script in line.
		switch {
		case !w.granted:
			return slotGrant{queued: true, waited: waited, refusal: &slotRefusal{kind: refusedShutdown}}
		case ctx.Err() != nil:
			a.give(w.state)
			return slotGrant{queued: true, waited: waited, refusal: &slotRefusal{kind: refusedCanceled}}
		}
		return slotGrant{release: a.releaser(w.state), queued: true, waited: waited}
	default:
	}
	if i := slices.Index(a.waiting, w); i >= 0 {
		a.waiting = slices.Delete(a.waiting, i, i+1)
		w.state.queued--
	}
	refusal := a.refusal(w.state, ended)
	return slotGrant{queued: true, waited: waited, refusal: refusal}
}

// refusal describes the limit that is full for the profile, as it stands. The caller holds the lock.
func (a *admission) refusal(st *slotState, kind refusalKind) *slotRefusal {
	r := &slotRefusal{kind: kind, slots: a.size, queueLimit: st.maxQueued, wait: st.queueWait}
	if st.limit > 0 && st.running >= st.limit {
		r.profileCap, r.slots = true, st.limit
	}
	return r
}

// releaser returns the function that gives one granted slot back, once.
func (a *admission) releaser(st *slotState) func() {
	return sync.OnceFunc(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.give(st)
	})
}

// give returns a slot to the pool and the profile, then offers it to the queue. The caller holds
// the lock.
func (a *admission) give(st *slotState) {
	a.running--
	st.running--
	a.grantWaiting()
}

// grantWaiting hands free slots to the oldest waiters that can use them. The caller holds the lock.
func (a *admission) grantWaiting() {
	kept := a.waiting[:0]
	for _, w := range a.waiting {
		if a.canRun(w.state) {
			a.take(w.state)
			w.state.queued--
			w.granted = true
			close(w.ready)
			continue
		}
		kept = append(kept, w)
	}
	clear(a.waiting[len(kept):])
	a.waiting = kept
}

// close ends the queue: every waiter is released without a slot, and nothing is granted or queued
// from now on. Slots already held stay held until their scripts give them back.
func (a *admission) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for _, w := range a.waiting {
		w.state.queued--
		close(w.ready)
	}
	clear(a.waiting)
	a.waiting = nil
}

// usage reports the slots in use and the scripts waiting, for the pool and for each profile's
// state, all read under one lock so that the numbers belong together. A profile with no cap of its
// own has the pool's limit.
func (a *admission) usage(states []*slotState) (pool health.Slots, each []health.Slots) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pool = health.Slots{InUse: a.running, Limit: a.size, Waiting: len(a.waiting)}
	each = make([]health.Slots, len(states))
	for i, st := range states {
		each[i] = health.Slots{InUse: st.running, Limit: st.limit, Waiting: st.queued}
		if st.limit == 0 {
			each[i].Limit = a.size
		}
	}
	return pool, each
}

// queueLen returns how many scripts of the profile are waiting.
func (a *admission) queueLen(st *slotState) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return st.queued
}
