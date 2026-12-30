package upstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const stdioHelperArg = "--pneumatube-stdio-helper"

// TestStdioHelperProcess is the selected executable for the synthetic MCP
// subprocess. Its mode comes from argv because the child has an empty environment.
func TestStdioHelperProcess(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != stdioHelperArg {
		return
	}
	mode, pids := args[len(args)-2], args[len(args)-1]
	if mode == "slow-reconnect" {
		if _, err := os.Stat(pids); err == nil {
			time.Sleep(200 * time.Millisecond)
		}
	}
	file, err := os.OpenFile(pids, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = fmt.Fprintln(file, os.Getpid())
	_ = file.Close()
	if mode == "blocked-init" {
		time.Sleep(30 * time.Second)
		os.Exit(3)
	}
	if mode == "oversized-init" {
		_, _ = fmt.Fprintln(os.Stdout, strings.Repeat("x", 65536))
		time.Sleep(30 * time.Second)
		os.Exit(3)
	}
	_, _ = fmt.Fprintln(os.Stderr, strings.Repeat("ignored-stderr", 8192))
	s := fakemcp.NewServer(fakemcp.Options{})
	addStdioTool(s, "environment", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		body, _ := json.Marshal(map[string]int{"pid": os.Getpid(), "environment_count": len(os.Environ())})
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil
	})
	addStdioTool(s, "large_result", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 32768)}}}, nil
	})
	addStdioTool(s, "change_tools", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		addStdioTool(s, "fresh_stdio_tool", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fresh"}}}, nil
		})
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "changed"}}}, nil
	})
	addStdioTool(s, "exit_process", func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		os.Exit(4)
		return nil, nil
	})
	if mode == "shared" {
		addStdioTool(s, "held_read", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct {
				Survivor bool `json:"survivor"`
			}
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			marker := pids + ".cancel"
			if args.Survivor {
				marker = pids + ".survive"
			}
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				return nil, err
			}
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for {
				if _, err := os.Stat(pids + ".release"); err == nil {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "finished"}}}, nil
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-tick.C:
				}
			}
		})
	}
	session, err := s.Connect(context.Background(), &mcp.StdioTransport{}, nil)
	if err != nil {
		os.Exit(5)
	}
	_ = session.Wait()
	os.Exit(0)
}

func addStdioTool(s *mcp.Server, name string, handler mcp.ToolHandler) {
	s.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, handler)
}

func stdioOptions(t *testing.T, mode string) (upstream.Options, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pids := filepath.Join(t.TempDir(), "pids")
	return upstream.Options{
		Name: "stdio-fixture", Command: []string{executable, "-test.run=^TestStdioHelperProcess$", "--", stdioHelperArg, mode, pids},
		ConnectTimeout: 2 * time.Second, CallTimeout: 2 * time.Second,
	}, pids
}

func openStdio(t *testing.T, options upstream.Options) *upstream.Client {
	t.Helper()
	c, err := upstream.Connect(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func recordedPIDs(t *testing.T, path string) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

func assertStdioStopped(t *testing.T, pid int) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned stdio subprocess %d is still present, stat error = %v", pid, err)
	}
}

