package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func TestProfileInstructionsListsEachSavedScriptWithTheFirstSentenceOfItsDescription(t *testing.T) {
	scripts := []scriptlibrary.Entry{
		{Name: "script_a", Description: "Reads A once. Pass ids to narrow it."},
		{Name: "script_b", Description: ""},
	}

	got := server.ProfileInstructions("Intro.\n\n{saved_scripts}\n\nOutro.", scripts, true)

	want := "Intro.\n\n" +
		`Saved scripts already cover common chains. Run one with execute({script: "<name>", arguments: {...}}); describe gives its arguments.` +
		"\n- script_a: Reads A once.\n- script_b\n\nOutro."
	if got != want {
		t.Fatalf("instructions:\n%s\nwant:\n%s", got, want)
	}
}

func TestProfileInstructionsDropsTheMarkerAndItsBlankLineWithoutALibrary(t *testing.T) {
	scripts := []scriptlibrary.Entry{{Name: "script_a", Description: "Reads A."}}

	got := server.ProfileInstructions("Intro.\n\n{saved_scripts}\n\nOutro.", scripts, false)

	if got != "Intro.\n\nOutro." {
		t.Fatalf("instructions = %q, want %q", got, "Intro.\n\nOutro.")
	}
}

func TestProfileInstructionsCutsALongFirstSentence(t *testing.T) {
	long := strings.Repeat("word ", 60) + "end."

	got := server.ProfileInstructions("{saved_scripts}", []scriptlibrary.Entry{{Name: "script_a", Description: long}}, true)

	_, summary, found := strings.Cut(got, "- script_a: ")
	if !found {
		t.Fatalf("no line for script_a:\n%s", got)
	}
	if len([]rune(summary)) > 160 || !strings.HasSuffix(summary, "…") {
		t.Fatalf("summary is %d runes, ends %q; want at most 160 ending in an ellipsis", len([]rune(summary)), summary[len(summary)-8:])
	}
}

func TestProfileInstructionsLeavesATextWithoutTheMarkerAsItIs(t *testing.T) {
	got := server.ProfileInstructions("Use execute for chains.", []scriptlibrary.Entry{{Name: "script_a"}}, true)

	if got != "Use execute for chains." {
		t.Fatalf("instructions = %q", got)
	}
}

func TestAConnectingClientReceivesTheDefaultInstructionsWithTheSavedScripts(t *testing.T) {
	h := start(t, setup{scripts: loadDocsScript(t, pinnedDocs)})

	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
			transport := &mcp.StreamableClientTransport{Endpoint: h.url, DisableStandaloneSSE: true}
			session, err := client.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })

			got := session.InitializeResult().Instructions
			for _, want := range []string{"Decide again at the second read.", "- " + docsScript + ": Search the docs once."} {
				if !strings.Contains(got, want) {
					t.Errorf("instructions lack %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestAnEmptyConfiguredTextSendsNoInstructions(t *testing.T) {
	empty := ""
	h := start(t, setup{instructions: &empty})

	if got := h.connect(t, "").InitializeResult().Instructions; got != "" {
		t.Fatalf("instructions = %q, want none", got)
	}
}

func TestAPinnedRecipeDisappearsFromDiscoveryAfterRefreshAndReturnsWithItsDependency(t *testing.T) {
	custom := "Find the information you need.\n\n{saved_scripts}\n\nReturn the result."
	h := start(t, setup{withDeno: true, scripts: loadDocsScript(t, pinnedDocs), instructions: &custom})
	connected := h.connect(t, "")
	assertSavedRecipeDiscovery(t, connected, "search docs", docsScript, true)

	lister := &scriptedLister{outcomes: []listOutcome{{tools: withoutDocsTool(h.tools)}, {tools: h.tools}}}
	if err := h.srv.Refresh(t.Context(), lister); err != nil {
		t.Fatal(err)
	}
	fresh := h.connect(t, "")
	if got := fresh.InitializeResult().Instructions; got != "Find the information you need.\n\nReturn the result." {
		t.Fatalf("fresh instructions with a missing dependency = %q", got)
	}
	assertSavedRecipeDiscovery(t, fresh, "search docs", docsScript, false)
	assertSavedRecipeSearch(t, connected, "search docs", docsScript, false)

	if err := h.srv.Refresh(t.Context(), lister); err != nil {
		t.Fatal(err)
	}
	assertSavedRecipeDiscovery(t, h.connect(t, ""), "search docs", docsScript, true)
	assertSavedRecipeSearch(t, connected, "search docs", docsScript, true)
}

func assertSavedRecipeDiscovery(t *testing.T, session *mcp.ClientSession, query, name string, want bool) {
	t.Helper()
	instructions := session.InitializeResult().Instructions
	if strings.Contains(instructions, "- "+name) != want || strings.Contains(instructions, "Saved scripts already cover") != want {
		t.Errorf("instructions should advertise %s = %t, got %q", name, want, instructions)
	}
	assertSavedRecipeSearch(t, session, query, name, want)
}

func assertSavedRecipeSearch(t *testing.T, session *mcp.ClientSession, query, name string, want bool) {
	t.Helper()
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == "search" })
	if index < 0 {
		t.Fatal("tools/list is missing search")
	}
	if got := listed.Tools[index].Description; strings.Contains(got, "saved recipes") != want {
		t.Errorf("search description should advertise recipes = %t, got %q", want, got)
	}
	index = slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == "execute" })
	if index < 0 {
		t.Fatal("tools/list is missing execute")
	}
	if got := listed.Tools[index].Description; strings.Contains(got, "Saved: use script") != want {
		t.Errorf("execute description should advertise saved scripts = %t, got %q", want, got)
	}
	got := text(t, call(t, session, "search", map[string]any{"query": query}))
	if strings.Contains(got, name) != want || strings.Contains(got, "Saved script via execute(script, arguments)") != want {
		t.Errorf("search should return %s = %t, got %q", name, want, got)
	}
}
