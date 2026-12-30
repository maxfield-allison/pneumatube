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

// answeringWith answers every call with err.
func answeringWith(err error) runner.CallHandler {
	return func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) { return nil, err }
}

func TestAFailedCallThrowsAnErrorThatCarriesItsKindAndRetryAnswer(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	failure := guidance.Wrap(errors.New("echo: the upstream is unavailable"),
		guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250})
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"echo"}, Handler: answeringWith(failure),
		Code: `try { await echo({}); } catch (e) { return [e.message, e.kind, e.retry, e.retryAfterMs]; }`,
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["echo: the upstream is unavailable","unavailable","later",250]`)
	want := runner.CallSummary{Name: "echo", Seq: 1, Round: 1, Outcome: runner.OutcomeError, Error: "echo: the upstream is unavailable", Info: guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250}}
	got := res.Calls[0]
	got.DurationMS = 0
	if got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
}

func TestAFailedCallWithNoGuidanceThrowsTheSameErrorAsBefore(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"echo"}, Handler: answeringWith(errors.New("upstream said 503")),
		Code: `try { await echo({}); } catch (e) { return [e.message, e.kind === undefined, e.retry === undefined, e.retryAfterMs === undefined, e instanceof Error]; }`,
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["upstream said 503",true,true,true,true]`)
	if res.Calls[0].Info != (guidance.Info{}) {
		t.Errorf("summary info = %+v, want none", res.Calls[0].Info)
	}
}

func TestLocalRefusalsOfACallCarryTheRefusedKind(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})
	req := runner.Request{
		Language: runner.TypeScript, Functions: fx.names(), Handler: fx.handle, Limits: runner.Limits{MaxCalls: 1},
		Code: `await ping({}); try { await ping({}); } catch (e) { return [e.kind, e.retry]; }`,
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["refused","no"]`)
	if len(res.Calls) != 2 || res.Calls[1].Outcome != runner.OutcomeRefused || res.Calls[1].Kind != guidance.KindRefused || res.Calls[1].Retry != guidance.RetryNo {
		t.Errorf("calls = %+v, want the second call refused with kind refused and retry no", res.Calls)
	}
}

func TestACallThatOutrunsItsTimeoutThrowsAnErrorThatSaysLater(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"slow"}, Limits: runner.Limits{CallTimeout: 200 * time.Millisecond},
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		Code: `try { await slow({}); } catch (e) { return [e.kind, e.retry]; }`,
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["timeout","later"]`)
	if res.Calls[0].Outcome != runner.OutcomeTimeout || res.Calls[0].Kind != guidance.KindTimeout {
		t.Errorf("call = %+v, want a timeout with kind timeout", res.Calls[0])
	}
}

func TestPythonReadsAFailedCallsKindAndRetryAnswerWithCallErrorInfo(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	failure := guidance.Wrap(errors.New("echo: the upstream is unavailable"),
		guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250})
	req := runner.Request{
		Language: runner.Python, Functions: []string{"echo"}, Handler: answeringWith(failure),
		Code: "try:\n    await echo()\nexcept RuntimeError as e:\n    out = [str(e), call_error_info(e)]\nout",
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `["echo: the upstream is unavailable",{"kind":"unavailable","retry":"later","retry_after_ms":250}]`)
}

func TestPythonCallErrorInfoIsEmptyWithoutGuidanceOrForAnotherError(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language: runner.Python, Functions: []string{"echo"}, Handler: answeringWith(errors.New("upstream said 503")),
		Code: "try:\n    await echo()\nexcept RuntimeError as e:\n    first = call_error_info(e)\ntry:\n    raise ValueError('mine')\nexcept ValueError as v:\n    second = call_error_info(v)\n[first, second]",
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `[{},{}]`)
}

func TestPythonLocalRefusalsCarryTheRefusedKind(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})
	req := runner.Request{
		Language: runner.Python, Functions: fx.names(), Handler: fx.handle, Limits: runner.Limits{MaxCalls: 1},
		Code: "await ping()\ntry:\n    await ping()\nexcept RuntimeError as e:\n    out = call_error_info(e)\nout",
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `{"kind":"refused","retry":"no"}`)
}
