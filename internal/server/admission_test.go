package server

import (
	"context"
	"testing"
	"time"
)

// queueTimeout bounds every wait in these tests, so that a bug fails them instead of hanging.
const queueTimeout = 10 * time.Second

// longWait is a queue_wait no test waits out.
const longWait = time.Minute

// waitUntil polls until cond holds, and fails the test after queueTimeout.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(queueTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// queuedAcquire calls acquire in a goroutine and returns its result, once the call is in the queue.
func queuedAcquire(ctx context.Context, t *testing.T, a *admission, st *slotState) <-chan slotGrant {
	t.Helper()
	before := a.queueLen(st)
	out := make(chan slotGrant, 1)
	go func() { out <- a.acquire(ctx, st) }()
	waitUntil(t, "the call to join the queue", func() bool { return a.queueLen(st) == before+1 })
	return out
}

func grantWithin(t *testing.T, ch <-chan slotGrant) slotGrant {
	t.Helper()
	select {
	case g := <-ch:
		return g
	case <-time.After(queueTimeout):
		t.Fatal("timed out waiting for a slot decision")
		return slotGrant{}
	}
}

func TestAdmissionGivesFreedSlotsToQueuedScriptsInArrivalOrder(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: longWait, maxQueued: 8}
	held := a.acquire(context.Background(), st)
	if held.release == nil {
		t.Fatalf("first acquire = %+v, want a slot", held)
	}
	const waiters = 4
	results := make([]<-chan slotGrant, waiters)
	for i := range results {
		results[i] = queuedAcquire(context.Background(), t, a, st)
	}

	for i := range results {
		held.release()
		got := grantWithin(t, results[i])
		if got.release == nil || !got.queued {
			t.Fatalf("waiter %d = %+v, want a granted slot after queueing", i, got)
		}
		for j := i + 1; j < waiters; j++ {
			select {
			case early := <-results[j]:
				t.Fatalf("waiter %d was decided (%+v) before waiter %d", j, early, i)
			default:
			}
		}
		held = got
	}
	held.release()
	if a.running != 0 || st.running != 0 || st.queued != 0 {
		t.Errorf("running=%d profile running=%d queued=%d, want all zero after every script finished", a.running, st.running, st.queued)
	}
}

func TestAdmissionRefusesAWaiterAsTimedOutAfterItsQueueWait(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: 40 * time.Millisecond, maxQueued: 2}
	held := a.acquire(context.Background(), st)
	defer held.release()

	got := grantWithin(t, queuedAcquire(context.Background(), t, a, st))

	if got.refusal == nil || got.refusal.kind != refusedTimeout || got.refusal.slots != 1 || got.refusal.wait != 40*time.Millisecond {
		t.Fatalf("grant = %+v refusal = %+v, want a timeout refusal naming 1 slot and a 40ms wait", got, got.refusal)
	}
	if got.waited < 40*time.Millisecond {
		t.Errorf("waited %s, want at least the 40ms queue_wait", got.waited)
	}
	if st.queued != 0 {
		t.Errorf("%d scripts still queued, want 0 after the wait ended", st.queued)
	}
}

func TestAdmissionRefusesAtOnceWhenTheQueueIsFull(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: longWait, maxQueued: 2}
	held := a.acquire(context.Background(), st)
	defer held.release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	queuedAcquire(ctx, t, a, st)
	queuedAcquire(ctx, t, a, st)

	got := a.acquire(context.Background(), st) // returns at once, or this test hangs

	if got.refusal == nil || got.refusal.kind != refusedQueueFull || got.refusal.queueLimit != 2 || got.queued || got.waited != 0 {
		t.Fatalf("grant = %+v refusal = %+v, want an immediate queue-full refusal naming a limit of 2", got, got.refusal)
	}
	if st.queued != 2 {
		t.Errorf("%d scripts queued, want the 2 that were already waiting", st.queued)
	}
}

func TestAdmissionFreesTheQueuePlaceOfAWaiterThatIsCanceledAndNeverGrantsItASlot(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: longWait, maxQueued: 1}
	held := a.acquire(context.Background(), st)
	ctx, cancel := context.WithCancel(context.Background())
	canceledWaiter := queuedAcquire(ctx, t, a, st)

	cancel()
	got := grantWithin(t, canceledWaiter)

	if got.refusal == nil || got.refusal.kind != refusedCanceled || got.release != nil {
		t.Fatalf("grant = %+v, want a canceled refusal and no slot", got)
	}
	if st.queued != 0 {
		t.Fatalf("%d scripts queued, want the canceled waiter's place freed", st.queued)
	}
	next := queuedAcquire(context.Background(), t, a, st) // the freed place is usable
	held.release()
	granted := grantWithin(t, next)
	if granted.release == nil {
		t.Fatalf("the next waiter = %+v, want the freed slot", granted)
	}
	if a.running != 1 {
		t.Errorf("%d slots held, want 1: the canceled waiter must not hold one", a.running)
	}
	granted.release()
}

