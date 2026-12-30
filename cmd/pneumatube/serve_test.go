package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

const serveToken = "serve-test-bearer-4d2b"

// lockedBuffer is an output a command writes while a test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type bearer struct{ token string }

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// serving is a serve command running in the background.
type serving struct {
	stdout, stderr *lockedBuffer
	stop           context.CancelFunc
	code           chan int
}

func startServe(t *testing.T, stdin io.Reader, args ...string) *serving {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	s := &serving{stdout: &lockedBuffer{}, stderr: &lockedBuffer{}, stop: stop, code: make(chan int, 1)}
	go func() { s.code <- serveWithInput(ctx, args, stdin, s.stdout, s.stderr) }()
	t.Cleanup(stop)
	return s
}

// endpoint waits for the "serving MCP at" line and returns the URL on it.
func (s *serving) endpoint(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case code := <-s.code:
			t.Fatalf("serve exited with %d before it was serving: %s", code, s.stderr.String())
		default:
		}
		if _, rest, ok := strings.Cut(s.stdout.String(), "serving MCP at "); ok && strings.Contains(rest, "\n") {
			url, _, _ := strings.Cut(rest, "\n") // the first line; profiles are listed after it
			return url
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("serve never printed its address; stderr: %s", s.stderr.String())
	return ""
}

func (s *serving) stopAndWait(t *testing.T) int {
	t.Helper()
	s.stop()
	select {
	case code := <-s.code:
		return code
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
		return -1
	}
}

func TestServeRefusesANonLoopbackAddressWithoutATokenAndSaysHowToFixIt(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, stderr := runCLI("serve", "--config", cfg, "--listen", "0.0.0.0:0")

	if code != 2 || stdout != "" || !strings.Contains(stderr, "refusing to listen on 0.0.0.0:0 without an inbound token") || !strings.Contains(stderr, "server.token") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and a message that names server.token", code, stdout, stderr)
	}
}

func TestServeRefusesANonLoopbackAddressFromTheConfigurationToo(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "server:\n  listen: \":9000\"\n")

	code, _, stderr := runCLI("serve", "--config", cfg)

	if code != 2 || !strings.Contains(stderr, "without an inbound token") {
		t.Fatalf("code=%d stderr=%q, want 2 and the refusal", code, stderr)
	}
}

func TestServeRejectsBadUsageWithExitTwo(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no config", []string{"serve"}, "needs --config"},
		{"stdio with listen", []string{"serve", "--config", cfg, "--stdio", "--listen", "127.0.0.1:1"}, "--stdio and --listen cannot be used together"},
		{"unknown log format", []string{"serve", "--config", cfg, "--log-format", "xml"}, `--log-format "xml" must be`},
		{"bad listen address", []string{"serve", "--config", cfg, "--listen", "nonsense"}, `"nonsense" is not host:port`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, stderr := runCLI(tt.args...)

			if code != 2 || !strings.Contains(stderr, tt.want) {
				t.Fatalf("code=%d stderr=%q, want 2 and %q", code, stderr, tt.want)
			}
		})
	}
}

func TestServeAnswersARealClientOverHTTPWithTheTokenAndStopsCleanly(t *testing.T) {
	denotest.Require(t)
	t.Setenv("CLI_SERVE_TOKEN", serveToken)
	cfg := writeConfig(t, startFake(t, cliSecret), "server:\n  token:\n    env: CLI_SERVE_TOKEN\n")
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	url := s.endpoint(t)
	unauthorized, err := http.Post(url, "application/json", strings.NewReader("{}")) //nolint:noctx // a one-off check against a test server
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthorized.Body.Close()
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer{serveToken}}, DisableStandaloneSSE: true})

	res := callTool(t, session, "execute", map[string]any{"code": `const r = await list_items({status: "open"}); return r.items.map((i) => i.title);`})
	code := s.stopAndWait(t)

	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Errorf("a request without the token got %d, want 401", unauthorized.StatusCode)
	}
	if !strings.Contains(res, `"result":["Fix login redirect","Update the guide"]`) {
		t.Errorf("execute reply = %s, want the two open titles", res)
	}
	if code != 0 {
		t.Errorf("exit code = %d, want 0 after a clean stop; stderr: %s", code, s.stderr.String())
	}
	first := strings.SplitN(s.stderr.String(), "\n", 2)[0]
	var line map[string]any
	if err := json.Unmarshal([]byte(first), &line); err != nil {
		t.Errorf("first log line %q is not JSON, want JSON by default", first)
	}
	for _, secretText := range []string{serveToken, cliSecret} {
		if strings.Contains(s.stderr.String(), secretText) || strings.Contains(s.stdout.String(), secretText) {
			t.Errorf("the output carries the secret %q", secretText)
		}
	}
}

