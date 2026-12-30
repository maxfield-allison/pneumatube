package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestRunCommandPrintsTheResultOfAPythonScriptThatCallsFixtureFunctions(t *testing.T) {
	pythontest.Require(t)
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "tools.json", `{"list_issues": [{"id": 1, "state": "opened"}, {"id": 2, "state": "closed"}], "get_user": {"name": "ann"}}`)
	script := writeTemp(t, dir, "script.py", `
issues = await list_issues(state="opened")
user = await get_user(id=1)
print("found", len(issues))
{"opened": [i["id"] for i in issues if i["state"] == "opened"], "owner": user["name"]}
`)

	code, stdout, stderr := runCLI("run", "--language", "python", "--fixture", fixture, script)

	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0", code, stdout, stderr)
	}
	got := decodeResult(t, []byte(stdout))
	if got["ok"] != true || string(mustMarshal(t, got["result"])) != `{"opened":[1],"owner":"ann"}` {
		t.Fatalf("result = %s, want ok with the computed value", stdout)
	}
	if string(mustMarshal(t, got["logs"])) != `["found 2"]` {
		t.Fatalf("logs = %s, want the printed line", mustMarshal(t, got["logs"]))
	}
}

func TestRunCommandExitsOneWhenAPythonScriptFails(t *testing.T) {
	pythontest.Require(t)
	script := writeTemp(t, t.TempDir(), "script.py", "x = 1\nraise ValueError('bad input')\n")

	code, stdout, stderr := runCLI("run", "--language", "python", script)

	if code != 1 {
		t.Fatalf("code=%d stderr=%s, want 1", code, stderr)
	}
	got := decodeResult(t, []byte(stdout))
	if got["ok"] != false || string(mustMarshal(t, got["error"])) != `{"line":2,"message":"bad input","type":"ValueError"}` {
		t.Fatalf("result = %s, want a ValueError on line 2", stdout)
	}
}

func TestRunCommandExitsThreeWhenThePythonRunnerIsNotInstalled(t *testing.T) {
	// Give discovery no configured interpreter or PATH candidates.
	t.Setenv("PATH", t.TempDir())
	t.Setenv(runner.PythonEnvVar, "")
	script := writeTemp(t, t.TempDir(), "script.py", "1")

	code, stdout, stderr := runCLI("run", "--language", "python", script)

	if code != 3 || stdout != "" || !strings.Contains(stderr, "Python runner not installed") || !strings.Contains(stderr, runner.PythonEnvVar) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 3 with the missing runner and %s named", code, stdout, stderr, runner.PythonEnvVar)
	}
}

func TestRunWithConfigRunsAPythonScriptWithKeywordArguments(t *testing.T) {
	pythontest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: python\n")
	script := writeTemp(t, t.TempDir(), "echo.py", `await echo(text="hi")`)

	code, stdout, stderr := runCLI("run", "--config", cfg, script)

	if code != 0 || decodeResult(t, []byte(stdout))["result"] != "echo: hi" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and the echo", code, stdout, stderr)
	}
}

func TestRunnerCommandRejectsAnUnknownEngine(t *testing.T) {
	code, _, stderr := runCLI("runner", "--listen", ":1", "--engines", "deno,ruby")

	if code != 2 || !strings.Contains(stderr, `unknown engine "ruby"`) {
		t.Fatalf("code=%d stderr=%q, want 2 and the engine named", code, stderr)
	}
}

func TestRunnerCommandExitsThreeWhenARequiredEngineIsNotInstalled(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(runner.PythonEnvVar, "")

	code, _, stderr := runCLI("runner", "--listen", "127.0.0.1:0", "--engines", "python")

	if code != 3 || !strings.Contains(stderr, "Python runner not installed") {
		t.Fatalf("code=%d stderr=%q, want 3 with the runner named as not installed", code, stderr)
	}
}

// startRunnerService serves `pneumatube runner` with the given flags until the test ends.
func startRunnerService(t *testing.T, engines string) string {
	t.Helper()
	addr := freeAddress(t)
	startRunnerServiceAt(t, addr, engines)
	return addr
}

// startRunnerServiceAt serves `pneumatube runner` on addr until the test ends, so that a test can
// bring a service up at an address its dispatcher already knows.
func startRunnerServiceAt(t *testing.T, addr, engines string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		done <- run(ctx, []string{"runner", "--listen", addr, "--engines", engines}, &stdout, &stderr)
	}()
	waitForProbe(t, addr)
	t.Cleanup(func() {
		stop()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("the %s service exited with %d after a shutdown signal, want 0", engines, code)
			}
		case <-time.After(30 * time.Second):
			t.Error("the service did not stop")
		}
	})
}

func TestRunWithRunnerFlagRunsPythonInAPythonService(t *testing.T) {
	pythontest.Require(t)
	addr := startRunnerService(t, "python")
	script := writeTemp(t, t.TempDir(), "script.py", `"from the python service"`)

	code, stdout, stderr := runCLI("run", "--language", "python", "--runner", addr, script)

	if code != 0 || decodeResult(t, []byte(stdout))["result"] != "from the python service" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and the result", code, stdout, stderr)
	}
}

func TestRunWithRunnerFlagIsRefusedForALanguageTheServiceDoesNotServe(t *testing.T) {
	denotest.Require(t)
	addr := startRunnerService(t, "deno")
	script := writeTemp(t, t.TempDir(), "script.py", `1`)

	code, stdout, stderr := runCLI("run", "--language", "python", "--runner", addr, script)

	if code != 2 || stdout != "" || !strings.Contains(stderr, `does not serve "python"; it serves typescript, javascript`) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 with what the service serves named", code, stdout, stderr)
	}
}
