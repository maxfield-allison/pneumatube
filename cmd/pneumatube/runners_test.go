package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// withoutPython hides every Python runner from the test and keeps Deno where it is. The runners
// are found from the repository root above the working directory, so the test leaves it and
// names the Deno binary by variable instead.
func withoutPython(t *testing.T) {
	t.Helper()
	deno, denoErr := runner.LocateDeno()
	t.Chdir(t.TempDir())
	t.Setenv(runner.PythonEnvVar, "")
	if denoErr == nil {
		t.Setenv(runner.DenoEnvVar, deno)
	}
}

// serveOnLoopback starts serve on a free loopback port and returns an MCP session on it.
func serveOnLoopback(t *testing.T, cfg string) (*serving, *mcp.ClientSession) {
	t.Helper()
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), HTTPClient: http.DefaultClient, DisableStandaloneSSE: true})
	return s, session
}

func TestServeRunsAScriptInTheRunnerServiceTheConfigurationNames(t *testing.T) {
	denotest.Require(t)
	withoutPython(t)
	addr := startRunnerService(t, "deno")
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")
	s, session := serveOnLoopback(t, cfg)

	res := callTool(t, session, "execute", map[string]any{"code": `const r = await list_items({status: "open"}); return r.items.length;`})

	if !strings.Contains(res, `"result":2`) {
		t.Fatalf("execute reply = %s, want result 2 from the open items", res)
	}
	if code := s.stopAndWait(t); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, s.stderr.String())
	}
}

func TestServeWithOnlyDenoOffersNoPythonAndRefusesIt(t *testing.T) {
	denotest.Require(t)
	withoutPython(t)
	addr := startRunnerService(t, "deno")
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")
	_, session := serveOnLoopback(t, cfg)
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var description string
	for _, tool := range listed.Tools {
		if tool.Name == "execute" {
			description = tool.Description
		}
	}

	res, callErr := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "execute", Arguments: map[string]any{"code": "1", "language": "python"}})

	if strings.Contains(strings.ToLower(description), "python") {
		t.Errorf("the execute description mentions Python although no Python runner is configured:\n%s", description)
	}
	if callErr == nil && !res.IsError {
		t.Fatalf("a Python request succeeded: %+v", res)
	}
	if callErr != nil && !strings.Contains(callErr.Error(), "python") {
		t.Fatalf("error = %v, want it to name the refused language", callErr)
	}
}

func TestServeRunsAPythonScriptThatJoinsTwoToolResultsInAPythonRunnerService(t *testing.T) {
	pythontest.Require(t)
	addr := startRunnerService(t, "python")
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: python\nrunners:\n  python: "+addr+"\n")
	_, session := serveOnLoopback(t, cfg)

	res := callTool(t, session, "execute", map[string]any{"code": "r = await list_items(status='open')\nu = await get_user(id=r['items'][0]['owner_id'])\n{'title': r['items'][0]['title'], 'owner': u['name']}"})

	if !strings.Contains(res, `"result":{"title":"Fix login redirect","owner":"Ann"}`) {
		t.Fatalf("execute reply = %s, want the first open item with its owner", res)
	}
}

func TestServeRefusesAPythonDefaultWhenNoPythonRunnerCanRun(t *testing.T) {
	denotest.Require(t)
	withoutPython(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: python\n")

	code, _, stderr := runCLI("serve", "--config", cfg)

	if code != 3 || !strings.Contains(stderr, `default_language "python": python cannot run`) || !strings.Contains(stderr, "set default_language to one of typescript, javascript") {
		t.Fatalf("code=%d stderr=%q, want 3, the reason and the languages that can run", code, stderr)
	}
}

func TestCheckReportsAReachableRunnerAndWhatItServes(t *testing.T) {
	denotest.Require(t)
	withoutPython(t)
	addr := startRunnerService(t, "deno")
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := "runners:\n  deno: " + addr + ", reachable, serves typescript, javascript\n  python: local, not available: "
	if code != 0 || !strings.Contains(stdout, want) || !strings.Contains(stdout, "languages available during this check: typescript, javascript\n") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 0 and the runners report", code, stdout, stderr)
	}
}

func TestCheckExitsOneAndNamesARunnerThatDoesNotAnswer(t *testing.T) {
	addr := freeAddress(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	if code != 1 || !strings.Contains(stdout, "  deno: "+addr+", unreachable: ") || !strings.Contains(stderr, "runners.deno is "+addr+": unreachable") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 1 with the runner reported unreachable", code, stdout, stderr)
	}
}

func TestInspectRefusesALanguageNoRunnerCanRun(t *testing.T) {
	withoutPython(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, stderr := runCLI("inspect", "--config", cfg, "--language", "python")

	if code != 3 || stdout != "" || !strings.Contains(stderr, "inspect cannot use the selected language: python cannot run") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 3 and the language refused", code, stdout, stderr)
	}
}

func TestRunWithConfigRunsTheScriptInTheRunnerServiceTheConfigurationNames(t *testing.T) {
	denotest.Require(t)
	addr := startRunnerService(t, "deno")
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")
	script := writeTemp(t, t.TempDir(), "count.ts", `const r = await list_items({status: "open"}); return r.items.length;`)

	code, stdout, stderr := runCLI("run", "--config", cfg, "--language", "typescript", script)

	if code != 0 || decodeResult(t, []byte(stdout))["result"] != float64(2) {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and result 2", code, stdout, stderr)
	}
}

func TestAConfigurationRunnerAddressThatIsNotHostAndPortIsAUsageError(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  python: not-an-address\n")

	code, _, stderr := runCLI("check", "--config", cfg)

	if code != 2 || !strings.Contains(stderr, `runners.python: "not-an-address" must be "local" or the host:port of a runner service`) {
		t.Fatalf("code=%d stderr=%q, want 2 naming runners.python", code, stderr)
	}
}
