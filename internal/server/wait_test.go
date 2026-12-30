package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// An error whose cause is an upstream that is down or slow tells the model how long to wait, says
// in one hint how to wait, and leaves out the stub and failing line that only a changed script
// could use. The cases here run through the real runners and the fake upstream.

const defaultWait = 5 * time.Second

// idiomOf returns the code the hint offers for waiting inside a script, the text in its last pair
// of parentheses, or "" when it offers none.
func idiomOf(hint string) string {
	m := regexp.MustCompile(`wait in the script \((.+)\), then call again`).FindStringSubmatch(hint)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestAnErrorFromAnUpstreamThatIsDownOrSlowCarriesTheWaitAndAHintForTheScriptsLanguage(t *testing.T) {
	h := start(t, setup{withDeno: true, withPython: true, gated: true, callTimeout: 300 * time.Millisecond, retryAfter: defaultWait})
	ctx := context.Background()
	const (
		tsDown  = `return await echo({text: "x"});`
		pyDown  = `await echo(text="x")`
		tsSlow  = `return await slow_tool({ms: 60000});`
		pySlow  = `await slow_tool(ms=60000)`
		downMsg = "echo could not be reached; wait 5000 ms, then run the script again, or catch the error and wait in the script ("
		slowMsg = "slow_tool did not answer in time; wait 5000 ms, then run the script again, or catch the error and wait in the script ("
		tsWait  = "await new Promise(r => setTimeout(r, 5000))"
		pyWait  = "import asyncio; await asyncio.sleep(5)"
		tail    = "), then call again."
		narrow  = " If it keeps timing out, narrow its arguments."
	)
	slow := map[string]server.ExecuteReply{
		"typescript": h.srv.RunScript(ctx, "typescript", tsSlow),
		"javascript": h.srv.RunScript(ctx, "javascript", tsSlow),
		"python":     h.srv.RunScript(ctx, "python", pySlow),
	}
	h.gateway.Stop()
	down := map[string]server.ExecuteReply{
		"typescript": h.srv.RunScript(ctx, "typescript", tsDown),
		"javascript": h.srv.RunScript(ctx, "javascript", tsDown),
		"python":     h.srv.RunScript(ctx, "python", pyDown),
	}
	idioms := map[string]string{"typescript": tsWait, "javascript": tsWait, "python": pyWait}

	for language, idiom := range idioms {
		t.Run(language, func(t *testing.T) {
			wantSlow, wantDown := slowMsg+idiom+tail+narrow, downMsg+idiom+tail
			if got := slow[language].Error; got == nil || got.Kind != "timeout" || got.Retry != "later" || got.RetryAfterMS != 5000 || got.Hint != wantSlow {
				t.Errorf("a call that timed out: error = %+v, want kind timeout, retry later, retry_after_ms 5000 and hint %q", got, wantSlow)
			}
			if got := down[language].Error; got == nil || got.Kind != "unavailable" || got.Retry != "later" || got.RetryAfterMS != 5000 || got.Hint != wantDown {
				t.Errorf("an upstream that is down: error = %+v, want kind unavailable, retry later, retry_after_ms 5000 and hint %q", got, wantDown)
			}
		})
	}
}

func TestRetryHintChecksWhetherTheScriptAttemptedAWrite(t *testing.T) {
	h := start(t, setup{withDeno: true, callTimeout: 400 * time.Millisecond, retryAfter: defaultWait,
		policy: policy.Config{AllowWrites: []string{"create_item"}}})
	const slow = `return await slow_tool({ms: 60000});`
	const readHint = "slow_tool did not answer in time; wait 5000 ms, then run the script again, or catch the error and wait in the script (await new Promise(r => setTimeout(r, 5000))), then call again. If it keeps timing out, narrow its arguments."
	const writeHint = "slow_tool did not answer in time. Wait 5000 ms. Check which changes already took effect before repeating any call."
	for _, tt := range []struct{ name, code, hint string }{
		{"no write", slow, readHint},
		{"completed write", `await create_item({title: "example"}); ` + slow, writeHint},
		{"refused write", `try { await create_item({title: "x".repeat(2 ** 20)}); } catch {} ` + slow, writeHint},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := h.srv.RunScript(t.Context(), "typescript", tt.code)
			if got.Error == nil || got.Error.Kind != "timeout" || got.Error.RetryAfterMS != 5000 || got.Error.Hint != tt.hint {
				t.Fatalf("error = %+v, want timeout with hint %q", got.Error, tt.hint)
			}
		})
	}
}

