package server

import (
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestSuccessfulRunResultTreatsAnUnknownCallOutcomeAsACallError(t *testing.T) {
	result := runner.Result{Calls: []runner.CallSummary{
		{Name: "list_items", Outcome: runner.OutcomeOK},
		{Name: "get_item", Outcome: runner.CallOutcome("from_a_newer_runner")},
	}}

	got := successfulRunResult(result, false)

	if got != observability.ScriptRunOKWithCallError {
		t.Fatalf("got %v, want ok_with_call_error for an outcome this server does not know", got)
	}
}
