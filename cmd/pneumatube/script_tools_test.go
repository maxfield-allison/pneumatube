package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

func TestServeProfileWithOnlyReadyTools(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), `script_library_file: manifest.json
script_tools: [script_docs_pinned]
profiles:
  ready:
    script_library_file: manifest.json
    script_tools: all
    hide_core_tools: true
    direct_tools: [echo]
  discovery:
    script_library_file: manifest.json
`)
	writeLibrary(t, cfg)
	process := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	endpoint := process.endpoint(t)
	connect := func(suffix string) *mcp.ClientSession {
		url := strings.TrimSuffix(endpoint, "/mcp") + suffix + "/mcp"
		return connectClient(t, &mcp.StreamableClientTransport{Endpoint: url, DisableStandaloneSSE: true})
	}
	assertNames := func(session *mcp.ClientSession, want ...string) {
		t.Helper()
		listed, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, tool := range listed.Tools {
			got = append(got, tool.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("tools = %v, want %v", got, want)
		}
	}

	assertNames(connect(""), "describe", "execute", "script_docs_pinned", "search")
	assertNames(connect("/profiles/discovery"), "describe", "execute", "search")
	ready := connect("/profiles/ready")
	assertNames(ready, "direct_echo", "script_docs_pinned")
	const wantInstructions = "Use the tools listed for this profile. Call saved scripts listed as tools by name."
	if got := ready.InitializeResult().Instructions; got != wantInstructions {
		t.Fatalf("instructions = %q, want %q", got, wantInstructions)
	}
	result, err := ready.CallTool(t.Context(), &mcp.CallToolParams{Name: "script_docs_pinned"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(result.StructuredContent)
	if err != nil || result.IsError || string(payload) != "{}" {
		t.Fatalf("script tool result = %+v, %s, %v", result, payload, err)
	}
	for _, hidden := range []string{"search", "describe", "execute"} {
		result, err := ready.CallTool(t.Context(), &mcp.CallToolParams{Name: hidden})
		if err == nil && !result.IsError {
			t.Errorf("%s remains callable on the ready profile: %+v", hidden, result)
		}
	}
	if code := process.stopAndWait(t); code != 0 {
		t.Fatalf("serve code=%d stderr=%s", code, process.stderr.String())
	}
}
