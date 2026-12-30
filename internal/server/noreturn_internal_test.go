package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestNoReturnWarningFiresOnlyForAScriptWithoutReturnThatCalledSuccessfully(t *testing.T) {
	ok := []runner.CallSummary{{Name: "echo", Outcome: runner.OutcomeOK}}
	failed := []runner.CallSummary{{Name: "get_user", Outcome: runner.OutcomeError}}
	tests := []struct {
		name  string
		lang  catalogue.Language
		code  string
		value string
		calls []runner.CallSummary
		want  bool
	}{
		{"await alone, call succeeded", catalogue.TypeScript, "await echo({ text: 'x' })", "null", ok, true},
		{"javascript too", catalogue.JavaScript, "await echo({ text: 'x' })", "null", ok, true},
		{"has return, null on purpose", catalogue.TypeScript, "const r = await echo({ text: 'x' }); return null;", "null", ok, false},
		{"returned a value", catalogue.TypeScript, "await echo({ text: 'x' })", `"echo: x"`, ok, false},
		{"only failed calls", catalogue.TypeScript, "await get_user({ id: 99 })", "null", failed, false},
		{"no calls", catalogue.TypeScript, "const a = 1", "null", nil, false},
		{"python uses its last expression", catalogue.Python, "await echo(text='x')", "null", ok, false},
	}
	tracker := newCallTracker(false, nil)
	visible := catalogue.Build("fake", nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := runner.Result{OK: true, Value: json.RawMessage(tt.value), Calls: tt.calls}
			warning, noReturn := tracker.nullResultWarning(tt.lang, tt.code, res, visible)
			if (warning != "") != tt.want || noReturn != tt.want {
				t.Errorf("warning = %q and noReturn = %v, want both present = %v", warning, noReturn, tt.want)
			}
		})
	}
}

func TestNullResultWarningByLanguageAfterAPossibleWrite(t *testing.T) {
	tracker := &callTracker{writeAttempted: true}
	res := runner.Result{OK: true, Value: json.RawMessage("null")}
	visible := catalogue.Build("fake", nil)
	for _, tt := range []struct {
		lang        catalogue.Language
		code        string
		wantWarning bool
	}{
		{catalogue.JavaScript, `await create_item({title: "example"}); return null;`, true},
		{catalogue.Python, "await create_item(title='example')\nNone", false},
	} {
		t.Run(string(tt.lang), func(t *testing.T) {
			warning, noReturn := tracker.nullResultWarning(tt.lang, tt.code, res, visible)
			if (warning != "") != tt.wantWarning || noReturn {
				t.Errorf("warning = %q and noReturn = %v, want warning present = %v and noReturn false", warning, noReturn, tt.wantWarning)
			}
		})
	}
}

func TestNoReturnWarningChecksPossibleWritesAndMixedOutcomes(t *testing.T) {
	read := upstream.Tool{Name: "get_user", HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}}
	write := upstream.Tool{Name: "create_item", HasAnnotations: true}
	readOnly := catalogue.Build("fake", []upstream.Tool{read})
	withWrites := catalogue.Build("fake", []upstream.Tool{read, write})
	readOK := runner.CallSummary{Name: "get_user", Outcome: runner.OutcomeOK}
	readFailed := runner.CallSummary{Name: "get_user", Outcome: runner.OutcomeError}
	writeOK := runner.CallSummary{Name: "create_item", Outcome: runner.OutcomeOK}
	writeFailed := runner.CallSummary{Name: "create_item", Outcome: runner.OutcomeError}
	for _, tt := range []struct {
		name      string
		visible   *catalogue.Catalogue
		calls     []runner.CallSummary
		omitted   int
		wantWrite bool
	}{
		{"completed write", withWrites, []runner.CallSummary{writeOK}, 0, true},
		{"failed write and successful read", withWrites, []runner.CallSummary{writeFailed, readOK}, 0, true},
		{"failed write alone may still have applied", withWrites, []runner.CallSummary{writeFailed}, 0, true},
		{"omitted call and writes available", withWrites, []runner.CallSummary{readOK}, 1, true},
		{"all calls omitted and writes available", withWrites, nil, 1, true},
		{"omitted call in read-only view", readOnly, []runner.CallSummary{readOK}, 1, false},
		{"mixed read outcomes with no writes recorded", withWrites, []runner.CallSummary{readOK, readFailed}, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tracker := newCallTracker(false, nil)
			res := runner.Result{OK: true, Value: json.RawMessage("null"), Calls: tt.calls, OmittedCalls: tt.omitted}

			got, _ := tracker.nullResultWarning(catalogue.TypeScript, "await runCall({})", res, tt.visible)

			if tt.wantWrite {
				if !strings.Contains(got, "Check which changes took effect and do not repeat a write") || strings.Contains(got, "running it again") {
					t.Errorf("warning = %q, want advice to check effects and avoid repeating writes", got)
				}
			} else if !strings.Contains(got, "a call succeeded") || !strings.Contains(got, "Review the call outcomes") {
				t.Errorf("warning = %q, want read advice that does not imply all calls succeeded", got)
			}
		})
	}
}
