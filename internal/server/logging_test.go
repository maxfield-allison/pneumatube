package server_test

import (
	"strings"
	"testing"
)

// The hash of exactly the script below, from sha256sum.
const loggedScript = `const r = await list_items({status: "open"});
const u = await get_user({id: r.items[0].owner_id});
return {title: r.items[0].title, owner: u.name};`

const loggedScriptSHA256 = "0755c1e6b403063944bd422b37540605ca1e24c6aa2e28023eaa4d8faaf10eb9"

func TestOneRunLogsAScriptLineAndACallLinePerNestedCall(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	execute(t, session, loggedScript)

	scripts := h.logs.linesWithMsg(t, "script")
	calls := h.logs.linesWithMsg(t, "call")
	if len(scripts) != 1 || len(calls) != 2 {
		t.Fatalf("got %d script lines and %d call lines, want 1 and 2:\n%s", len(scripts), len(calls), h.logs.String())
	}
	script := scripts[0]
	if script["code_sha256"] != loggedScriptSHA256 || script["language"] != "typescript" || script["outcome"] != "ok" ||
		script["calls"] != float64(2) || script["result_bytes"] != float64(len(`{"owner":"Ann","title":"Fix login redirect"}`)) ||
		script["result_truncated"] != false || script["logs_truncated"] != false {
		t.Errorf("script line = %v, want the hash, language, outcome, 2 calls and the result size", script)
	}
	if id, _ := script["request_id"].(string); len(id) != 16 || calls[0]["request_id"] != id || calls[1]["request_id"] != id {
		t.Errorf("request ids: script %v, calls %v and %v, want one shared 16-character id", script["request_id"], calls[0]["request_id"], calls[1]["request_id"])
	}
	if calls[0]["function"] != "list_items" || calls[0]["tool"] != "list_items" || calls[0]["origin"] != "fake/list_items#1" || calls[0]["outcome"] != "ok" ||
		calls[1]["function"] != "get_user" || calls[1]["origin"] != "fake/get_user#2" {
		t.Errorf("call lines = %v, want list_items then get_user with their origins", calls)
	}
	if _, ok := calls[0]["duration_ms"].(float64); !ok || calls[0]["bytes"] == nil {
		t.Errorf("call line = %v, want a duration and a byte count", calls[0])
	}
}

func TestLogsHoldNoCodeArgumentsResultsOrHeaderValuesUnlessDebugPayloadsIsOn(t *testing.T) {
	h := start(t, setup{withDeno: true, token: inboundToken})
	session := h.connect(t, inboundToken)

	execute(t, session, `const t = await echo({text: "private-argument-text"}); return "result:" + t;`)

	logs := h.logs.String()
	for _, secretText := range []string{"private-argument-text", "echo: private", "result:", "await echo", upstreamSecret, inboundToken} {
		if strings.Contains(logs, secretText) {
			t.Errorf("the logs contain %q:\n%s", secretText, logs)
		}
	}
	if len(h.logs.linesWithMsg(t, "script")) != 1 {
		t.Fatalf("logs lack the script line:\n%s", logs)
	}
}

func TestDebugPayloadsAddsCodeArgumentsAndResultsAndWarnsOnceAtStartup(t *testing.T) {
	h := start(t, setup{withDeno: true, debug: true})
	session := h.connect(t, "")

	execute(t, session, `return await echo({text: "private-argument-text"});`)

	warnings := h.logs.linesWithMsg(t, "debug_payloads is on: script code, call arguments and call results will appear in the logs")
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" {
		t.Fatalf("startup warnings = %v, want exactly one WARN line", warnings)
	}
	logs := h.logs.String()
	for _, want := range []string{"await echo", `private-argument-text`, "echo: private-argument-text"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %q with debug payloads on:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, upstreamSecret) {
		t.Errorf("the logs contain the upstream header value even with debug payloads on:\n%s", logs)
	}
}

func TestNoWarningIsLoggedAtStartupWhenDebugPayloadsIsOff(t *testing.T) {
	h := start(t, setup{})

	if got := h.logs.linesWithMsg(t, "debug_payloads is on: script code, call arguments and call results will appear in the logs"); len(got) != 0 {
		t.Fatalf("warnings = %v, want none", got)
	}
}

func TestAScriptThatFailsLogsABoundedOutcomeNotTheErrorText(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	execute(t, session, `throw new Error("private failure text");`)

	script := h.logs.linesWithMsg(t, "script")[0]
	if script["outcome"] != "script_error" || strings.Contains(h.logs.String(), "private failure text") {
		t.Fatalf("script line = %v, want outcome script_error and no error text", script)
	}
}