func TestAdmissionDoesNotQueueWhenQueueWaitOrMaxQueuedIsZero(t *testing.T) {
	tests := []struct {
		name string
		st   slotState
	}{
		{"zero queue_wait", slotState{queueWait: 0, maxQueued: 16}},
		{"zero max_queued_scripts", slotState{queueWait: longWait, maxQueued: 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newAdmission(1)
			st := tt.st
			held := a.acquire(context.Background(), &st)
			defer held.release()

			got := a.acquire(context.Background(), &st)

			if got.refusal == nil || got.refusal.kind != refusedBusy || got.queued || st.queued != 0 {
				t.Fatalf("grant = %+v refusal = %+v, want an immediate busy refusal that never queued", got, got.refusal)
			}
		})
	}
}

func TestAdmissionReleasesEveryWaiterAtShutdownAndGrantsNothingAfterIt(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: longWait, maxQueued: 4}
	held := a.acquire(context.Background(), st)
	first := queuedAcquire(context.Background(), t, a, st)
	second := queuedAcquire(context.Background(), t, a, st)

	a.close()

	for i, ch := range []<-chan slotGrant{first, second} {
		if got := grantWithin(t, ch); got.refusal == nil || got.refusal.kind != refusedShutdown || got.release != nil {
			t.Errorf("waiter %d = %+v, want a shutdown refusal", i, got)
		}
	}
	held.release()
	if got := a.acquire(context.Background(), st); got.refusal == nil || got.refusal.kind != refusedShutdown {
		t.Errorf("acquire after close = %+v, want a shutdown refusal even with a free slot", got)
	}
	if st.queued != 0 || a.running != 0 {
		t.Errorf("queued=%d running=%d, want both zero", st.queued, a.running)
	}
}

func TestAdmissionLetsAScriptBehindAProfileCapWaitWithoutBlockingOtherProfiles(t *testing.T) {
	a := newAdmission(2)
	capped := &slotState{limit: 1, queueWait: longWait, maxQueued: 4}
	other := &slotState{queueWait: longWait, maxQueued: 4}
	cappedRunning := a.acquire(context.Background(), capped)
	otherRunning := a.acquire(context.Background(), other)
	cappedWaiter := queuedAcquire(context.Background(), t, a, capped)
	otherWaiter := queuedAcquire(context.Background(), t, a, other)

	otherRunning.release()
	otherGranted := grantWithin(t, otherWaiter)

	if otherGranted.release == nil {
		t.Fatalf("the other profile's waiter = %+v, want the freed slot", otherGranted)
	}
	select {
	case got := <-cappedWaiter:
		t.Fatalf("the capped profile's waiter was decided (%+v) while its profile was at its cap", got)
	default:
	}
	cappedRunning.release()
	if got := grantWithin(t, cappedWaiter); got.release == nil {
		t.Fatalf("the capped profile's waiter = %+v, want a slot once its profile had room", got)
	}
}

func TestAdmissionNamesTheProfileCapWhenThatIsTheLimitThatIsFull(t *testing.T) {
	a := newAdmission(3)
	st := &slotState{limit: 1, queueWait: 20 * time.Millisecond, maxQueued: 1}
	held := a.acquire(context.Background(), st)
	defer held.release()

	got := grantWithin(t, queuedAcquire(context.Background(), t, a, st))

	if got.refusal == nil || !got.refusal.profileCap || got.refusal.slots != 1 {
		t.Fatalf("refusal = %+v, want the profile's cap of 1 named, not the pool of 3", got.refusal)
	}
}

func TestTryAcquireTakesAFreeSlotAndNeverWaits(t *testing.T) {
	a := newAdmission(1)
	st := &slotState{queueWait: longWait, maxQueued: 4}

	first := a.tryAcquire(st)
	second := a.tryAcquire(st)

	if first == nil || second != nil {
		t.Fatalf("first = %v, second = %v, want a slot and then none", first != nil, second != nil)
	}
	first()
	first() // releasing twice must not free a second slot
	if a.running != 0 {
		t.Errorf("%d slots held after the release, want 0", a.running)
	}
}
