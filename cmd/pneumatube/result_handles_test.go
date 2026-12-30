package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func TestServeRejectsHandleEnabledHTTPWithoutTokenEvenOnLoopback(t *testing.T) {
	for _, tc := range []struct{ name, settings string }{
		{"default", "result_handles: true\n"},
		{"analysis", "profiles:\n  analysis:\n    result_handles: true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := writeConfig(t, startFake(t, cliSecret), tc.settings)
			code, stdout, stderr := runCLI("serve", "--config", cfg, "--listen", "127.0.0.1:0")
			if code != exitUsage || stdout != "" || !strings.Contains(stderr, "profile "+fmt.Sprintf("%q", tc.name)+": result_handles over HTTP requires") {
				t.Fatalf("serve = %d with stdout %q and stderr %q, want the profile's token requirement", code, stdout, stderr)
			}
		})
	}
}

func TestServeStoresHandlesAcrossHTTPRequestsAndRestrictsThemToOneProfile(t *testing.T) {
	denotest.Require(t)
	t.Setenv("CLI_SERVE_TOKEN", serveToken)
	cfg := writeConfig(t, startFake(t, cliSecret), `result_handles: true
server:
  token:
    env: CLI_SERVE_TOKEN
profiles:
  analysis:
    result_handles: true
  ordinary: {}
`)
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	endpoint := s.endpoint(t)
	for _, header := range []string{"", "Bearer wrong"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || len(body) != 0 || readErr != nil || closeErr != nil {
			t.Fatalf("unauthorized response = %d %q, read error %v, close error %v", resp.StatusCode, body, readErr, closeErr)
		}
	}

	open := func(url string) *mcp.ClientSession {
		return connectClient(t, &mcp.StreamableClientTransport{
			Endpoint: url, HTTPClient: &http.Client{Transport: bearer{serveToken}}, DisableStandaloneSSE: true,
		})
	}
	conn := open(endpoint)
	finding := callTool(t, conn, "search", map[string]any{"query": "pneumatube_read_handle"})
	if !strings.Contains(finding, "pneumatube_read_handle(") {
		t.Fatalf("enabled profile did not advertise handle reads: %s", finding)
	}
	const privateData = "private-result-marker"
	const privateConsole = "private-console-marker"
	stored, wire := handleExecute(t, conn, `
console.log("private-console-marker");
const privateValue = await echo({text: "private-result-marker"});
return {privateValue, selected: [4, 6, 8]};
`, true)
	if !stored.OK || stored.Handle == nil || stored.Handle.Type != "object" || stored.Handle.Bytes < 20 ||
		string(stored.Result) != "null" || len(stored.Logs) != 0 || len(stored.Calls) != 0 || stored.Error != nil {
		t.Fatalf("store response did not contain only an opaque handle: %s", wire)
	}
	if strings.Contains(wire, privateData) || strings.Contains(wire, privateConsole) || strings.Contains(wire, "selected") {
		t.Fatalf("store response exposed private output: %s", wire)
	}

	later := open(endpoint)
	got, wire := handleExecute(t, later, fmt.Sprintf(`const saved = await pneumatube_read_handle({id: %q}); return saved.selected.length;`, stored.Handle.ID), false)
	if !got.OK || string(got.Result) != "3" {
		t.Fatalf("read under the same scope failed: %s", wire)
	}
	base := strings.TrimSuffix(endpoint, server.EndpointPath)
	other := open(base + server.ProfilePath("analysis"))
	tryRead := `try { await pneumatube_read_handle({id: %q}); return "loaded"; } catch (e) { return e.message; }`
	for _, id := range []string{stored.Handle.ID, strings.Repeat("x", 32)} {
		got, wire := handleExecute(t, other, fmt.Sprintf(tryRead, id), false)
		if !got.OK || string(got.Result) != `"result handle is unavailable"` {
			t.Fatalf("other profile distinguished a foreign handle from a missing one: %s", wire)
		}
	}
	ordinary := open(base + server.ProfilePath("ordinary"))
	finding = callTool(t, ordinary, "search", map[string]any{"query": "pneumatube_read_handle"})
	if strings.Contains(finding, "pneumatube_read_handle(") {
		t.Fatalf("profile without an opt-in advertised handle reads: %s", finding)
	}

	tools, err := conn.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 3 {
		t.Fatalf("enabled profile MCP tool list was not search, describe and execute: %v %v", tools, err)
	}
	if exit := s.stopAndWait(t); exit != exitOK {
		t.Fatalf("serve exited with %d", exit)
	}
	logs := s.stderr.String()
	for _, forbidden := range []string{privateData, privateConsole, stored.Handle.ID} {
		if strings.Contains(logs, forbidden) {
			t.Fatal("operational log exposed a private payload or handle")
		}
	}
	descriptor, err := json.Marshal(stored.Handle)
	if err != nil {
		t.Fatal(err)
	}
	checkHandleLogCounts(t, logs, len(descriptor))
}

