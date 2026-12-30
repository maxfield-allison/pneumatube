package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

func TestServeDirectToolsAreOptInPerProfileAndWritesAreExact(t *testing.T) {
	denotest.Require(t)
	upstream := mcp.NewServer(&mcp.Implementation{Name: "synthetic-direct", Version: "1"}, nil)
	var readCalls, writeCalls, failedCalls atomic.Int32
	schema := map[string]any{"type": "object"}
	upstream.AddTool(&mcp.Tool{Name: "read", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		readCalls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "synthetic read"}}}, nil
	})
	upstream.AddTool(&mcp.Tool{Name: "write", InputSchema: schema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		writeCalls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "synthetic write acknowledged"}}}, nil
	})
	upstream.AddTool(&mcp.Tool{Name: "ambiguous", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		failedCalls.Add(1)
		return nil, errors.New("private synthetic transport detail")
	})
	upstream.AddTool(&mcp.Tool{Name: "write-drift", InputSchema: schema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		writeCalls.Add(1)
		return nil, errors.New("noncanonical write reached")
	})
	host := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	defer host.Close()
	cfg := writeConfig(t, host.URL, `profiles:
  reader:
    direct_tools: [read, ambiguous]
  writer:
    direct_tools: [write, write_drift]
    policy:
      allow_writes: [write, write_drift]
  glob:
    direct_tools: [write]
    policy:
      allow_writes: ["*"]
  denied:
    direct_tools: [read, write]
    policy:
      deny: [read, write]
      allow_writes: [write]
`)
	process := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	endpoint := process.endpoint(t)
	ctx := context.Background()
	connect := func(name string) *mcp.ClientSession {
		url := endpoint
		if name != "default" {
			url = strings.TrimSuffix(endpoint, "/mcp") + "/profiles/" + name + "/mcp"
		}
		return connectClient(t, &mcp.StreamableClientTransport{Endpoint: url, DisableStandaloneSSE: true})
	}
	assertNames := func(session *mcp.ClientSession, want ...string) {
		t.Helper()
		listed, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, tool := range listed.Tools {
			got = append(got, tool.Name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("tools=%v want=%v", got, want)
		}
	}
	assertNames(connect("default"), "search", "describe", "execute")
	reader := connect("reader")
	assertNames(reader, "search", "describe", "execute", "direct_read", "direct_ambiguous")
	res, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "direct_read", Arguments: map[string]any{}})
	if err != nil || res.IsError || readCalls.Load() != 1 {
		t.Fatalf("read=%+v %v calls=%d", res, err, readCalls.Load())
	}
	writer := connect("writer")
	assertNames(writer, "search", "describe", "execute", "direct_write")
	res, err = writer.CallTool(ctx, &mcp.CallToolParams{Name: "direct_write", Arguments: map[string]any{}})
	if err != nil || res.IsError || writeCalls.Load() != 1 {
		t.Fatalf("write=%+v %v calls=%d", res, err, writeCalls.Load())
	}
	assertNames(connect("glob"), "search", "describe", "execute")
	assertNames(connect("denied"), "search", "describe", "execute")
	res, err = reader.CallTool(ctx, &mcp.CallToolParams{Name: "direct_ambiguous", Arguments: map[string]any{}})
	if err != nil || !res.IsError || failedCalls.Load() != 1 || strings.Contains(res.Content[0].(*mcp.TextContent).Text, "private") {
		t.Fatalf("failure=%+v %v calls=%d", res, err, failedCalls.Load())
	}
	if code := process.stopAndWait(t); code != 0 {
		t.Fatalf("serve code=%d stderr=%s", code, process.stderr.String())
	}

	cfg = writeConfig(t, host.URL, "direct_tools: [read]\nprofiles:\n  inherited: {}\n")
	process = startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	endpoint = process.endpoint(t)
	assertNames(connect("default"), "search", "describe", "execute", "direct_read")
	assertNames(connect("inherited"), "search", "describe", "execute")
	if code := process.stopAndWait(t); code != 0 {
		t.Fatalf("serve code=%d", code)
	}
}
