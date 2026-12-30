package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// These tests hold the two halves of a wait: the supervisor tells a script how long to pause
// before it repeats a call that failed because its upstream was down or slow, and each runner can
// pause for that long, inside the script's wall time.

const (
	tsCaught     = `try { await echo({}); } catch (e) { return [e.kind, e.retry, e.retryAfterMs ?? null]; }`
	pythonCaught = "try:\n    await echo()\nexcept RuntimeError as e:\n    info = call_error_info(e)\n    out = [info.get('kind'), info.get('retry'), info.get('retry_after_ms')]\nout"
)

func TestTheSupervisorGivesAFailedCallTheWaitOnlyWhenAPauseCuresIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		failure    error
		retryAfter time.Duration
		wantTS     string
		wantPython string
	}{
		{"an unreachable upstream", guidance.Wrap(errors.New("down"), guidance.OfKind(guidance.KindUnavailable)), 1500 * time.Millisecond,
			`["unavailable","later",1500]`, `["unavailable","later",1500]`},
		{"an upstream that did not answer", guidance.Wrap(errors.New("slow"), guidance.OfKind(guidance.KindTimeout)), 1500 * time.Millisecond,
			`["timeout","later",1500]`, `["timeout","later",1500]`},
		{"a wait the failure already has", guidance.Wrap(errors.New("down"), guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 90}), 1500 * time.Millisecond,
			`["unavailable","later",90]`, `["unavailable","later",90]`},
		{"a tool that reported an error", guidance.Wrap(errors.New("no"), guidance.OfKind(guidance.KindToolError)), 1500 * time.Millisecond,
			`["tool_error","no",null]`, `["tool_error","no",null]`},
		{"a refused credential", guidance.Wrap(errors.New("no"), guidance.OfKind(guidance.KindUnauthorized)), 1500 * time.Millisecond,
			`["unauthorized","no",null]`, `["unauthorized","no",null]`},
		{"a failure with no guidance", errors.New("plain"), 1500 * time.Millisecond, `[null,null,null]`, `[null,null,null]`},
		{"no wait configured", guidance.Wrap(errors.New("down"), guidance.OfKind(guidance.KindUnavailable)), 0,
			`["unavailable","later",null]`, `["unavailable","later",null]`},
	}
	ts, py := newSupervisor(t), newPythonSupervisor(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			base := runner.Request{Functions: []string{"echo"}, Handler: answeringWith(tt.failure), RetryAfter: tt.retryAfter}
			tsReq, pyReq := base, base
			tsReq.Language, tsReq.Code = runner.TypeScript, tsCaught
			pyReq.Language, pyReq.Code = runner.Python, pythonCaught

			tsRes, tsErr := ts.Execute(context.Background(), tsReq)
			pyRes, pyErr := py.Execute(context.Background(), pyReq)

			if tsErr != nil || pyErr != nil {
				t.Fatalf("Execute: typescript %v, python %v", tsErr, pyErr)
			}
			wantOK(t, tsRes, tt.wantTS)
			wantOK(t, pyRes, tt.wantPython)
		})
	}
}

func TestTheSupervisorGivesACallItTimedOutTheWait(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	stuck := func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"echo"}, Handler: stuck, Code: tsCaught,
		Limits: runner.Limits{CallTimeout: 100 * time.Millisecond}, RetryAfter: 2 * time.Second,
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["timeout","later",2000]`)
	if got := res.Calls[0].RetryAfterMS; got != 2000 {
		t.Errorf("the summary of the call has retry_after_ms %d, want 2000", got)
	}
}

func TestARequestWithAWaitOutOfRangeIsInvalid(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	for name, wait := range map[string]time.Duration{"negative": -time.Second, "over the most": runner.MaxRetryAfter + time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := sup.Execute(context.Background(), runner.Request{Language: runner.TypeScript, Code: "return 1;", RetryAfter: wait})

			if !errors.Is(err, runner.ErrInvalidRequest) {
				t.Fatalf("error = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

// A script can wait inside its wall time, so a hint may tell it to. Each language is held to the
// idiom the hint names; a runner that cannot do it must not be named there.

func TestATypeScriptOrJavaScriptScriptCanWaitWithATimer(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	for _, lang := range []runner.Language{runner.TypeScript, runner.JavaScript} {
		t.Run(string(lang), func(t *testing.T) {
			t.Parallel()
			code := `const began = Date.now(); await new Promise(r => setTimeout(r, 300)); return Date.now() - began >= 290;`

			res, err := sup.Execute(context.Background(), runner.Request{Language: lang, Code: code})

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			wantOK(t, res, "true")
		})
	}
}

func TestAMontyScriptCanWaitWithAsyncioSleep(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	code := "import asyncio\nawait asyncio.sleep(0.3)\n'waited'"

	res, err := sup.Execute(context.Background(), runner.Request{Language: runner.Python, Code: code})

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"waited"`)
	if res.DurationMS < 290 {
		t.Errorf("the script ran %.0f ms, want at least the 300 ms it slept", res.DurationMS)
	}
}

func TestAWaitCountsAgainstTheScriptsWallTime(t *testing.T) {
	t.Parallel()
	limits := runner.Limits{WallTime: 500 * time.Millisecond}
	tests := []struct {
		name     string
		sup      func(*testing.T) *runner.Supervisor
		language runner.Language
		code     string
		wantType string
	}{
		{"typescript", newSupervisor, runner.TypeScript, `await new Promise(r => setTimeout(r, 3000)); return 1;`, runner.ErrTypeTimeout},
		{"python on monty", newPythonSupervisor, runner.Python, "import asyncio\nawait asyncio.sleep(3)\n1", "TimeoutError"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sup := tt.sup(t)

			res, err := sup.Execute(context.Background(), runner.Request{Language: tt.language, Code: tt.code, Limits: limits})

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			wantError(t, res, tt.wantType)
		})
	}
}
