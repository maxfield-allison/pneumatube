package main

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

func TestRunWithConfigPrintsTheReplyTheExecuteToolWouldSendWithItsRepairFields(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	script := writeTemp(t, t.TempDir(), "typo.ts", "const r = await list_item({ status: \"open\" });\nreturn r;\n")

	code, stdout, stderr := runCLI("run", "--config", cfg, "--language", "typescript", script)

	if code != 1 {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 1 for a failed script", code, stdout, stderr)
	}
	got := decodeResult(t, []byte(stdout))
	errInfo, _ := got["error"].(map[string]any)
	if got["ok"] != false || errInfo["type"] != "ReferenceError" || errInfo["line"] != 1.0 {
		t.Fatalf("reply = %s, want a ReferenceError on line 1", stdout)
	}
	if errInfo["source"] != `const r = await list_item({ status: "open" });` {
		t.Errorf("error.source = %v, want the failing line", errInfo["source"])
	}
	if want := "list_item is not defined or not available here; did you mean list_items?"; errInfo["hint"] != want {
		t.Errorf("error.hint = %q, want %q", errInfo["hint"], want)
	}
	for _, field := range []string{"logs", "calls", "result_truncated", "logs_truncated"} {
		if _, ok := got[field]; !ok {
			t.Errorf("reply lacks %q, which the execute tool's reply has", field)
		}
	}
}

func TestRunWithConfigNamesTheFailingFunctionAndGivesItsStub(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	script := writeTemp(t, t.TempDir(), "fails.ts", "await always_fails({});\n")

	code, stdout, _ := runCLI("run", "--config", cfg, "--language", "typescript", script)

	errInfo, _ := decodeResult(t, []byte(stdout))["error"].(map[string]any)
	if code != 1 || errInfo["function"] != "always_fails" || !strings.Contains(errInfo["stub"].(string), "declare function always_fails(") ||
		errInfo["source"] != "await always_fails({});" || !strings.Contains(errInfo["message"].(string), "backend exploded: code 42") {
		t.Fatalf("code=%d reply = %s, want the function, its stub, the line and the upstream's message", code, stdout)
	}
}