func TestStdioListsCallsNotifiesAndClosesOneProcessWithNoEnvironment(t *testing.T) {
	options, pids := stdioOptions(t, "normal")
	changed := make(chan struct{}, 16)
	options.OnToolsChanged = func() { changed <- struct{}{} }
	t.Setenv("PNEUMATUBE_SHOULD_NOT_REACH_UPSTREAM", "private-test-value")
	client := openStdio(t, options)
	name, version := client.ServerInfo()
	if name != "fake-mcp" || version != "0.1.0" {
		t.Fatalf("server info = %q %q", name, version)
	}
	tools, _, err := client.ListTools(t.Context())
	if err != nil || len(tools) != 24 {
		t.Fatalf("tools = %d, error = %v", len(tools), err)
	}
	result, err := client.CallTool(t.Context(), "environment", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		PID              int `json:"pid"`
		EnvironmentCount int `json:"environment_count"`
	}
	if err := json.Unmarshal(result.Value, &got); err != nil || got.EnvironmentCount != 0 || got.PID <= 0 {
		t.Fatalf("environment response = %s, decode error = %v", result.Value, err)
	}
	if _, err := client.CallTool(t.Context(), "change_tools", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("same-session stdio notification did not arrive")
	}
	tools, _, err = client.ListTools(t.Context())
	if err != nil || len(tools) != 25 {
		t.Fatalf("refreshed tools = %d, error = %v", len(tools), err)
	}
	if gotPIDs := recordedPIDs(t, pids); len(gotPIDs) != 1 || gotPIDs[0] != got.PID {
		t.Fatalf("extra process for stdio watch: %v", gotPIDs)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	assertStdioStopped(t, got.PID)
	if _, _, err := client.ListTools(t.Context()); err == nil {
		t.Fatal("closed client reconnected")
	}
}

func TestStdioBoundsResponseAndReplacesItsStoppedProcessOnNextCall(t *testing.T) {
	options, pids := stdioOptions(t, "normal")
	options.MaxResponseBytes = 4096
	client := openStdio(t, options)
	firstPID := recordedPIDs(t, pids)[0]
	_, err := client.CallTool(t.Context(), "large_result", json.RawMessage(`{}`))
	if !errors.Is(err, upstream.ErrTooLarge) {
		t.Fatalf("large response error = %v, want ErrTooLarge", err)
	}
	assertStdioStopped(t, firstPID)
	result, err := client.CallTool(t.Context(), "echo", json.RawMessage(`{"text":"reconnected"}`))
	if err != nil || string(result.Value) != `"echo: reconnected"` {
		t.Fatalf("reconnect result=%s err=%v", result.Value, err)
	}
	if got := recordedPIDs(t, pids); len(got) != 2 || got[0] == got[1] {
		t.Fatalf("subprocesses = %v", got)
	}
}

func TestStdioCallTimeoutKeepsTheOwnedProcessAndDoesNotRetry(t *testing.T) {
	options, pids := stdioOptions(t, "normal")
	options.CallTimeout = 100 * time.Millisecond
	client := openStdio(t, options)
	firstPID := recordedPIDs(t, pids)[0]
	result, err := client.CallTool(t.Context(), "slow_tool", json.RawMessage(`{"ms":10000}`))
	if !errors.Is(err, upstream.ErrTimeout) || result.Attempts != 1 {
		t.Fatalf("slow call error = %v, attempts = %d, want one timed-out attempt", err, result.Attempts)
	}
	if _, err := client.CallTool(t.Context(), "echo", json.RawMessage(`{"text":"next call"}`)); err != nil {
		t.Fatal(err)
	}
	if got := recordedPIDs(t, pids); len(got) != 1 || got[0] != firstPID {
		t.Fatalf("next call did not reuse the child: %v", got)
	}
}

func TestStdioProcessExitReconnectsOnTheNextOperation(t *testing.T) {
	options, pids := stdioOptions(t, "normal")
	client := openStdio(t, options)
	firstPID := recordedPIDs(t, pids)[0]
	if _, err := client.CallTool(t.Context(), "exit_process", json.RawMessage(`{}`)); !errors.Is(err, upstream.ErrUnavailable) {
		t.Fatalf("process exit error = %v", err)
	}
	assertStdioStopped(t, firstPID)
	if got := recordedPIDs(t, pids); len(got) != 1 {
		t.Fatalf("failed operation was retried: %v", got)
	}
	if _, _, err := client.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := recordedPIDs(t, pids); len(got) != 2 {
		t.Fatalf("next operation did not replace the process: %v", got)
	}
}

func TestStdioHandshakeFailureStopsTheOwnedProcess(t *testing.T) {
	for _, mode := range []string{"blocked-init", "oversized-init"} {
		t.Run(mode, func(t *testing.T) {
			options, pids := stdioOptions(t, mode)
			// The timeout covers starting the helper too, which must record its pid before it is
			// stopped. A race-built binary on a loaded machine needs far more than 100ms for that.
			options.ConnectTimeout = time.Second
			options.MaxResponseBytes = 4096
			began := time.Now()
			if _, err := upstream.Connect(t.Context(), options); err == nil {
				t.Fatal("handshake unexpectedly succeeded")
			}
			if time.Since(began) > 3*time.Second {
				t.Fatal("handshake did not honor its time bound")
			}
			for _, pid := range recordedPIDs(t, pids) {
				assertStdioStopped(t, pid)
			}
		})
	}
}

func TestStdioRejectsAmbiguousOrAmbientTransportConfiguration(t *testing.T) {
	for _, options := range []upstream.Options{
		{},
		{Command: []string{"relative-executable"}},
		{URL: "http://127.0.0.1:1", Command: []string{"/unused/executable"}},
		{Command: []string{"/unused/executable"}, Headers: []upstream.Header{{Name: "Authorization"}}},
	} {
		options.ConnectTimeout, options.CallTimeout = time.Second, time.Second
		if _, err := upstream.Connect(t.Context(), options); err == nil {
			t.Fatalf("invalid transport accepted: %+v", options)
		}
	}
}

func TestCanceledStdioCallerLeavesAnotherCallRunningOnTheSameChild(t *testing.T) {
	options, pids := stdioOptions(t, "shared")
	options.CallTimeout = 10 * time.Second
	client := openStdio(t, options)
	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := make(chan error, 1)
	survived := make(chan error, 1)
	go func() {
		_, err := client.CallTool(caller, "held_read", json.RawMessage(`{"survivor":false}`))
		canceled <- err
	}()
	go func() {
		_, err := client.CallTool(t.Context(), "held_read", json.RawMessage(`{"survivor":true}`))
		survived <- err
	}()
	for _, suffix := range []string{".cancel", ".survive"} {
		limit := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(pids + suffix); err == nil {
				break
			}
			if time.Now().After(limit) {
				t.Fatalf("the child did not start the %s read", suffix)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	cancel()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("first call = %v, want cancellation", err)
	}
	if err := os.WriteFile(pids+".release", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-survived; err != nil {
		t.Fatalf("other call = %v, want the same child to finish it", err)
	}
	if got := recordedPIDs(t, pids); len(got) != 1 {
		t.Fatalf("child pids = %v, want one shared process", got)
	}
}

func TestCanceledStdioToolListKeepsTheOwnedProcess(t *testing.T) {
	options, pids := stdioOptions(t, "normal")
	client := openStdio(t, options)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, _, err := client.ListTools(ctx); err == nil {
		t.Fatal("a canceled list request succeeded")
	}
	if _, err := client.CallTool(t.Context(), "echo", json.RawMessage(`{"text":"after the list"}`)); err != nil {
		t.Fatal(err)
	}
	if got := recordedPIDs(t, pids); len(got) != 1 {
		t.Fatalf("child pids = %v, want one shared process", got)
	}
}
