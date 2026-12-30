package remote_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// newPythonSupervisor returns a local Supervisor on the located Python interpreter with Monty, or
// skips the test when there is none.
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

// pythonRequest builds a Python request for the fixture's functions.
func pythonRequest(fx *fixture, code string, limits runner.Limits) runner.Request {
	req := request(fx, code, limits)
	req.Language = runner.Python
	return req
}

func TestExecuteReturnsTheSameResultLocallyAndThroughTheServiceForPython(t *testing.T) {
	sup := newPythonSupervisor(t)
	addr := startService(t, sup, remote.ServiceConfig{})
	executors := map[string]runner.Executor{"local process": sup, "runner service": newClient(t, addr)}
	const code = "a = await first()\nb = await second(n=2)\nprint('added')\na['n'] + b['n']"
	for name, exec := range executors {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(map[string]string{"first": `{"n":40}`, "second": `{"n":2}`})

			res, err := exec.Execute(t.Context(), pythonRequest(fx, code, runner.Limits{}))

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if !res.OK || string(res.Value) != "42" {
				t.Fatalf("ok=%v result=%s error=%+v, want ok with result 42", res.OK, res.Value, res.Error)
			}
			if len(res.Logs) != 1 || res.Logs[0] != "added" {
				t.Fatalf("logs = %q, want [added]", res.Logs)
			}
			if len(res.Calls) != 2 || res.Calls[0].Name != "first" || res.Calls[1].Name != "second" || res.Calls[1].Outcome != runner.OutcomeOK {
				t.Fatalf("calls = %+v, want first then second, both ok", res.Calls)
			}
			if fx.calledCount() != 2 {
				t.Fatalf("handler ran %d times, want 2", fx.calledCount())
			}
		})
	}
}

func TestExecuteReportsAPythonErrorThroughTheService(t *testing.T) {
	client := newClient(t, startService(t, newPythonSupervisor(t), remote.ServiceConfig{}))

	res, err := client.Execute(t.Context(), pythonRequest(nil, "x = 1\nraise ValueError('boom')", runner.Limits{}))

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.OK || res.Error == nil || res.Error.Type != "ValueError" || res.Error.Message != "boom" || res.Error.Line != 2 || res.Value != nil {
		t.Fatalf("ok=%v error=%+v result=%s, want a ValueError boom failure on line 2 with no value", res.OK, res.Error, res.Value)
	}
}

func TestExecuteReportsAPythonTimeoutThroughTheService(t *testing.T) {
	client := newClient(t, startService(t, newPythonSupervisor(t), remote.ServiceConfig{}))

	res, err := client.Execute(t.Context(), pythonRequest(nil, "while True:\n    pass", runner.Limits{WallTime: 300 * time.Millisecond}))

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.OK || res.Error == nil || res.Error.Type != runner.ErrTypeTimeout {
		t.Fatalf("ok=%v error=%+v, want a timeout failure", res.OK, res.Error)
	}
}

func TestExecuteIsRefusedForALanguageTheServiceDoesNotServe(t *testing.T) {
	tests := []struct {
		name     string
		service  *runner.Supervisor
		language runner.Language
		want     string
	}{
		{"python on a Deno service", newSupervisor(t), runner.Python, `does not serve "python"; it serves typescript, javascript`},
		{"typescript on a Python service", newPythonSupervisor(t), runner.TypeScript, `does not serve "typescript"; it serves python`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newClient(t, startService(t, tt.service, remote.ServiceConfig{}))
			req := request(nil, "1", runner.Limits{})
			req.Language = tt.language

			_, err := client.Execute(t.Context(), req)

			if !errors.Is(err, runner.ErrInvalidRequest) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want ErrInvalidRequest saying %q", err, tt.want)
			}
		})
	}
}
