package runner_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// namedExecutor answers every script with a result that names it.
type namedExecutor string

func (n namedExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	return runner.Result{OK: true, Logs: []string{string(n)}}, nil
}

func TestRouterSendsEachScriptToTheExecutorOfItsLanguage(t *testing.T) {
	router := runner.NewRouter(map[runner.Language]runner.Executor{
		runner.TypeScript: namedExecutor("deno"), runner.JavaScript: namedExecutor("deno"), runner.Python: namedExecutor("python"),
	})

	ts, tsErr := router.Execute(t.Context(), runner.Request{Language: runner.TypeScript})
	js, jsErr := router.Execute(t.Context(), runner.Request{Language: runner.JavaScript})
	py, pyErr := router.Execute(t.Context(), runner.Request{Language: runner.Python})

	if tsErr != nil || jsErr != nil || pyErr != nil {
		t.Fatalf("errors = %v, %v, %v, want none", tsErr, jsErr, pyErr)
	}
	if ts.Logs[0] != "deno" || js.Logs[0] != "deno" || py.Logs[0] != "python" {
		t.Fatalf("ran on %q, %q, %q, want deno, deno, python", ts.Logs[0], js.Logs[0], py.Logs[0])
	}
}

func TestRouterRefusesALanguageItDoesNotRunAndNamesWhatItDoes(t *testing.T) {
	router := runner.NewRouter(map[runner.Language]runner.Executor{runner.Python: namedExecutor("python")})

	_, err := router.Execute(t.Context(), runner.Request{Language: runner.TypeScript})

	if !errors.Is(err, runner.ErrInvalidRequest) || !strings.Contains(err.Error(), `does not serve "typescript"; it serves python`) {
		t.Fatalf("error = %v, want an invalid request that names python as what it serves", err)
	}
}

func TestRouterListsItsLanguagesInEngineOrder(t *testing.T) {
	router := runner.NewRouter(map[runner.Language]runner.Executor{
		runner.Python: namedExecutor("python"), runner.JavaScript: namedExecutor("deno"), runner.TypeScript: namedExecutor("deno"),
	})

	got := router.Languages()

	if len(got) != 3 || got[0] != runner.TypeScript || got[1] != runner.JavaScript || got[2] != runner.Python {
		t.Fatalf("languages = %v, want typescript, javascript, python", got)
	}
}
