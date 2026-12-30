package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// numericResultExecutor supplies the result as serialized by the runner.
type numericResultExecutor struct {
	value json.RawMessage
}

func (e numericResultExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	return runner.Result{OK: true, Value: e.value}, nil
}

func TestNumericResultWarningsPreserveTheReturnedJSON(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		language catalogue.Language
		value    string
		wantWarn bool
	}{
		{"typescript rounds the parsed integer", catalogue.TypeScript, `9007199254740992`, true},
		{"javascript finds negative and exponent integers in nested results", catalogue.JavaScript, `{"items":[{"id":-9007199254740992},1e+21]}`, true},
		{"exponent integer alone", catalogue.TypeScript, `1.25e+22`, true},
		{"negative integer alone", catalogue.JavaScript, `-9007199254740992`, true},
		{"safe boundaries, fractions and strings", catalogue.TypeScript, `{"9007199254740993":[9007199254740991,-9007199254740991,0.5,9e-2,"9007199254740993"]}`, false},
		{"python keeps the integer", catalogue.Python, `9007199254740993`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := New(Options{
				Languages: []catalogue.Language{test.language}, DefaultLanguage: test.language, Filter: filter,
				MaxConcurrent: 1, Caller: neverCaller{}, Logger: slog.New(slog.DiscardHandler),
				Executor: numericResultExecutor{value: json.RawMessage(test.value)},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}

			got := s.RunScript(t.Context(), string(test.language), "return value")

			if !got.OK || string(got.Result) != test.value {
				t.Fatalf("reply = %+v, want unchanged result %s", got, test.value)
			}
			if test.wantWarn {
				if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "safe integer range") {
					t.Errorf("warnings = %q, want one safe integer warning", got.Warnings)
				}
			} else if len(got.Warnings) != 0 {
				t.Errorf("warnings = %q, want none", got.Warnings)
			}
		})
	}
}
