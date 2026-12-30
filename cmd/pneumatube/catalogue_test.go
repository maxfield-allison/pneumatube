package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

const cliSecret = "cli-test-secret-9f8e7d6c"

// startFake serves the fake MCP server, behind a header check when requireHeader is set.
func startFake(t *testing.T, requireHeader string) string {
	t.Helper()
	h := fakemcp.Handler(fakemcp.Options{})
	if requireHeader != "" {
		h = fakemcp.RequireHeader("X-Test-Token", requireHeader, h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL
}

// writeConfig writes a configuration that sends X-Test-Token from CLI_TEST_TOKEN.
func writeConfig(t *testing.T, url, extra string) string {
	t.Helper()
	t.Setenv("CLI_TEST_TOKEN", cliSecret)
	return writeTemp(t, t.TempDir(), "pneumatube.yaml", "upstream:\n  name: demo\n  url: "+url+"\n  headers:\n    X-Test-Token:\n      env: CLI_TEST_TOKEN\n"+extra)
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCheckReportsToolCountAndAdjustedNames(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := `configuration: ok
upstream "demo": connected to fake-mcp 0.1.0
tools: 20 functions from 20 listed
visible to a model: 19
hidden by policy: 1
  read-only default (not in allow_writes): 1 (create_item)
adjusted names: 2
  "legacy-Search.Docs" -> legacy_search_docs (characters changed)
  "print" -> print_tool (reserved name)
`
	// The runners section that follows depends on what this machine has installed.
	if code != 0 || !strings.HasPrefix(stdout, want+"runners:\n") || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 0 and %q then the runners report", code, stdout, stderr, want)
	}
}

func TestCheckNamesTheMissingConfigurationValueAndExitsTwo(t *testing.T) {
	cfg := writeTemp(t, t.TempDir(), "c.yaml", "upstream:\n  name: demo\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	if code != 2 || stdout != "" || !strings.Contains(stderr, "upstream.url is required") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and a message naming upstream.url", code, stdout, stderr)
	}
}

func TestCheckExitsOneWithAPlainMessageWhenTheUpstreamIsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	cfg := writeConfig(t, url, "limits:\n  connect_timeout: 2s\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	if code != 1 || stdout != "" || !strings.Contains(stderr, "check failed: connecting to the upstream \"demo\"") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 1 and a plain connection failure", code, stdout, stderr)
	}
}

func TestCheckAndInspectDoNotPrintHeaderValuesFromConfiguration(t *testing.T) {
	good := writeConfig(t, startFake(t, cliSecret), "")
	rejected := writeConfig(t, startFake(t, "a-different-value"), "")
	var all strings.Builder
	for _, args := range [][]string{
		{"check", "--config", good},
		{"inspect", "--config", good},
		{"inspect", "--config", good, "--search", "item", "--describe", "list_items"},
		{"check", "--config", rejected},
		{"inspect", "--config", rejected},
	} {
		code, stdout, stderr := runCLI(args...)
		all.WriteString(stdout + stderr)
		_ = code // exit codes are checked in their own tests; this one only reads the output
	}

	if strings.Contains(all.String(), cliSecret) {
		t.Fatalf("the header value appeared in command output:\n%s", all.String())
	}
	if !strings.Contains(all.String(), "check failed") {
		t.Fatalf("the rejected-header runs did not fail as expected:\n%s", all.String())
	}
}

func TestInspectWithoutFlagsShowsTheCountAndTheFirstPage(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, stderr := runCLI("inspect", "--config", cfg)

	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q, want 0", code, stderr)
	}
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if lines[0] != "19 functions" || !strings.HasPrefix(lines[1], "always_fails({}) - ") || len(lines) != 12 {
		t.Fatalf("stdout =\n%s\nwant the count, ten signatures and the paging note", stdout)
	}
	if lines[11] != "Showing 10 of 19 functions in name order. Search with keywords to narrow them." {
		t.Fatalf("last line = %q, want the paging note", lines[11])
	}
}

func TestInspectSearchShowsWhatTheSearchToolReturns(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, _ := runCLI("inspect", "--config", cfg, "--search", "user")

	want := "get_user({ id: number }) - Look up one user by id.\n"
	if code != 0 || stdout != want {
		t.Fatalf("code=%d stdout=%q, want %q", code, stdout, want)
	}
}

func TestInspectSearchHonoursTheLimitFlag(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	_, stdout, _ := runCLI("inspect", "--config", cfg, "--search", "tool", "--limit", "2")

	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[2], "Showing 2 of ") {
		t.Fatalf("stdout =\n%s\nwant two signatures and a paging note", stdout)
	}
}

func TestInspectDescribeShowsStubsInTheChosenLanguage(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, _ := runCLI("inspect", "--config", cfg, "--language", "python", "--describe", "get_user,get_usr")

	want := `# Call these with keyword arguments, for example: await name(key=value).

async def get_user(*, id: int) -> Any:
    """Look up one user by id. Returns the user as JSON text.

    Args:
        id: The user id.

    Returns:
        shape not declared; return a small slice first to see it.
    """

# unknown function "get_usr"; did you mean get_user?
`
	if code != 0 || stdout != want {
		t.Fatalf("code=%d stdout=\n%s\nwant\n%s", code, stdout, want)
	}
}

