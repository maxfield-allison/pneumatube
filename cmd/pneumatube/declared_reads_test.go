package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// startFakeWithDestructiveTool serves the fake plus purge_cache, a tool its upstream marks
// destructive, so that a reads pattern can name something it must not make a read.
func startFakeWithDestructiveTool(t *testing.T) string {
	t.Helper()
	server := fakemcp.NewServer(fakemcp.Options{})
	yes := true
	server.AddTool(&mcp.Tool{
		Name: "purge_cache", Description: "Purge the cache.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &yes},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "purged"}}}, nil
	})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL
}

func TestCheckReportsReadsByDeclarationAndWhatThePatternsDidNotDo(t *testing.T) {
	cfg := writeConfig(t, startFakeWithDestructiveTool(t),
		"policy:\n  reads: [create_item, \"purge_*\", \"ghost_*\"]\n  allow_writes: [\"create_*\"]\n")

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := `visible to a model: 20
hidden by policy: 1
  read-only default (not in allow_writes): 1 (purge_cache)
reads by declaration (policy.reads): 1
  warning: reads pattern "ghost_*" matches no function
  warning: purge_cache matched a reads pattern and was left as a write: the upstream marks the tool destructive
  warning: create_item is in reads and allow_writes; reads decides its class
`
	if code != 0 || stderr != "" || !strings.Contains(stdout, want) {
		t.Fatalf("code=%d stderr=%q stdout=\n%s\nwant it to contain\n%s", code, stderr, stdout, want)
	}
}

func TestCheckSaysNothingAboutReadsWhenNoPatternIsConfigured(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	_, stdout, _ := runCLI("check", "--config", cfg)

	if strings.Contains(stdout, "reads by declaration") {
		t.Fatalf("stdout =\n%s\nwant no reads line without a reads pattern", stdout)
	}
}

func TestCheckListsTheReadsOfEachProfileUnderItsCounts(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "profiles:\n  reader:\n    policy:\n      reads: [create_item]\n")

	_, stdout, _ := runCLI("check", "--config", cfg)

	want := "profiles:\n" +
		"  default: 19 functions visible, 1 hidden; default language typescript, stubs full\n" +
		"  reader: 20 functions visible, 0 hidden; default language typescript, stubs full\n" +
		"    reads by declaration (policy.reads): 1\n" +
		"runners:\n"
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout =\n%s\nwant it to contain\n%s", stdout, want)
	}
}

func TestInspectShowsADeclaredReadAndDoesNotCallItReadOnly(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "policy:\n  reads: [create_item]\n")

	code, stdout, _ := runCLI("inspect", "--config", cfg, "--describe", "create_item")

	lower := strings.ToLower(stdout)
	if code != 0 || !strings.Contains(stdout, "create_item") || strings.Contains(lower, "read-only") || strings.Contains(lower, "readonly") {
		t.Fatalf("code=%d stdout=\n%s\nwant create_item described with no read-only claim", code, stdout)
	}
}
