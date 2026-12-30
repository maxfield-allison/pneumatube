package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// failingHandler fails the function "fail" with an upstream-style message and lets every other
// function succeed.
func failingHandler(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
	if name == "fail" {
		return nil, errors.New("upstream said 503")
	}
	return json.RawMessage(`"fine"`), nil
}

func TestReportsTheLineOfARuntimeErrorInEveryLanguage(t *testing.T) {
	t.Parallel()
	deno, monty := newSupervisor(t), newPythonSupervisor(t)
	tests := []struct {
		name     string
		lang     runner.Language
		code     string
		wantType string
		wantLine int
	}{
		{"typescript, a name that is not defined, at the first character of the script", runner.TypeScript, "nope({});", "ReferenceError", 1},
		{"typescript, a name that is not defined, after a first line", runner.TypeScript, "const a = 1;\nreturn nope({});", "ReferenceError", 2},
		{"typescript, a property of undefined inside a callback", runner.TypeScript, "const a = [1];\nconst b = a.map((x) => {\n  return x.y.z;\n});", "TypeError", 3},
		{"typescript, a call that was rejected", runner.TypeScript, "const a = 1;\nawait fail({});", "Error", 2},
		{"typescript, a call that was rejected, on line one", runner.TypeScript, "await fail({});", "Error", 1},
		{"javascript, a name that is not defined, at the first character of the script", runner.JavaScript, "nope({});", "ReferenceError", 1},
		{"javascript, a null property inside a nested function", runner.JavaScript, "let n = 0;\nasync function g() {\n  null.x;\n}\nawait g();", "TypeError", 3},
		{"javascript, a call that was rejected", runner.JavaScript, "const a = 1;\n\nawait fail({});", "Error", 3},
		{"python, a name that is not defined", runner.Python, "a = 1\nnope()", "NameError", 2},
		{"python, a name that is not defined, on line one", runner.Python, "nope()", "NameError", 1},
		{"python, a division by zero after a blank line", runner.Python, "a = 1\n\n1/0", "ZeroDivisionError", 3},
		{"python, a call that was rejected", runner.Python, "a = 1\nawait fail()", "RuntimeError", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sup := deno
			if tt.lang == runner.Python {
				sup = monty
			}

			res, err := sup.Execute(context.Background(), runner.Request{Language: tt.lang, Code: tt.code, Functions: []string{"fail"}, Handler: failingHandler})

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			wantError(t, res, tt.wantType)
			if res.Error.Line != tt.wantLine {
				t.Fatalf("error = %+v, want line %d", res.Error, tt.wantLine)
			}
		})
	}
}

// A thrown value that is not an Error carries no stack, so no line can be read for it. This pins
// the limit: the line is absent, not a guess.
func TestReportsNoLineForAThrownValueThatIsNotAnError(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	for _, lang := range []runner.Language{runner.TypeScript, runner.JavaScript} {
		res := executeAs(t, sup, lang, nil, "const a = 1;\n\nthrow \"boom\";", runner.Limits{})

		wantError(t, res, "Error")
		if res.Error.Message != "boom" || res.Error.Line != 0 {
			t.Errorf("%s: error = %+v, want the message and no line", lang, res.Error)
		}
	}
}

type exceptionMessageCase struct {
	name, code, want string
}

func TestDenoMarksClippedExceptionMessagesOnACharacterBoundary(t *testing.T) {
	checkExceptionMessages(t, newSupervisor(t), runner.JavaScript, "Error", []exceptionMessageCase{
		{"exact limit", "throw new Error('😀'.repeat(2048))", strings.Repeat("😀", 2048)},
		{"cut within surrogate pair", "throw new Error('x'.repeat(4087) + '😀'.repeat(5))", strings.Repeat("x", 4087) + "...[cut]"},
	})
}

func TestMontyMarksClippedExceptionMessagesWithinTheCodePointLimit(t *testing.T) {
	checkExceptionMessages(t, newPythonSupervisor(t), runner.Python, "ValueError", []exceptionMessageCase{
		{"exact limit", "raise ValueError('é' * 4096)", strings.Repeat("é", 4096)},
		{"over the limit", "raise ValueError('é' * 4097)", strings.Repeat("é", 4088) + "...[cut]"},
	})
}

func checkExceptionMessages(t *testing.T, sup *runner.Supervisor, lang runner.Language, errorType string, tests []exceptionMessageCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := executeAs(t, sup, lang, nil, tt.code, runner.Limits{})

			wantError(t, res, errorType)
			if got := res.Error.Message; got != tt.want {
				t.Errorf("message has %d bytes with cut marker %t, want %d bytes with marker %t",
					len(got), strings.HasSuffix(got, "...[cut]"), len(tt.want), strings.HasSuffix(tt.want, "...[cut]"))
			}
		})
	}
}

func TestSummaryKeepsTheErrorTextEachFailedCallGaveTheScript(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      "await ok({});\ntry { await fail({}); } catch (e) {}\ntry { await slow({}); } catch (e) {}\nawait ok({});",
		Functions: []string{"ok", "fail", "slow"},
		Limits:    runner.Limits{CallTimeout: 200 * time.Millisecond, MaxCalls: 3},
		Handler: func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
			if name == "slow" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return failingHandler(ctx, seq, name, args)
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := []struct {
		name    string
		outcome runner.CallOutcome
		text    string
	}{
		{"ok", runner.OutcomeOK, ""},
		{"fail", runner.OutcomeError, "upstream said 503"},
		{"slow", runner.OutcomeTimeout, "slow timed out after 200ms"},
		{"ok", runner.OutcomeRefused, "this script has reached its limit of 3 function calls"},
	}
	if len(res.Calls) != len(want) {
		t.Fatalf("calls = %+v, want %d", res.Calls, len(want))
	}
	for i, w := range want {
		if c := res.Calls[i]; c.Name != w.name || c.Outcome != w.outcome || c.Error != w.text {
			t.Errorf("call %d = %+v, want %s %s with error %q", i, c, w.name, w.outcome, w.text)
		}
	}
}
