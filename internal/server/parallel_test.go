package server_test

import (
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	// parallelDelay is how long each call in the parallel tests takes at the upstream.
	parallelDelay = 300 * time.Millisecond
	// parallelCallTimeout is shorter than three rounds of parallelDelay and longer than one, so a
	// call charged for its wait in a two-wide line would time out and one charged for its own
	// time alone would not.
	parallelCallTimeout = 800 * time.Millisecond
)

func TestCallsBeyondTheParallelLimitWaitAndTheWaitIsNotChargedToTheCallTimeout(t *testing.T) {
	h := start(t, setup{
		withDeno: true, callTimeout: parallelCallTimeout,
		limits: runner.Limits{CallTimeout: parallelCallTimeout, MaxParallelCalls: 2},
	})
	session := h.connect(t, "")

	got := execute(t, session, `const one = () => slow_tool({ms: 300});
const answers = await Promise.all([one(), one(), one(), one(), one(), one()]);
return answers.length;`)

	if !got.OK || string(got.Result) != "6" || len(got.Calls) != 6 {
		t.Fatalf("ok=%v result=%s error=%+v calls=%d, want all six calls to answer", got.OK, got.Result, got.Error, len(got.Calls))
	}
	if peak := h.fake.PeakToolCalls(); peak != 2 {
		t.Errorf("the upstream saw %d calls at once, want exactly 2", peak)
	}
	var slowest float64
	for _, c := range got.Calls {
		if c.Outcome != "ok" {
			t.Errorf("call %+v, want every outcome ok", c)
		}
		slowest = max(slowest, c.DurationMS)
	}
	// The fifth and sixth calls cannot start before two earlier rounds are over, and the duration
	// reported to the script includes that wait.
	if want := float64(3 * parallelDelay.Milliseconds()); slowest < want-10 {
		t.Errorf("slowest call took %.0f ms, want at least %.0f ms including its wait", slowest, want)
	}
}

func TestACallSlowerThanTheCallTimeoutStillTimesOutUnderTheParallelLimit(t *testing.T) {
	h := start(t, setup{
		withDeno: true,
		limits:   runner.Limits{CallTimeout: parallelDelay, MaxParallelCalls: 1},
	})
	session := h.connect(t, "")

	got := execute(t, session, `const one = () => slow_tool({ms: 20000}).then(() => "answered", (e) => e.message);
return await Promise.all([one(), one()]);`)

	if !got.OK || string(got.Result) != `["slow_tool timed out after 300ms","slow_tool timed out after 300ms"]` {
		t.Fatalf("ok=%v result=%s error=%+v, want both calls to time out on their own clocks", got.OK, got.Result, got.Error)
	}
	if len(got.Calls) != 2 || got.Calls[0].Outcome != "timeout" || got.Calls[1].Outcome != "timeout" {
		t.Fatalf("calls = %+v, want two timeouts", got.Calls)
	}
	// The upstream is not asked how many calls it still holds: a call that timed out frees its
	// slot when Pneumatube gives up on it, and the upstream may take a moment longer to notice.
}

func TestAScriptWhoseWallTimeEndsWhileCallsWaitEndsAsATimeout(t *testing.T) {
	const wall = time.Second
	h := start(t, setup{withDeno: true, limits: runner.Limits{WallTime: wall, MaxParallelCalls: 1}})
	session := h.connect(t, "")
	began := time.Now()

	got := execute(t, session, `const one = () => slow_tool({ms: 20000});
return await Promise.all([one(), one(), one(), one()]);`)

	if got.OK || got.Error == nil || got.Error.Type != "timeout" {
		t.Fatalf("ok=%v error=%+v, want a timeout", got.OK, got.Error)
	}
	if took := time.Since(began); took > wall+5*time.Second {
		t.Errorf("the script ended after %s, want it to end soon after the %s wall limit", took, wall)
	}
	if len(got.Calls) != 4 {
		t.Fatalf("calls = %+v, want all four listed", got.Calls)
	}
	for _, c := range got.Calls {
		if c.Outcome != "interrupted" {
			t.Errorf("call %+v, want every call interrupted, as one in flight is today", c)
		}
	}
	if peak := h.fake.PeakToolCalls(); peak != 1 {
		t.Errorf("the upstream saw %d calls at once, want only the one that held the slot", peak)
	}
}
