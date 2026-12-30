package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

type neverExecutor struct{}

func (neverExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	panic("the executor must not be reached")
}

type neverCaller struct{}

func (neverCaller) CallTool(context.Context, string, json.RawMessage) (upstream.Result, error) {
	panic("the upstream must not be reached")
}

func TestRunScriptRefusesALanguageNoRunnerExecutesWithoutStartingAScript(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{
		Languages: []catalogue.Language{catalogue.TypeScript, catalogue.JavaScript}, DefaultLanguage: "typescript", Filter: filter, MaxConcurrent: 1, Caller: neverCaller{}, Executor: neverExecutor{},
		Logger: slog.New(slog.DiscardHandler),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := s.RunScript(context.Background(), "python", "return 1")

	if got.OK || got.Error == nil || got.Error.Type != ErrTypeUnsupportedLanguage || !strings.Contains(got.Error.Message, "use typescript, javascript") {
		t.Fatalf("reply = %+v, want unsupported_language naming the languages that work", got)
	}
}

var _ dispatch.Caller = neverCaller{}
