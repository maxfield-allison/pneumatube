package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
	"github.com/maxfield-allison/pneumatube/internal/value"
)

func TestClassifyTypeMapsEveryDeclaredErrorTypeIntoTheClosedSet(t *testing.T) {
	tests := []struct {
		errType string
		want    string
	}{
		{runner.ErrTypeTimeout, observability.ErrorTimeout},
		{runner.ErrTypeCanceled, observability.ErrorCanceled},
		{runner.ErrTypeCodeTooLarge, observability.ErrorLimit},
		{runner.ErrTypeInvalidCode, observability.ErrorSyntax},
		{runner.ErrTypeInvalidResult, observability.ErrorRuntime},
		{runner.ErrTypeUnsupportedFeature, observability.ErrorUnsupported},
		{runner.ErrTypeRunnerDied, observability.ErrorServer},
		{ErrTypeUnavailable, observability.ErrorServer},
		{errTypeHandleStorage, observability.ErrorServer},
		{ErrTypeBusy, observability.ErrorRefused},
		{ErrTypeShuttingDown, observability.ErrorRefused},
		{errTypeScriptHidden, observability.ErrorRefused},
		{errTypeHandleUnavailable, observability.ErrorRefused},
		{ErrTypeUnsupportedLanguage, observability.ErrorArguments},
		{errTypeInvalidExecute, observability.ErrorArguments},
		{errTypeScriptArgs, observability.ErrorArguments},
		{errTypeScriptResult, observability.ErrorRuntime},
		{"ReferenceError", observability.ErrorReference},
		{"NameError", observability.ErrorReference},
		{"TypeError", observability.ErrorType},
		{"AttributeError", observability.ErrorType},
		{"SyntaxError", observability.ErrorSyntax},
		{"IndentationError", observability.ErrorSyntax},
		{"RangeError", observability.ErrorRuntime},
		{"MyOwnErrorWithTextOfTheScript", observability.ErrorRuntime},
		{"", observability.ErrorOther},
	}
	for _, tt := range tests {
		t.Run(tt.errType, func(t *testing.T) {
			got := classifyType(tt.errType)

			if got != tt.want {
				t.Errorf("classifyType(%q) = %q, want %q", tt.errType, got, tt.want)
			}
		})
	}
}

// TestEveryDeclaredErrorTypeHasAKindOtherThanOther keeps the mapping in step with the table of
// declared types: a new type that nobody maps would be counted as "other" without anyone noticing.
func TestEveryDeclaredErrorTypeHasAKindOtherThanOther(t *testing.T) {
	declared := []string{
		runner.ErrTypeTimeout, runner.ErrTypeRunnerDied, runner.ErrTypeCodeTooLarge, runner.ErrTypeInvalidCode,
		runner.ErrTypeInvalidResult, runner.ErrTypeCanceled, runner.ErrTypeUnsupportedFeature,
		ErrTypeBusy, ErrTypeShuttingDown, ErrTypeUnsupportedLanguage, ErrTypeUnavailable,
		errTypeInvalidExecute, errTypeScriptHidden, errTypeScriptArgs, errTypeScriptResult,
		errTypeHandleUnavailable, errTypeHandleStorage,
	}
	for _, errType := range declared {
		if !guidance.KnownType(errType) {
			t.Errorf("%q is not a declared error type", errType)
		}
		if got := classifyType(errType); got == observability.ErrorOther {
			t.Errorf("classifyType(%q) = other, want a kind of its own", errType)
		}
	}
}

