package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

func TestRunPrintsVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"version"}, &stdout, &stderr)

	if want := version.Version + "\n"; code != 0 || stdout.String() != want {
		t.Fatalf("code=%d stdout=%q, want 0 and %q", code, stdout.String(), want)
	}
}

func TestRunRejectsUnknownCommandWithUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"bogus"}, &stdout, &stderr)

	if code != 2 || !bytes.Contains(stderr.Bytes(), []byte("Usage: pneumatube")) {
		t.Fatalf("code=%d stderr=%q, want 2 and the usage text", code, stderr.String())
	}
}

func TestRunCommandRejectsBadUsageWithExitTwo(t *testing.T) {
	dir := t.TempDir()
	script := writeTemp(t, dir, "script.ts", `return 1;`)
	badFixture := writeTemp(t, dir, "bad.json", `["not", "an", "object"]`)
	badName := writeTemp(t, dir, "badname.json", `{"List": 1}`)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", []string{"run"}, "--language must be"},
		{"unknown language", []string{"run", "--language", "ruby", script}, "--language must be"},
		{"no script file", []string{"run", "--language", "typescript"}, "expected one script file"},
		{"two script files", []string{"run", "--language", "typescript", script, script}, "expected one script file"},
		{"zero timeout", []string{"run", "--language", "typescript", "--timeout", "0s", script}, "--timeout must be"},
		{"unknown flag", []string{"run", "--language", "typescript", "--bogus", script}, "flag provided but not defined"},
		{"runner with config", []string{"run", "--runner", "localhost:7600", script, "--config", "pneumatube.yaml"}, "--runner cannot be used with --config. Set runners.deno or runners.python in the file."},
		{"empty runner with config", []string{"run", "--config", "pneumatube.yaml", script, "--runner="}, "--runner cannot be used with --config. Set runners.deno or runners.python in the file."},
		{"empty fixture with config", []string{"run", "--config", "pneumatube.yaml", script, "--fixture="}, "--config and --fixture cannot be used together"},
		{"empty replay with config", []string{"run", "--config", "pneumatube.yaml", script, "--replay="}, "--replay cannot be combined with --config"},
		{"missing script", []string{"run", "--language", "typescript", filepath.Join(dir, "absent.ts")}, "reading the script"},
		{"missing fixture", []string{"run", "--language", "typescript", "--fixture", filepath.Join(dir, "absent.json"), script}, "reading the fixture"},
		{"fixture that is not an object", []string{"run", "--language", "typescript", "--fixture", badFixture, script}, "must be a JSON object"},
		{"fixture with an invalid function name", []string{"run", "--language", "typescript", "--fixture", badName, script}, `function name "List"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run(context.Background(), tt.args, &stdout, &stderr)

			if code != 2 || !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 with %q on stderr", code, stdout.String(), stderr.String(), tt.want)
			}
		})
	}
}

func TestRunCommandPrintsTheResultOfAScriptThatCallsFixtureFunctions(t *testing.T) {
	denotest.Require(t)
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "tools.json", `{"list_issues": [{"id": 1, "state": "opened"}, {"id": 2, "state": "closed"}], "get_user": {"name": "ann"}}`)
	script := writeTemp(t, dir, "script.ts", `
const issues: { id: number; state: string }[] = await list_issues({ state: "opened" });
const user = await get_user({ id: 1 });
console.log("found", issues.length);
return { opened: issues.filter((i) => i.state === "opened").map((i) => i.id), owner: user.name };
`)
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", "--language", "typescript", "--fixture", fixture, script}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0", code, stdout.String(), stderr.String())
	}
	got := decodeResult(t, stdout.Bytes())
	if got["ok"] != true || string(mustMarshal(t, got["result"])) != `{"opened":[1],"owner":"ann"}` {
		t.Fatalf("result = %s, want ok with the computed value", stdout.String())
	}
	if string(mustMarshal(t, got["logs"])) != `["found 2"]` {
		t.Fatalf("logs = %s, want the console line", mustMarshal(t, got["logs"]))
	}
}

func TestRunCommandExitsOneWhenTheScriptFails(t *testing.T) {
	denotest.Require(t)
	script := writeTemp(t, t.TempDir(), "script.js", "const x = 1;\nthrow new TypeError(\"bad input\");\n")
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", "--language", "javascript", script}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("code=%d stderr=%s, want 1", code, stderr.String())
	}
	got := decodeResult(t, stdout.Bytes())
	if got["ok"] != false || string(mustMarshal(t, got["error"])) != `{"line":2,"message":"bad input","type":"TypeError"}` {
		t.Fatalf("result = %s, want a TypeError on line 2", stdout.String())
	}
}

func TestRunCommandStopsAScriptAtTheTimeoutFlag(t *testing.T) {
	denotest.Require(t)
	script := writeTemp(t, t.TempDir(), "script.ts", `while (true) {}`)
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", "--language", "typescript", "--timeout", "500ms", script}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("code=%d stderr=%s, want 1", code, stderr.String())
	}
	got := decodeResult(t, stdout.Bytes())
	errInfo, _ := got["error"].(map[string]any)
	if errInfo["type"] != "timeout" {
		t.Fatalf("result = %s, want a timeout", stdout.String())
	}
}

func TestRunCommandAcceptsFlagsAfterTheScriptFile(t *testing.T) {
	denotest.Require(t)
	script := writeTemp(t, t.TempDir(), "script.ts", `return "ok";`)
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", script, "--language", "typescript"}, &stdout, &stderr)

	if code != 0 || decodeResult(t, stdout.Bytes())["result"] != "ok" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and result ok", code, stdout.String(), stderr.String())
	}
}

func writeTemp(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodeResult(t *testing.T, out []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, out)
	}
	return got
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