func TestServePrivateFailuresDoNotEchoTheResultPrefixConsoleOrError(t *testing.T) {
	denotest.Require(t)
	t.Setenv("CLI_SERVE_TOKEN", serveToken)
	cfg := writeConfig(t, startFake(t, cliSecret), `result_handles: true
server:
  token:
    env: CLI_SERVE_TOKEN
limits:
  max_result_bytes: 100
`)
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	conn := connectClient(t, &mcp.StreamableClientTransport{
		Endpoint: s.endpoint(t), HTTPClient: &http.Client{Transport: bearer{serveToken}}, DisableStandaloneSSE: true,
	})
	for _, tc := range []struct {
		script string
		cut    bool
	}{
		{`console.log("private-marker"); return "private-marker".repeat(500);`, true},
		{`console.log("private-marker"); throw new Error("private-marker");`, false},
	} {
		got, wire := handleExecute(t, conn, tc.script, true)
		if got.OK || got.Handle != nil || string(got.Result) != "null" || got.Error == nil || got.ResultTruncated != tc.cut ||
			len(got.Logs) != 0 || len(got.Calls) != 0 || strings.Contains(wire, "private-marker") {
			t.Fatalf("private failure exposed payload or misreported the result: %s", wire)
		}
	}
	if exit := s.stopAndWait(t); exit != exitOK || strings.Contains(s.stderr.String(), "private-marker") {
		t.Fatal("the executable failed clean shutdown or disclosed a private marker in a log")
	}
}

func TestServeStdioReusesAHandleInItsSingleConnectionWithoutToken(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "result_handles: true\n")
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	t.Cleanup(func() { _ = clientOut.Close(); _ = serverOut.Close() })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stderr := &lockedBuffer{}
	exited := make(chan int, 1)
	go func() {
		exited <- serveWithInput(ctx, []string{"--config", cfg, "--stdio"}, serverIn, serverOut, stderr)
	}()
	conn := connectClient(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})
	stored, wire := handleExecute(t, conn, "return [2, 4, 6];", true)
	if !stored.OK || stored.Handle == nil || stored.Handle.Type != "array" {
		t.Fatalf("failed to store on stdio: %s", wire)
	}
	reused, wire := handleExecute(t, conn, fmt.Sprintf(`const a = await pneumatube_read_handle({id: %q}); return a[2] * a[1];`, stored.Handle.ID), false)
	if !reused.OK || string(reused.Result) != "24" {
		t.Fatalf("failed to read on stdio: %s", wire)
	}
	stop()
	select {
	case exit := <-exited:
		if exit != exitOK {
			t.Fatalf("serve --stdio exit %d: %s", exit, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve --stdio did not stop")
	}
}

func handleExecute(t *testing.T, conn *mcp.ClientSession, script string, store bool) (server.ExecuteReply, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	params := &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": script, "store_result": store}}
	wire, err := conn.CallTool(ctx, params)
	if err != nil {
		t.Fatalf("execute tool call: %v", err)
	}
	structured, err := json.Marshal(wire.StructuredContent)
	if err != nil || len(wire.Content) != 1 {
		t.Fatalf("execute tool lacks its two equivalent payloads: %v", err)
	}
	txt, ok := wire.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("execute tool content = %T, want text", wire.Content[0])
	}
	var asText, asObject server.ExecuteReply
	if err := json.Unmarshal([]byte(txt.Text), &asText); err != nil {
		t.Fatalf("decode execute text reply: %v", err)
	}
	if err := json.Unmarshal(structured, &asObject); err != nil {
		t.Fatalf("decode execute structured reply: %v", err)
	}
	if !jsonValueEqual(t, asText, asObject) || asObject.OK == wire.IsError {
		t.Fatal("MCP structured and fallback text results disagree")
	}
	return asObject, txt.Text + string(structured)
}

func jsonValueEqual(t *testing.T, left, right any) bool {
	t.Helper()
	a, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(right)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(a, b)
}

func checkHandleLogCounts(t *testing.T, logs string, descriptorBytes int) {
	t.Helper()
	var descriptorLogged, readLogged bool
	for _, raw := range strings.Split(strings.TrimSpace(logs), "\n") {
		var row struct {
			Message     string `json:"msg"`
			Outcome     string `json:"outcome"`
			Function    string `json:"function"`
			Origin      string `json:"origin"`
			Bytes       *int   `json:"bytes"`
			ResultBytes int    `json:"result_bytes"`
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatalf("not a JSON operational log entry: %v", err)
		}
		if row.Message == "script" && row.Outcome == "ok" && row.ResultBytes == descriptorBytes {
			descriptorLogged = true
		}
		if row.Message == "call" && row.Outcome == "ok" && row.Function == "pneumatube_read_handle" &&
			row.Bytes != nil && *row.Bytes == 0 && row.Origin == "result-store/pneumatube_read_handle#1" {
			readLogged = true
		}
	}
	if !descriptorLogged || !readLogged {
		t.Fatalf("savings evidence missing: descriptor row=%t, zero upstream bytes for handle read=%t", descriptorLogged, readLogged)
	}
}