func TestInspectUsesTheConfiguredDefaultLanguage(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: python\n")

	_, stdout, _ := runCLI("inspect", "--config", cfg, "--search", "echo")

	if want := "echo(text: str) - Return the given text with a prefix.\n"; stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestInspectRejectsAnUnknownLanguageWithExitTwo(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, _, stderr := runCLI("inspect", "--config", cfg, "--language", "cobol")

	if code != 2 || !strings.Contains(stderr, `unknown language "cobol"`) {
		t.Fatalf("code=%d stderr=%q, want 2 and the language named", code, stderr)
	}
}

func TestCheckAndInspectRequireAConfigFlag(t *testing.T) {
	for _, command := range []string{"check", "inspect"} {
		code, _, stderr := runCLI(command)

		if code != 2 || !strings.Contains(stderr, "needs --config") {
			t.Errorf("%s: code=%d stderr=%q, want 2 and a usage message", command, code, stderr)
		}
	}
}

func TestRunWithConfigJoinsTwoUpstreamResultsInATypeScriptScript(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	script := writeTemp(t, t.TempDir(), "join.ts", `
const listed: { items: { title: string; owner_id: number }[] } = await list_items({ status: "open" });
const joined: string[] = [];
for (const it of listed.items) {
  const user = await get_user({ id: it.owner_id });
  joined.push(it.title + " -> " + user.name);
}
return joined;
`)

	code, stdout, stderr := runCLI("run", "--config", cfg, "--language", "typescript", script)

	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0", code, stdout, stderr)
	}
	got := decodeResult(t, []byte(stdout))
	if string(mustMarshal(t, got["result"])) != `["Fix login redirect -\u003e Ann","Update the guide -\u003e Ann"]` {
		t.Fatalf("result = %s, want both titles joined to their owner", mustMarshal(t, got["result"]))
	}
	calls := string(mustMarshal(t, got["calls"]))
	for _, want := range []string{`"origin":"demo/list_items#1"`, `"origin":"demo/get_user#2"`, `"origin":"demo/get_user#3"`} {
		if !strings.Contains(calls, want) {
			t.Errorf("calls %s lack %s", calls, want)
		}
	}
	if _, old := got["call_origins"]; old {
		t.Errorf("the output has call_origins, want the execute tool's reply, which carries each origin in calls")
	}
	if strings.Contains(string(mustMarshal(t, got["result"])), "demo/") || strings.Contains(stdout, cliSecret) {
		t.Fatalf("the result carries an origin id or the output carries the header value:\n%s", stdout)
	}
}

func TestRunWithConfigLetsAScriptCatchAToolErrorAndATimeout(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  call_timeout: 400ms\n")
	script := writeTemp(t, t.TempDir(), "catch.js", `
const caught = [];
try { await always_fails({}); } catch (e) { caught.push(e.message); }
try { await slow_tool({ ms: 1500 }); } catch (e) { caught.push(e.message); }
return caught;
`)

	code, stdout, stderr := runCLI("run", "--config", cfg, "--language", "javascript", script)

	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0", code, stdout, stderr)
	}
	got := decodeResult(t, []byte(stdout))
	if string(mustMarshal(t, got["result"])) != `["backend exploded: code 42","slow_tool timed out after 400ms"]` {
		t.Fatalf("result = %s, want the tool's message and the timeout message", mustMarshal(t, got["result"]))
	}
}

func TestRunWithConfigUsesTheConfiguredDefaultLanguage(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: javascript\n")
	script := writeTemp(t, t.TempDir(), "echo.js", `return await echo({ text: "hi" });`)

	code, stdout, stderr := runCLI("run", "--config", cfg, script)

	if code != 0 || decodeResult(t, []byte(stdout))["result"] != "echo: hi" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and the echo", code, stdout, stderr)
	}
}

func TestRunRejectsAConfigTogetherWithAFixture(t *testing.T) {
	dir := t.TempDir()
	script := writeTemp(t, dir, "s.ts", `return 1;`)
	fixture := writeTemp(t, dir, "f.json", `{}`)

	code, _, stderr := runCLI("run", "--config", "c.yaml", "--fixture", fixture, "--language", "typescript", script)

	if code != 2 || !strings.Contains(stderr, "--config and --fixture cannot be used together") {
		t.Fatalf("code=%d stderr=%q, want 2 and the conflict named", code, stderr)
	}
}

