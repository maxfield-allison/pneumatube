package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func TestNamedUpstreamsRouteDuplicatesAndScopeProfiles(t *testing.T) {
	denotest.Require(t)
	t.Setenv("CLI_SERVE_TOKEN", serveToken)
	alpha := namedUpstreamFixture(t, "first")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := writeTemp(t, dir, "pneumatube.yaml", fmt.Sprintf(`upstreams:
  - name: beta
    command: [%q, "-test.run=^TestNamedUpstreamChild$", "--", "--named-upstream-child"]
    watch_changes: false
  - name: alpha
    url: %s
    watch_changes: false
direct_tools: [alpha__get_status]
result_handles: true
observability:
  metrics_listen: "127.0.0.1:0"
server:
  token:
    env: CLI_SERVE_TOKEN
profiles:
  small:
    upstreams: [beta]
    direct_tools: [beta__get_status]
    result_handles: true
`, exe, alpha))
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	url := s.endpoint(t)
	auth := &http.Client{Transport: bearer{serveToken}}
	full := connectClient(t, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: auth, DisableStandaloneSSE: true})
	smallURL := strings.TrimSuffix(url, "/mcp") + server.ProfilePath("small")
	small := connectClient(t, &mcp.StreamableClientTransport{Endpoint: smallURL, HTTPClient: auth, DisableStandaloneSSE: true})

	const mixed = `return [(await alpha__get_status({})).value, (await beta__get_status({})).value];`
	res := callTool(t, full, "execute", map[string]any{"code": mixed})
	if !strings.Contains(res, `"result":["first","second"]`) {
		t.Fatalf("full profile routed tools incorrectly: %s", res)
	}
	res = callTool(t, small, "execute", map[string]any{"code": `return (await beta__get_status({})).value;`})
	if !strings.Contains(res, `"result":"second"`) {
		t.Fatalf("small profile could not call its source: %s", res)
	}
	res = callTool(t, small, "execute", map[string]any{"code": `return (await alpha__get_status({})).value;`})
	if !strings.Contains(res, `"ok":false`) || strings.Contains(res, `"result":"first"`) {
		t.Fatalf("small profile reached another source: %s", res)
	}
	if direct := callTool(t, small, "direct_beta__get_status", map[string]any{}); !strings.Contains(direct, `"value":"second"`) {
		t.Fatalf("direct tool did not route through the profile: %s", direct)
	}
	stored, wire := handleExecute(t, full, mixed, true)
	if !stored.OK || stored.Handle == nil || strings.Contains(wire, "first") || strings.Contains(wire, "second") {
		t.Fatalf("combined source result was not stored privately: %s", wire)
	}
	readCode := fmt.Sprintf(`return (await pneumatube_read_handle({id: %q})).join("/");`, stored.Handle.ID)
	got, wire := handleExecute(t, full, readCode, false)
	if !got.OK || string(got.Result) != `"first/second"` {
		t.Fatalf("same-profile handle lookup failed: %s", wire)
	}
	got, wire = handleExecute(t, small, readCode, false)
	if got.OK || strings.Contains(wire, "first/second") {
		t.Fatalf("scope leaked a handle into the smaller profile: %s", wire)
	}
	metricURL := "http://" + metricsAddress(t, s.stderr.String()) + "/metrics"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, metricURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(io.LimitReader(metrics.Body, 1<<20))
	_ = metrics.Body.Close()
	want := `pneumatube_operations_total{profile="small",language="other",operation="call",outcome="ok"} 1`
	if metrics.StatusCode != http.StatusOK || err != nil || !strings.Contains(string(body), want) {
		t.Fatalf("metrics status=%d err=%v wanted %s in %s", metrics.StatusCode, err, want, body)
	}
	if code := s.stopAndWait(t); code != 0 {
		t.Fatalf("serve exited with %d: %s", code, s.stderr.String())
	}
	code, out, errOut := runCLI("check", "--config", cfg, "--profile", "small")
	if code != 0 || strings.Contains(out, `upstream "alpha"`) || !strings.Contains(out, `upstream "beta"`) {
		t.Fatalf("selected CLI profile: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func namedUpstreamFixture(t *testing.T, value string) string {
	t.Helper()
	upstream := namedFixtureServer(value)
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return upstream }, nil)
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s.URL
}

// TestNamedUpstreamChild also runs as the stdio fixture's executable when the marker is present.
func TestNamedUpstreamChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "--named-upstream-child" {
		return
	}
	session, err := namedFixtureServer("second").Connect(t.Context(), &mcp.StdioTransport{}, nil)
	if err != nil || session.Wait() != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func namedFixtureServer(value string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: value, Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "get_status", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"value": value}, nil
		})
	return s
}