func TestClassifyFailureReadsTheCauseThatTheCallOrTheMessageShows(t *testing.T) {
	tests := []struct {
		name  string
		facts repairFacts
		want  string
	}{
		{"an undefined name", repairFacts{Type: "ReferenceError", Undefined: "lst_items"}, observability.ErrorReference},
		{"a function the policy hides", repairFacts{Type: "Error", Undefined: "create_item"}, observability.ErrorReference},
		{"a tool the upstream no longer has", repairFacts{Type: "Error", Function: "old_tool", CallOutcome: runner.OutcomeError, CallError: "gone " + catalogueRefreshedMarker}, observability.ErrorReference},
		{"a positional argument", repairFacts{Type: "TypeError", Function: "get_user", Message: "get_user takes one object argument"}, observability.ErrorArguments},
		{"arguments the upstream rejects", repairFacts{Type: "Error", Function: "get_user", CallOutcome: runner.OutcomeError, CallError: "Invalid arguments: id is required"}, observability.ErrorArguments},
		{"a call that timed out", repairFacts{Type: "Error", Function: "slow_tool", CallOutcome: runner.OutcomeTimeout}, observability.ErrorTimeout},
		{"a call that reached the call limit", repairFacts{Type: "Error", Function: "echo", CallOutcome: runner.OutcomeRefused, CallError: "this script has reached its limit of 50 function calls"}, observability.ErrorLimit},
		{"a tool that reports an error", repairFacts{Type: "Error", Function: "always_fails", CallOutcome: runner.OutcomeError, CallError: "boom", Kind: guidance.KindToolError}, observability.ErrorUpstream},
		{"an upstream that is down", repairFacts{Type: "Error", Function: "echo", CallOutcome: runner.OutcomeError, Kind: guidance.KindUnavailable}, observability.ErrorUpstream},
		{"a result over the response limit", repairFacts{Type: "Error", Function: "list_items", CallOutcome: runner.OutcomeError, Kind: guidance.KindTooLarge}, observability.ErrorLimit},
		{"a protocol rejection", repairFacts{Type: "Error", Function: "echo", CallOutcome: runner.OutcomeError, Kind: guidance.KindRejected}, observability.ErrorArguments},
		{"a plain script type error", repairFacts{Type: "TypeError", Message: "Cannot read properties of undefined"}, observability.ErrorType},
		{"a declared type keeps its kind whatever the call says", repairFacts{Type: runner.ErrTypeTimeout, Kind: guidance.KindToolError}, observability.ErrorTimeout},
		{"an error nothing explains", repairFacts{Type: "Error", Message: "something"}, observability.ErrorRuntime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyFailure(tt.facts)

			if got != tt.want {
				t.Errorf("classifyFailure = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExplainErrorRecordsTheFailureKindOfAScriptTheModelWrote(t *testing.T) {
	visible := catalogue.Build("fake", []upstream.Tool{{Name: "get_user", Description: "Get a user."}})
	run := repairRun{language: catalogue.TypeScript, code: "return lst_items({});", visible: visible, limits: testLimits}

	got := explainError(&runner.ErrorInfo{Type: "ReferenceError", Message: "lst_items is not defined", Line: 1}, run)

	if errorKind(got) != observability.ErrorReference {
		t.Errorf("errorKind = %q, want %q", errorKind(got), observability.ErrorReference)
	}
}

func TestErrorKindFallsBackToTheTypeWhenNoRepairStepRan(t *testing.T) {
	tests := []struct {
		name string
		info *ErrorInfo
		want string
	}{
		{"no error", nil, ""},
		{"a refusal built without the class", &ErrorInfo{Type: ErrTypeBusy}, observability.ErrorRefused},
		{"a class set by the repair step wins", &ErrorInfo{Type: "Error", class: observability.ErrorUpstream}, observability.ErrorUpstream},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := errorKind(tt.info)

			if got != tt.want {
				t.Errorf("errorKind = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAccountScriptCountsOnlyCallsAModelWouldHaveMade(t *testing.T) {
	res := runner.Result{
		Calls: []runner.CallSummary{
			{Name: "list_items", Seq: 1, Round: 1, Outcome: runner.OutcomeOK, Bytes: 100},
			{Name: "get_user", Seq: 2, Round: 2, Outcome: runner.OutcomeError, Bytes: 17},
			{Name: "hidden_one", Outcome: runner.OutcomeRefused},
			{Name: readHandleFunction, Seq: 3, Round: 3, Outcome: runner.OutcomeOK, Bytes: 999},
			{Name: "echo", Seq: 4, Round: 4, Outcome: runner.OutcomeOK, Bytes: 300},
		},
		OmittedCalls: 1,
		Rounds:       5,
	}

	got, calls := accountScript(res, 40)

	// The read of a stored result held a round of its own, which a model would not have needed, so
	// the rounds are 1, 2 and 3 for the listed calls and the omitted call is the fourth:
	// 100*4 + 0*3 + 300*2 = 1000, minus 40 returned.
	if got.Calls != 4 || got.Rounds != 4 || got.UpstreamBytes != 400 || got.WithheldBytes != 360 || got.CompoundedBytes != 960 {
		t.Errorf("accountScript = %+v, want 4 calls in 4 rounds, 400 upstream, 360 withheld, 960 compounded", got)
	}
	want := []value.Call{{Bytes: 100, Round: 1}, {Bytes: 0, Round: 2}, {Bytes: 300, Round: 3}}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
}

func TestAccountScriptSharesARoundBetweenCallsThatOverlapped(t *testing.T) {
	fanOut := make([]runner.CallSummary, 0, 9)
	for i := range 8 {
		fanOut = append(fanOut, runner.CallSummary{Name: "echo", Seq: i + 1, Round: 1, Outcome: runner.OutcomeOK, Bytes: 100})
	}
	fanOut = append(fanOut, runner.CallSummary{Name: "get_user", Seq: 9, Round: 2, Outcome: runner.OutcomeOK, Bytes: 50})

	got, _ := accountScript(runner.Result{Calls: fanOut, Rounds: 2}, 10)

	// Eight results of 100 are read in the two turns after round 1 and the 50 in one: 8*100*2 + 50 - 10.
	if got.Calls != 9 || got.Rounds != 2 || got.CompoundedBytes != 1640 || got.TurnsAvoided(true) != 1 {
		t.Errorf("accountScript = %+v, want 9 calls in 2 rounds and 1640 compounded", got)
	}
}

func TestAccountScriptTakesAResultWithoutRoundsAsAChain(t *testing.T) {
	res := runner.Result{Calls: []runner.CallSummary{
		{Name: "echo", Seq: 1, Outcome: runner.OutcomeOK, Bytes: 100},
		{Name: "echo", Seq: 2, Outcome: runner.OutcomeOK, Bytes: 100},
	}}

	got, _ := accountScript(res, 0)

	if !got.SerialFallback || got.Rounds != 2 || got.CompoundedBytes != 300 {
		t.Errorf("accountScript = %+v, want a chain of two with 300 compounded", got)
	}
}

func TestLogAttrsOmitPerCallSizesPastTheBound(t *testing.T) {
	few := scriptFigures{calls: []value.Call{{Bytes: 1, Round: 1}, {Bytes: 2, Round: 2}}, warnings: []string{"no_return"}, errorKind: "type"}
	many := scriptFigures{calls: make([]value.Call, maxLoggedCalls+1)}

	fewAttrs, manyAttrs := attrNames(few.logAttrs(10)), attrNames(many.logAttrs(10))

	if !strings.Contains(fewAttrs, "call_bytes,") || !strings.Contains(fewAttrs, "warnings") || !strings.Contains(fewAttrs, "error_kind") {
		t.Errorf("attributes = %s, want call_bytes, warnings and error_kind", fewAttrs)
	}
	if !strings.Contains(fewAttrs, "call_rounds,") || !strings.Contains(fewAttrs, "rounds,") {
		t.Errorf("attributes = %s, want rounds and call_rounds", fewAttrs)
	}
	if strings.Contains(manyAttrs, "call_bytes,") || !strings.Contains(manyAttrs, "call_bytes_cut") {
		t.Errorf("attributes = %s, want call_bytes_cut in place of the sizes", manyAttrs)
	}
	if strings.Contains(manyAttrs, "warnings") || strings.Contains(manyAttrs, "error_kind") {
		t.Errorf("attributes = %s, want no warnings or error_kind for a clean script", manyAttrs)
	}
}

// attrNames lists the keys of a slog attribute list, comma-terminated.
func attrNames(attrs []any) string {
	var b strings.Builder
	for i := 0; i < len(attrs); i += 2 {
		b.WriteString(attrs[i].(string) + ",")
	}
	return b.String()
}

func TestUpstreamDirectBytesMeasuresNameDescriptionAndSchemaOfEachVisibleTool(t *testing.T) {
	tools := []upstream.Tool{
		{Name: "alpha", Description: "First.", InputSchema: map[string]any{"type": "object"}},
		{Name: "beta", Description: "Second."},
	}

	got := upstreamDirectBytes(catalogue.Build("fake", tools))

	// [{"name":"alpha","description":"First.","inputSchema":{"type":"object"}},{"name":"beta","description":"Second."}]
	if want := 113; got != want {
		t.Errorf("upstreamDirectBytes = %d, want %d", got, want)
	}
}
