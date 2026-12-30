package runner_test

import (
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestDenoStopsAtTheRefusedCallBudget(t *testing.T) {
	fx := newFixture(map[string]string{"work": "1"})
	res := execute(t, newSupervisor(t), fx, `
await work({});
await Promise.allSettled(Array.from({length: 1001}, () => work({})));
return "all replies received";
`, runner.Limits{MaxCalls: 1, WallTime: 2 * time.Second})

	wantError(t, res, "limit_exceeded")
	if got := len(res.Calls) + res.OmittedCalls; got != 1001 {
		t.Errorf("accounted for %d calls, want 1 admitted and 1000 refused", got)
	}
	if !strings.Contains(res.Error.Message, "1000 refused calls") ||
		!strings.Contains(res.Error.Message, "limit of 1 function calls") {
		t.Errorf("limit message = %q", res.Error.Message)
	}
}

func TestMontyStillReceivesRefusedCallReplies(t *testing.T) {
	fx := newFixture(map[string]string{"work": "1"})
	res := executePython(t, newPythonSupervisor(t), fx, `
await work()
replies = []
for i in range(3):
    try:
        await work()
    except RuntimeError as e:
        replies.append(str(e))
len(replies)
`, runner.Limits{MaxCalls: 1, WallTime: 2 * time.Second})

	wantOK(t, res, "3")
	if got := len(fx.calledNames()); got != 1 {
		t.Errorf("invoked %d handlers, want 1", got)
	}
}

func TestAScriptThatReadsNoAnswersHoldsOnlyItsParallelCalls(t *testing.T) {
	// Each result is far larger than a pipe holds, so its write waits for the busy script.
	fx := newFixture(map[string]string{"work": `"` + strings.Repeat("x", 4<<20-2) + `"`})
	res := execute(t, newSupervisor(t), fx, `
for (let i = 0; i < 20; i++) work({});
await new Promise((resolve) => setTimeout(resolve, 5));
while (true) {}
`, runner.Limits{MaxCalls: 20, MaxParallelCalls: 2, WallTime: time.Second})

	wantError(t, res, "timeout")
	// The engine reads some answers before the script is busy, so the exact number varies.
	if got := len(fx.calledNames()); got >= 20 {
		t.Errorf("ran %d of 20 calls while the script read no answers, want most of them held back", got)
	}
}
