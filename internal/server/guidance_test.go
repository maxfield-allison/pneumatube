package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// Every error in a reply says whether the same request is worth repeating, and an upstream call
// that failed adds how it failed.

func TestExecuteErrorsSayWhetherToRetryAndHowTheUpstreamCallFailed(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, callTimeout: 300 * time.Millisecond})
	session := h.connect(t, "")

	scriptError := execute(t, session, `throw new Error("my own mistake");`)
	toolError := execute(t, session, `return await always_fails({});`)
	timedOut := execute(t, session, `return await slow_tool({ms: 60000});`)
	h.gateway.Stop()
	down := execute(t, session, `return await echo({text: "x"});`)

	tests := []struct {
		name      string
		got       reply
		wantRetry string
		wantKind  string
	}{
		{"a script error", scriptError, "no", ""},
		{"a tool that reports an error", toolError, "no", "tool_error"},
		{"an upstream call that outlasts its deadline", timedOut, "later", "timeout"},
		{"an upstream that is down", down, "later", "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failureMessage(t, tt.got)
			if tt.got.Error.Retry != tt.wantRetry || tt.got.Error.Kind != tt.wantKind || tt.got.Error.RetryAfterMS != 0 {
				t.Errorf("error = %+v, want retry %q, kind %q and no retry_after_ms", tt.got.Error, tt.wantRetry, tt.wantKind)
			}
		})
	}
}

func TestExecuteBusyErrorTellsHowLongToWait(t *testing.T) {
	started := make(chan struct{}, 4)
	h := start(t, setup{withDeno: true, maxConcurrent: 1, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	session := h.connect(t, "")
	slow := executeInBackground(session, `await slow_tool({ms: 1500}); return "slow done";`)
	within(t, waitTimeout, "the slow script to start", started)

	busy := execute(t, session, `return 1;`)
	within(t, waitTimeout, "the slow script's reply", slow)

	failureMessage(t, busy)
	if busy.Error.Type != "busy" || busy.Error.Retry != "later" || busy.Error.RetryAfterMS != 2000 || busy.Error.Kind != "" {
		t.Fatalf("error = %+v, want busy, retry later, retry_after_ms 2000 and no kind", busy.Error)
	}
}

func TestScriptCatchesACallErrorAndReadsItsKindAndRetryAnswer(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true})
	session := h.connect(t, "")
	h.gateway.Stop()

	got := execute(t, session, `try { await echo({text: "x"}); } catch (e) { return [e.kind, e.retry, e.retryAfterMs === undefined, e.message]; }`)

	want := `["unavailable","later",true,"echo: the upstream is unavailable"]`
	if !got.OK || string(got.Result) != want {
		t.Fatalf("ok=%v result=%s error=%+v, want %s", got.OK, got.Result, got.Error, want)
	}
}

func TestExecuteToolTextTellsTheModelHowToReadACallError(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tool := range tools.Tools {
		if tool.Name != "execute" {
			continue
		}
		if !strings.Contains(tool.Description, "retry") || !strings.Contains(tool.Description, ".kind") {
			t.Fatalf("execute description = %q, want it to name the retry and kind fields of a call error", tool.Description)
		}
		return
	}
	t.Fatal("no execute tool listed")
}

// The reply and log count the initial attempt and connection-failure retries. Writes do not
// retry after a connection failure.

func TestAReadThatLostItsConnectionIsRepeatedAndTheReplyAndLogSayTwoAttempts(t *testing.T) {
	h := start(t, setup{withDeno: true, dropToolCalls: 1, readRetries: 1, retryBackoff: 10 * time.Millisecond})
	session := h.connect(t, "")

	got := execute(t, session, `return await echo({text: "x"});`)

	if !got.OK || string(got.Result) != `"echo: x"` || len(got.Calls) != 1 || got.Calls[0].Attempts != 2 {
		t.Fatalf("ok=%v result=%s calls=%+v, want the repeat to answer and the call row to say 2 attempts", got.OK, got.Result, got.Calls)
	}
	rows := h.logs.linesWithMsg(t, "call")
	if len(rows) != 1 || rows[0]["attempts"] != float64(2) {
		t.Errorf("call log rows = %v, want one row with attempts 2", rows)
	}
}

func TestACallSentOnceHasNoAttemptsInTheReplyAndOneInTheLog(t *testing.T) {
	h := start(t, setup{withDeno: true, readRetries: 1})
	session := h.connect(t, "")

	got := execute(t, session, `return await echo({text: "x"});`)

	if !got.OK || len(got.Calls) != 1 || got.Calls[0].Attempts != 0 {
		t.Fatalf("ok=%v calls=%+v, want a call row with no attempts field, as before", got.OK, got.Calls)
	}
	if rows := h.logs.linesWithMsg(t, "call"); len(rows) != 1 || rows[0]["attempts"] != float64(1) {
		t.Errorf("call log rows = %v, want one row with attempts 1", rows)
	}
}

func TestAWriteThatLostItsConnectionIsNotRepeated(t *testing.T) {
	h := start(t, setup{withDeno: true, dropToolCalls: 1, readRetries: 3, retryBackoff: 10 * time.Millisecond,
		policy: policy.Config{AllowWrites: []string{"create_item"}}})
	session := h.connect(t, "")

	got := execute(t, session, `return await create_item({title: "x"});`)

	failureMessage(t, got)
	if got.Error.Kind != "unavailable" || got.Error.Retry != "later" || len(got.Calls) != 1 || got.Calls[0].Attempts != 0 {
		t.Fatalf("error = %+v calls = %+v, want an unavailable failure after one attempt", got.Error, got.Calls)
	}
}

func TestAReadWhoseRepeatAlsoFailsReportsTheErrorAndTwoAttempts(t *testing.T) {
	h := start(t, setup{withDeno: true, dropToolCalls: 2, readRetries: 1, retryBackoff: 10 * time.Millisecond})
	session := h.connect(t, "")

	got := execute(t, session, `return await echo({text: "x"});`)

	failureMessage(t, got)
	if got.Error.Kind != "unavailable" || got.Error.Retry != "later" || len(got.Calls) != 1 || got.Calls[0].Attempts != 2 {
		t.Fatalf("error = %+v calls = %+v, want an unavailable failure and a call row with 2 attempts", got.Error, got.Calls)
	}
}

func TestWithRetriesOffAReadThatLostItsConnectionFailsAsItDidBefore(t *testing.T) {
	h := start(t, setup{withDeno: true, dropToolCalls: 1})
	session := h.connect(t, "")

	got := execute(t, session, `return await echo({text: "x"});`)

	failureMessage(t, got)
	if got.Error.Kind != "unavailable" || len(got.Calls) != 1 || got.Calls[0].Attempts != 0 {
		t.Fatalf("error = %+v calls = %+v, want one failed attempt", got.Error, got.Calls)
	}
}