func TestServeWarnsOnceWhenItsInitialCatalogueOmitsTools(t *testing.T) {
	const omittedPrefix = "private_oversized_tool_"
	upstream := mcp.NewServer(&mcp.Implementation{Name: "startup-omissions", Version: "1"}, &mcp.ServerOptions{PageSize: 500})
	schema := map[string]any{"type": "object"}
	handle := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	}
	for i := range 5002 {
		upstream.AddTool(&mcp.Tool{Name: fmt.Sprintf("tool_%04d", i), InputSchema: schema}, handle)
	}
	upstream.AddTool(&mcp.Tool{
		Name:        omittedPrefix + strings.Repeat("x", 256),
		InputSchema: schema,
	}, handle)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)
	source := httptest.NewServer(handler)
	t.Cleanup(func() { source.CloseClientConnections(); source.Close() })
	deno := startPongService(t, freeAddress(t), `"typescript","javascript"`)
	python := startPongService(t, freeAddress(t), `"python"`)
	cfg := writeConfig(t, source.URL, "runners:\n  deno: "+deno+"\n  python: "+python+"\n")

	s, _ := timeToListen(t, "--config", cfg, "--listen", "127.0.0.1:0")
	if code := s.stopAndWait(t); code != exitOK {
		t.Fatalf("serve exited with %d: %s", code, s.stderr.String())
	}

	warnings := linesWith(s.stderr, "catalogue omitted upstream tools")
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"level":"WARN"`) ||
		!strings.Contains(warnings[0], `"omitted":3,"reasons":{"invalid_entry":1,"tool_limit":2}`) ||
		!strings.Contains(warnings[0], "pneumatube check") {
		t.Errorf("omission lines = %q, want one warning for the invalid entry and two tools over the limit", warnings)
	}
	if strings.Contains(s.stderr.String(), omittedPrefix) || strings.Contains(s.stderr.String(), "tool_5001") {
		t.Error("serve logged the omitted tool name")
	}
}

func TestServeStdioAnswersAToolListAndLogsToStandardErrorAsText(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stderr := &lockedBuffer{}
	code := make(chan int, 1)
	go func() {
		code <- serveWithInput(ctx, []string{"--config", cfg, "--stdio", "--log-format", "text"}, serverIn, serverOut, stderr)
	}()
	session := connectClient(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})

	listed, err := session.ListTools(context.Background(), nil)
	stop()

	if err != nil || len(listed.Tools) != 3 {
		t.Fatalf("tools=%d err=%v, want 3 tools over stdio", len(listed.Tools), err)
	}
	if exit := <-code; exit != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", exit, stderr.String())
	}
	if !strings.Contains(stderr.String(), `level=INFO msg=serving transport=stdio`) {
		t.Errorf("stderr = %q, want a text-format serving line", stderr.String())
	}
}

func TestServeOffersTheStatusToolOnlyWhenTheConfigurationAsksForItAndItAnswers(t *testing.T) {
	denotest.Require(t)
	tests := []struct {
		name, extra string
		wantTools   int
	}{
		{"by default", "", 3},
		{"with server.status_tool", "server:\n  status_tool: true\n", 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := writeConfig(t, startFake(t, cliSecret), tt.extra)
			serverIn, clientOut := io.Pipe()
			clientIn, serverOut := io.Pipe()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			code := make(chan int, 1)
			go func() {
				code <- serveWithInput(ctx, []string{"--config", cfg, "--stdio"}, serverIn, serverOut, &lockedBuffer{})
			}()
			session := connectClient(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})

			listed, err := session.ListTools(context.Background(), nil)
			var status string
			if err == nil && tt.wantTools == 4 {
				status = callTool(t, session, "status", map[string]any{})
			}
			stop()
			<-code

			if err != nil || len(listed.Tools) != tt.wantTools {
				t.Fatalf("tools=%d err=%v, want %d", len(listed.Tools), err, tt.wantTools)
			}
			if tt.wantTools == 4 && (!strings.Contains(status, `"ready":true`) || !strings.Contains(status, `"state":"ok"`)) {
				t.Errorf("status = %s, want a ready server with an ok upstream", status)
			}
		})
	}
}

func TestServeExitsOneWhenTheUpstreamCannotBeReached(t *testing.T) {
	denotest.Require(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	url := gone.URL
	gone.Close()
	cfg := writeConfig(t, url, "limits:\n  connect_timeout: 2s\n")

	code, _, stderr := runCLI("serve", "--config", cfg)

	if code != 1 || !strings.Contains(stderr, "serve failed: connecting to the upstream") {
		t.Fatalf("code=%d stderr=%q, want 1 and a plain connection failure", code, stderr)
	}
}

func connectClient(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() }) // best effort at the end of a test
	return session
}

// callTool calls one tool and returns the text of its reply.
func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || len(res.Content) != 1 {
		t.Fatalf("calling %s: %v, %d content items", name, err, len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}
