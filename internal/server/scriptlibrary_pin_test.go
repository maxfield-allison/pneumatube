package server_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	docsScript = "script_docs_probe"
	// docsTool is a tool of the fake upstream whose function name differs from its tool name.
	docsTool = "legacy-Search.Docs"
)

// loadDocsScript loads a saved script that calls legacy_search_docs, with the given functions array.
func loadDocsScript(t *testing.T, functions string) []scriptlibrary.Entry {
	t.Helper()
	dir := t.TempDir()
	source := "return { text: await legacy_search_docs({}) };\n"
	if err := os.WriteFile(filepath.Join(dir, "docs.ts"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"version":1,"scripts":[{"name":%q,"description":"Search the docs once.","owner":"test",
		"source":"docs.ts","sha256":"%x","functions":%s,
		"input_schema":{"type":"object","additionalProperties":false},
		"output_schema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}}]}`,
		docsScript, sha256.Sum256([]byte(source)), functions)
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := scriptlibrary.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

const pinnedDocs = `[{"function":"legacy_search_docs","tool":"` + docsTool + `"}]`

// withoutDocsTool returns the harness's tools with the adjusted tool replaced by a clean one of the
// name it adjusts to, which is a different tool that would take over the same function name.
func withoutDocsTool(tools []upstream.Tool) []upstream.Tool {
	swapped := slices.DeleteFunc(slices.Clone(tools), func(tool upstream.Tool) bool { return tool.Name == docsTool })
	return append(swapped, upstream.Tool{
		Name: "legacy_search_docs", HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true},
		InputSchema: map[string]any{"type": "object"},
	})
}

func TestASavedScriptWithAPinnedAdjustedDependencyRunsAgainstTheUpstream(t *testing.T) {
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, pinnedDocs)})
	session := h.connect(t, "")

	reply := callSaved(t, session, map[string]any{"script": docsScript, "arguments": map[string]any{}})

	if !reply.OK || string(reply.Result) != `{"text":"docs: no results"}` || len(reply.Calls) != 1 || reply.Calls[0].Name != "legacy_search_docs" {
		t.Fatalf("reply = %+v, result = %s; want the docs text from one call to legacy_search_docs", reply, reply.Result)
	}
	if lines := h.logs.linesWithMsg(t, "saved script available"); len(lines) != 1 || lines[0]["script"] != docsScript {
		t.Errorf("available lines = %v, want one for %s", lines, docsScript)
	}
	if lines := h.logs.linesWithMsg(t, "saved script unavailable"); len(lines) != 0 {
		t.Errorf("unavailable lines = %v, want none", lines)
	}
}

func TestASavedScriptThatNamesAnAdjustedFunctionWithoutAPinIsUnavailableAndTheLogSaysWhy(t *testing.T) {
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, `["legacy_search_docs"]`)})
	session := h.connect(t, "")

	reply := callSaved(t, session, map[string]any{"script": docsScript, "arguments": map[string]any{}})

	if reply.OK || reply.Error == nil || reply.Error.Type != "script_unavailable" || len(reply.Calls) != 0 {
		t.Fatalf("reply = %+v, want script_unavailable with no calls", reply)
	}
	lines := h.logs.linesWithMsg(t, "saved script unavailable")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["script"] != docsScript ||
		lines[0]["reason"] != `function "legacy_search_docs": name was adjusted and no tool is pinned` {
		t.Fatalf("unavailable lines = %v, want one warning with the reason", lines)
	}
}

func TestTheLogRepeatsAScriptVerdictOnlyWhenARefreshChangesIt(t *testing.T) {
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, pinnedDocs)})
	session := h.connect(t, "")

	h.srv.SetTools(h.tools)
	h.srv.SetTools(withoutDocsTool(h.tools))
	h.srv.SetTools(withoutDocsTool(h.tools))
	h.srv.SetTools(h.tools)

	var got []string
	for _, line := range h.logs.lines(t) {
		switch line["msg"] {
		case "saved script available":
			got = append(got, "available")
		case "saved script unavailable":
			got = append(got, fmt.Sprint(line["reason"]))
		}
	}
	want := []string{
		"available",
		`function "legacy_search_docs": tool name is "legacy_search_docs", not the pinned "legacy-Search.Docs"`,
		"available",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("saved script log lines = %q, want %q", got, want)
	}
	if reply := callSaved(t, session, map[string]any{"script": docsScript, "arguments": map[string]any{}}); !reply.OK {
		t.Fatalf("script did not run once the pinned tool returned: %+v", reply)
	}
}

func TestASavedScriptStopsWhenADifferentToolTakesOverThePinnedFunctionName(t *testing.T) {
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, pinnedDocs)})
	session := h.connect(t, "")
	h.srv.SetTools(withoutDocsTool(h.tools))

	reply := callSaved(t, session, map[string]any{"script": docsScript, "arguments": map[string]any{}})

	if reply.OK || reply.Error == nil || reply.Error.Type != "script_unavailable" || len(reply.Calls) != 0 {
		t.Fatalf("reply = %+v, want script_unavailable with no calls", reply)
	}
}

func TestAProfileWithoutATypeScriptRunnerLogsWhyItsSavedScriptsAreUnavailable(t *testing.T) {
	h := start(t, setup{scripts: loadDocsScript(t, pinnedDocs), languages: []catalogue.Language{catalogue.Python}})

	assertSavedRecipeDiscovery(t, h.connect(t, ""), "search docs", docsScript, false)

	lines := h.logs.linesWithMsg(t, "saved script unavailable")

	if len(lines) != 1 || lines[0]["reason"] != "TypeScript cannot run" {
		t.Fatalf("unavailable lines = %v, want one saying TypeScript cannot run", lines)
	}
}