func TestRetryHintAfterALostWriteResponse(t *testing.T) {
	h := start(t, setup{withDeno: true, dropToolCalls: 1, retryAfter: defaultWait,
		policy: policy.Config{AllowWrites: []string{"create_item"}}})

	got := h.srv.RunScript(t.Context(), "typescript", `return await create_item({title: "example"});`)

	const want = "create_item could not be reached. Wait 5000 ms. Check which changes already took effect before repeating any call."
	if got.Error == nil || got.Error.Kind != "unavailable" || got.Error.RetryAfterMS != 5000 || got.Error.Hint != want {
		t.Fatalf("error = %+v, want unavailable with hint %q", got.Error, want)
	}
}

func TestRetryHintWhenTheRunnerDisconnectsAfterAWrite(t *testing.T) {
	h := start(t, setup{withDeno: true, retryAfter: defaultWait, policy: policy.Config{AllowWrites: []string{"create_item"}},
		wrapExecutor: func(server.Executor) server.Executor {
			return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
				if _, err := req.Handler(ctx, 1, "create_item", json.RawMessage(`{"title":"example"}`)); err != nil {
					t.Errorf("fake write failed: %v", err)
				}
				return runner.Result{}, errors.New("runner disconnected")
			})
		}})

	got := h.srv.RunScript(t.Context(), "typescript", `return await create_item({title: "example"});`)

	const want = "Check which changes already took effect before repeating any call."
	if got.Error == nil || got.Error.Type != "unavailable" || got.Error.RetryAfterMS != 5000 || got.Error.Hint != want {
		t.Fatalf("error = %+v, want unavailable with hint %q", got.Error, want)
	}
}

func TestTheWaitTheHintOffersRunsInTheLanguageItIsOfferedFor(t *testing.T) {
	h := start(t, setup{withDeno: true, withPython: true, gated: true, retryAfter: 200 * time.Millisecond})
	ctx := context.Background()
	h.gateway.Stop()
	tests := []struct {
		language, failing, waiting string
	}{
		{"typescript", `return await echo({text: "x"});`, "%s;\nreturn 'waited';"},
		{"javascript", `return await echo({text: "x"});`, "%s;\nreturn 'waited';"},
		{"python", `await echo(text="x")`, "%s\n'waited'"},
	}
	for _, tt := range tests {
		t.Run(tt.language, func(t *testing.T) {
			failed := h.srv.RunScript(ctx, tt.language, tt.failing)
			if failed.Error == nil || idiomOf(failed.Error.Hint) == "" {
				t.Fatalf("error = %+v, want a hint that offers a wait inside the script", failed.Error)
			}

			waited := h.srv.RunScript(ctx, tt.language, strings.Replace(tt.waiting, "%s", idiomOf(failed.Error.Hint), 1))

			if !waited.OK || string(waited.Result) != `"waited"` {
				t.Fatalf("ok=%v result=%s error=%+v, want the hint's wait to run", waited.OK, waited.Result, waited.Error)
			}
		})
	}
}

func TestAScriptThatWaitsTheTimeItWasToldAndCallsAgainGetsThroughAnUpstreamThatCameBack(t *testing.T) {
	const wait = 600 * time.Millisecond
	tests := []struct{ language, code string }{
		{"typescript", `try { return await echo({text: "x"}); } catch (e) { await new Promise(r => setTimeout(r, e.retryAfterMs)); return await echo({text: "again"}); }`},
		{"python", "import asyncio\ntry:\n    out = await echo(text='x')\nexcept RuntimeError as e:\n    await asyncio.sleep(call_error_info(e)['retry_after_ms'] / 1000)\n    out = await echo(text='again')\nout"},
	}
	for _, tt := range tests {
		t.Run(tt.language, func(t *testing.T) {
			var gateway atomic.Pointer[fakemcp.Gateway]
			caller := &restartingCaller{gateway: &gateway, downAt: 1} // the first call meets a stopped upstream
			h := start(t, setup{withDeno: true, withPython: true, gated: true, retryAfter: wait, wrapCaller: func(inner dispatch.Caller) dispatch.Caller {
				caller.inner = inner
				return caller
			}})
			gateway.Store(h.gateway)
			began := time.Now()

			got := h.srv.RunScript(context.Background(), tt.language, tt.code)

			if !got.OK || string(got.Result) != `"echo: again"` {
				t.Fatalf("ok=%v result=%s error=%+v, want the second call to get through", got.OK, got.Result, got.Error)
			}
			if took := time.Since(began); took < wait {
				t.Errorf("the script took %s, want at least the %s it was told to wait", took, wait)
			}
		})
	}
}