func TestCheckSaysWhichRuleHidesEachFunction(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "policy:\n  allow: [\"list_*\", \"get_*\", create_item]\n  deny: [get_user]\n  allow_writes: [create_item]\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := `visible to a model: 2
hidden by policy: 18
  deny list: 1 (get_user)
  not in the allow list: 17 (always_fails, echo, filler_tool_01, filler_tool_02, filler_tool_03, filler_tool_04, filler_tool_05, filler_tool_06, filler_tool_07, filler_tool_08 and 7 more)
`
	if code != 0 || stderr != "" || !strings.Contains(stdout, want) {
		t.Fatalf("code=%d stderr=%q stdout=\n%s\nwant it to contain\n%s", code, stderr, stdout, want)
	}
}

func TestInspectHidesAWriteFunctionUnlessAllowWritesNamesIt(t *testing.T) {
	url := startFake(t, cliSecret)
	hidden := writeConfig(t, url, "")
	exposed := writeConfig(t, url, "policy:\n  allow_writes: [create_item]\n")

	_, hiddenSearch, _ := runCLI("inspect", "--config", hidden, "--search", "create")
	_, hiddenDescribe, _ := runCLI("inspect", "--config", hidden, "--describe", "create_item")
	_, exposedSearch, _ := runCLI("inspect", "--config", exposed, "--search", "create")

	if strings.Contains(hiddenSearch, "create_item") || !strings.Contains(hiddenDescribe, `unknown function "create_item"`) {
		t.Errorf("hidden: search=%q describe=%q, want create_item absent and unknown", hiddenSearch, hiddenDescribe)
	}
	if !strings.HasPrefix(exposedSearch, "create_item(") {
		t.Errorf("exposed search = %q, want create_item listed", exposedSearch)
	}
}

func TestRunWithConfigCannotCallAFunctionThePolicyHides(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	script := writeTemp(t, t.TempDir(), "write.js", `
try { await create_item({ title: "x" }); return "created"; } catch (e) { return e.name; }
`)

	code, stdout, stderr := runCLI("run", "--config", cfg, "--language", "javascript", script)

	if code != 0 || decodeResult(t, []byte(stdout))["result"] != "ReferenceError" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and a ReferenceError", code, stdout, stderr)
	}
}

func TestCheckReportsHintsAndWarnsAboutOnesThatMatchNoFunction(t *testing.T) {
	hints := writeTemp(t, t.TempDir(), "hints.yaml", "functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n  removed_tool:\n    returns: x\n  \"gone_*\":\n    returns: y\n")
	cfg := writeConfig(t, startFake(t, cliSecret), "hints_file: "+hints+"\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := "hints: 3 from " + hints + ", 2 match no function\n  warning: hint \"gone_*\" matches no function\n  warning: hint \"removed_tool\" matches no function\n"
	if code != 0 || !strings.Contains(stdout, want) || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 0 and the hints report %q", code, stdout, stderr, want)
	}
}

func TestCheckFailsAsAUsageErrorWhenTheHintsFileIsMalformed(t *testing.T) {
	hints := writeTemp(t, t.TempDir(), "hints.yaml", "functions:\n  get_user:\n    returns: x\n    kind: xml\n")
	cfg := writeConfig(t, startFake(t, cliSecret), "hints_file: "+hints+"\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	if code != 2 || stdout != "" || !strings.Contains(stderr, "hints_file "+hints) || !strings.Contains(stderr, `kind "xml" must be text, json or object`) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and the file and problem named", code, stdout, stderr)
	}
}

func TestInspectDescribeFormatCompactOverridesTheConfiguredStubs(t *testing.T) {
	hints := writeTemp(t, t.TempDir(), "hints.yaml", "functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n")
	cfg := writeConfig(t, startFake(t, cliSecret), "hints_file: "+hints+"\n")

	code, stdout, _ := runCLI("inspect", "--config", cfg, "--language", "python", "--describe", "get_user", "--format", "compact")
	fullCode, full, _ := runCLI("inspect", "--config", cfg, "--language", "python", "--describe", "get_user")

	want := `# Call these with keyword arguments, for example: await name(key=value).
get_user(id: int) -> json: { id, name } - Look up one user by id.
# Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if code != 0 || stdout != want {
		t.Errorf("code=%d stdout=\n%s\nwant\n%s", code, stdout, want)
	}
	if fullCode != 0 || !strings.Contains(full, "Returns:\n        json: { id, name }\n") {
		t.Errorf("code=%d full stdout=\n%s\nwant the hint under Returns", fullCode, full)
	}
}

func TestInspectRefusesAnUnknownFormat(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, _, stderr := runCLI("inspect", "--config", cfg, "--describe", "get_user", "--format", "tiny")

	if code != 2 || !strings.Contains(stderr, `--format: unknown format "tiny": use full or compact`) {
		t.Fatalf("code=%d stderr=%q, want 2 and the format named", code, stderr)
	}
}

func TestTheExampleHintsFileLoadsAndMatchesTheBundledFake(t *testing.T) {
	abs, err := filepath.Abs(filepath.Join("..", "..", "deploy", "hints.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := writeConfig(t, startFake(t, cliSecret), "hints_file: "+abs+"\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	if want := "hints: 4 from " + abs + ", 0 match no function\n"; code != 0 || !strings.Contains(stdout, want) || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 0 and %q", code, stdout, stderr, want)
	}
}
