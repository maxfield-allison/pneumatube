package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// newSupervisor returns a Supervisor on the located Deno, or skips the test when there is none.
func newSupervisor(t *testing.T) *runner.Supervisor {
	t.Helper()
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: denotest.Require(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := sup.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return sup
}

// newPythonSupervisor returns a Supervisor on the located Python interpreter with Monty, or skips
// the test when there is none.
func newPythonSupervisor(t *testing.T) *runner.Supervisor {
	t.Helper()
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EnginePython}, PythonPath: pythontest.Require(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := sup.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return sup
}

// fixture answers each listed function with a canned JSON result and records the names called.
type fixture struct {
	mu      sync.Mutex
	results map[string]string
	called  []string
}

func newFixture(results map[string]string) *fixture { return &fixture{results: results} }

func (f *fixture) names() []string {
	names := make([]string, 0, len(f.results))
	for name := range f.results {
		names = append(names, name)
	}
	return names
}

func (f *fixture) handle(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	f.called = append(f.called, name)
	f.mu.Unlock()
	result, ok := f.results[name]
	if !ok {
		return nil, fmt.Errorf("function %s is not in the fixture", name)
	}
	return json.RawMessage(result), nil
}

func (f *fixture) calledNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.called...)
}

// execute runs code as TypeScript with the fixture's functions and fails the test on a Go error.
func execute(t *testing.T, sup *runner.Supervisor, fx *fixture, code string, limits runner.Limits) runner.Result {
	t.Helper()
	return executeAs(t, sup, runner.TypeScript, fx, code, limits)
}

func executeAs(t *testing.T, sup *runner.Supervisor, lang runner.Language, fx *fixture, code string, limits runner.Limits) runner.Result {
	t.Helper()
	req := runner.Request{Language: lang, Code: code, Limits: limits}
	if fx != nil {
		req.Functions = fx.names()
		req.Handler = fx.handle
	}
	res, err := sup.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res
}

// executePython runs code as Python with the fixture's functions.
func executePython(t *testing.T, sup *runner.Supervisor, fx *fixture, code string, limits runner.Limits) runner.Result {
	t.Helper()
	return executeAs(t, sup, runner.Python, fx, code, limits)
}

func wantOK(t *testing.T, res runner.Result, wantValue string) {
	t.Helper()
	if !res.OK || string(res.Value) != wantValue {
		t.Fatalf("ok=%v result=%s error=%+v logs=%q, want ok with result %s", res.OK, res.Value, res.Error, res.Logs, wantValue)
	}
}

func wantError(t *testing.T, res runner.Result, wantType string) {
	t.Helper()
	if res.OK || res.Error == nil || res.Error.Type != wantType {
		t.Fatalf("ok=%v error=%+v result=%s, want a %q failure", res.OK, res.Error, res.Value, wantType)
	}
}