func TestTheWaitIsAbsentWhenTheSettingIsZeroAndFromEveryFailureAPauseDoesNotCure(t *testing.T) {
	ctx := context.Background()
	cured := start(t, setup{withDeno: true, gated: true, callTimeout: 300 * time.Millisecond, retryAfter: defaultWait, reloadHeaders: newTokenFile(upstreamSecret).read})
	off := start(t, setup{withDeno: true, gated: true, callTimeout: 300 * time.Millisecond})
	toolError := cured.srv.RunScript(ctx, "typescript", `return await always_fails({});`)
	scriptError := cured.srv.RunScript(ctx, "typescript", `throw new Error("my own mistake");`)
	cured.gate.Require(rotatedSecret)
	refused := cured.srv.RunScript(ctx, "typescript", `return await echo({text: "x"});`)
	offSlow := off.srv.RunScript(ctx, "typescript", `return await slow_tool({ms: 60000});`)
	off.gateway.Stop()
	offDown := off.srv.RunScript(ctx, "typescript", `return await echo({text: "x"});`)

	tests := map[string]server.ExecuteReply{
		"a tool that reports an error": toolError,
		"a script error":               scriptError,
		"a refused credential":         refused,
		"an unreachable upstream, off": offDown,
		"a call that timed out, off":   offSlow,
	}
	for name, got := range tests {
		t.Run(name, func(t *testing.T) {
			if got.Error == nil || got.Error.RetryAfterMS != 0 || strings.Contains(got.Error.Hint, "wait") {
				t.Errorf("error = %+v, want no retry_after_ms and a hint that does not name a wait", got.Error)
			}
		})
	}
	if offDown.Error.Kind != "unavailable" || offSlow.Error.Kind != "timeout" {
		t.Errorf("kinds = %q and %q, want unavailable and timeout, so the cases above are the ones meant", offDown.Error.Kind, offSlow.Error.Kind)
	}
}

func TestTheServersOwnUnavailableCarriesTheWaitAndAHintWhenTheSettingIsOn(t *testing.T) {
	ctx := context.Background()
	on := start(t, setup{retryAfter: 1500 * time.Millisecond})
	off := start(t, setup{})

	got := on.srv.RunScript(ctx, "typescript", `return 1;`)
	without := off.srv.RunScript(ctx, "typescript", `return 1;`)

	want := "The server could not start the script runner; wait 1500 ms, then run the script again."
	if got.Error == nil || got.Error.Type != "unavailable" || got.Error.Retry != "later" || got.Error.RetryAfterMS != 1500 || got.Error.Hint != want {
		t.Errorf("error = %+v, want unavailable, retry later, retry_after_ms 1500 and hint %q", got.Error, want)
	}
	if without.Error == nil || without.Error.Type != "unavailable" || without.Error.RetryAfterMS != 0 || without.Error.Hint != "" {
		t.Errorf("error with the setting off = %+v, want unavailable with no wait and no hint", without.Error)
	}
}

func TestBusyKeepsItsOwnWaitWhateverTheSettingSays(t *testing.T) {
	started := make(chan struct{}, 4)
	h := start(t, setup{withDeno: true, maxConcurrent: 1, retryAfter: 9 * time.Second, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	slow := make(chan server.ExecuteReply, 1)
	go func() {
		slow <- h.srv.RunScript(context.Background(), "typescript", `await slow_tool({ms: 1500}); return "slow done";`)
	}()
	within(t, waitTimeout, "the slow script to start", started)

	busy := h.srv.RunScript(context.Background(), "typescript", `return 1;`)
	within(t, waitTimeout, "the slow script's reply", slow)

	if busy.Error == nil || busy.Error.Type != "busy" || busy.Error.RetryAfterMS != 2000 || busy.Error.Hint != "" {
		t.Fatalf("error = %+v, want busy with retry_after_ms 2000 and no hint", busy.Error)
	}
}
