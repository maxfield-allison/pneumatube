package server_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const (
	savedScriptAsFunctionHint = `script_docs_probe is a saved script, not a function. Run it in a separate execute tool call: {"script": "script_docs_probe", "arguments": {...}}, with no code.`
	scriptNotANameMessage     = "`script` takes a saved script's name; put code in `code`, or use search to find a saved script"
	scriptUnavailableMessage  = "saved script is unavailable in this profile; use search"
	mixedExecuteMessage       = "supply code with optional language, or script with arguments"
)

// runIn executes code in the given language and returns the reply.
func runIn(t *testing.T, session *mcp.ClientSession, language, code string) server.ExecuteReply {
	t.Helper()
	return callSaved(t, session, map[string]any{"code": code, "language": language})
}

func TestASavedScriptCalledAsAFunctionGetsTheHintThatRunsIt(t *testing.T) {
	scripts := loadDocsScript(t, pinnedDocs)
	h := start(t, setup{withDeno: true, withPython: true, profiles: []profileSetup{
		{name: "offered", scripts: scripts},
		{name: "hidden", scripts: scripts, policy: policy.Config{Deny: []string{"script_*"}}},
		{name: "unavailable", scripts: scripts, policy: policy.Config{Deny: []string{"legacy_search_docs"}}},
	}})
	offered := h.connectProfile(t, "offered", "")

	for language, code := range map[string]string{
		"typescript": "return await " + docsScript + "({});",
		"javascript": "return await " + docsScript + "({});",
		"python":     "return await " + docsScript + "()",
	} {
		t.Run(language, func(t *testing.T) {
			got := runIn(t, offered, language, code)
			if got.OK || got.Error == nil || got.Error.Hint != savedScriptAsFunctionHint {
				t.Errorf("offered: error = %+v, want the saved-script hint", got.Error)
			}
			unknown := runIn(t, offered, language, strings.ReplaceAll(code, docsScript, "script_no_such_one"))
			want := "script_no_such_one is not defined or not available here; "
			if unknown.Error == nil || !strings.HasPrefix(unknown.Error.Hint, want) {
				t.Errorf("unknown name: error = %+v, want hint starting %q", unknown.Error, want)
			}
			// A script the profile does not offer reads like any other unknown name.
			for _, profile := range []string{"hidden", "unavailable"} {
				got := runIn(t, h.connectProfile(t, profile, ""), language, code)
				want := docsScript + " is not defined or not available here; "
				if got.Error == nil || !strings.HasPrefix(got.Error.Hint, want) || strings.Contains(got.Error.Hint, "saved script") {
					t.Errorf("%s: error = %+v, want the unknown-name hint", profile, got.Error)
				}
			}
		})
	}
}

func TestAScriptValueThatIsNotANameSaysWhereCodeGoesWithoutRepeatingIt(t *testing.T) {
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, pinnedDocs)})
	session := h.connect(t, "")
	const marker = "do_not_echo"
	oneLine := "return " + marker + ";"
	long := strings.Repeat("const "+marker+" = 1;\n", 500)

	for name, tc := range map[string]struct {
		args     map[string]any
		wantType string
		want     string
	}{
		"code":                {map[string]any{"script": oneLine}, "script_unavailable", scriptNotANameMessage},
		"long multi-line":     {map[string]any{"script": long}, "script_unavailable", scriptNotANameMessage},
		"name then a newline": {map[string]any{"script": "script_" + marker + "\nreturn 1;"}, "script_unavailable", scriptNotANameMessage},
		"code with arguments": {map[string]any{"script": oneLine, "arguments": map[string]any{}}, "script_unavailable", scriptNotANameMessage},
		"code with language":  {map[string]any{"script": long, "language": "typescript"}, "invalid_execute", scriptNotANameMessage},
		"unknown name":        {map[string]any{"script": "script_" + marker}, "script_unavailable", scriptUnavailableMessage},
		"name with language":  {map[string]any{"script": docsScript, "language": "typescript"}, "invalid_execute", mixedExecuteMessage},
		"code in both fields": {map[string]any{"script": oneLine, "code": oneLine}, "invalid_execute", mixedExecuteMessage},
	} {
		t.Run(name, func(t *testing.T) {
			res := call(t, session, "execute", tc.args)
			body := text(t, res)
			var got server.ExecuteReply
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if got.OK || got.Error == nil || got.Error.Type != tc.wantType || got.Error.Message != tc.want || got.Error.Retry != "no" {
				t.Fatalf("error = %+v, want type %s, retry no and message %q", got.Error, tc.wantType, tc.want)
			}
			if whole := body + fmt.Sprint(res.StructuredContent); strings.Contains(whole, marker) {
				t.Errorf("reply repeats the submitted value: %s", whole)
			}
		})
	}
	if strings.Contains(h.logs.String(), marker) {
		t.Error("a log line holds the submitted script value")
	}
}
