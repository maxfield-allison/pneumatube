package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// A failure outside the script leaves out the stub and the failing line, which only help a model
// that is changing its script.

func TestAFailureOutsideTheScriptCarriesNoStubAndNoSourceAndAWrongArgumentStillDoes(t *testing.T) {
	ctx := context.Background()
	h := start(t, setup{withDeno: true, gated: true, callTimeout: 300 * time.Millisecond, retryAfter: defaultWait, reloadHeaders: newTokenFile(upstreamSecret).read})
	wrongArgument := h.srv.RunScript(ctx, "typescript", `return await echo("not an object");`)
	toolError := h.srv.RunScript(ctx, "typescript", `return await always_fails({});`)
	timedOut := h.srv.RunScript(ctx, "typescript", `return await slow_tool({ms: 60000});`)
	h.gate.Require(rotatedSecret)
	refused := h.srv.RunScript(ctx, "typescript", `return await echo({text: "x"});`)
	h.gate.Require(upstreamSecret)
	h.gateway.Stop()
	down := h.srv.RunScript(ctx, "typescript", `return await echo({text: "x"});`)

	for name, got := range map[string]server.ExecuteReply{"a wrong argument": wrongArgument, "a tool error": toolError} {
		t.Run(name, func(t *testing.T) {
			if got.Error == nil || got.Error.Stub == "" || got.Error.Source == "" || got.Error.Function == "" {
				t.Errorf("error = %+v, want the function, its stub and the failing line", got.Error)
			}
		})
	}
	for name, got := range map[string]server.ExecuteReply{"a call that timed out": timedOut, "a refused credential": refused, "an unreachable upstream": down} {
		t.Run(name, func(t *testing.T) {
			if got.Error == nil || got.Error.Stub != "" || got.Error.Source != "" || got.Error.Function != "echo" && got.Error.Function != "slow_tool" {
				t.Errorf("error = %+v, want the function named and no stub and no failing line", got.Error)
			}
		})
	}
}

func TestARunnerThatDiedLeavesOutTheStubAndTheFailingLine(t *testing.T) {
	h := start(t, setup{withDeno: true, wrapExecutor: func(server.Executor) server.Executor { return diedExecutor{} }})

	got := h.srv.RunScript(context.Background(), "typescript", "const r = await echo({text: \"x\"});\nreturn r;")

	if got.Error == nil || got.Error.Type != "runner_died" || got.Error.Stub != "" || got.Error.Source != "" {
		t.Fatalf("error = %+v, want runner_died with no stub and no failing line", got.Error)
	}
}

// diedExecutor reports a script whose runner ended after a call to echo, with a line number that
// would give the error a failing line if it were allowed one.
type diedExecutor struct{}

func (diedExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	return runner.Result{
		Calls: []runner.CallSummary{{Name: "echo", Seq: 1, Outcome: runner.OutcomeInterrupted}},
		Error: &runner.ErrorInfo{Type: runner.ErrTypeRunnerDied, Message: "the script engine ended without an answer", Line: 1},
	}, nil
}
