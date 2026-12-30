package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

func TestRunnerCommandRejectsBadUsageWithExitTwo(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no flags", []string{"runner"}, "exactly one of --listen and --probe"},
		{"both modes", []string{"runner", "--listen", ":1", "--probe", "127.0.0.1:1"}, "exactly one of --listen and --probe"},
		{"zero concurrency", []string{"runner", "--listen", ":1", "--max-concurrent", "0"}, "--max-concurrent must be at least 1"},
		{"a stray argument", []string{"runner", "--listen", ":1", "extra"}, `unexpected argument "extra"`},
		{"unknown flag", []string{"runner", "--bogus"}, "flag provided but not defined"},
		{"cpython unpinned", []string{"runner", "--listen", ":1", "--cpython-image", "guest:latest"}, "64 lowercase hex"},
		{"cpython empty", []string{"runner", "--listen", "127.0.0.1:7600", "--cpython-image", ""}, "nonempty pinned"},
		{"cpython engines", []string{"runner", "--listen", ":1", "--cpython-image", "sha256:" + strings.Repeat("a", 64), "--engines", ""}, "mutually exclusive"},
		{"cpython probe", []string{"runner", "--probe", "127.0.0.1:1", "--cpython-image", "sha256:" + strings.Repeat("a", 64)}, "mutually exclusive"},
		{"cpython public listen", []string{"runner", "--listen", "0.0.0.0:7600", "--cpython-image", "sha256:" + strings.Repeat("a", 64)}, "numeric loopback"},
		{"cpython hostname", []string{"runner", "--listen", "localhost:7600", "--cpython-image", "sha256:" + strings.Repeat("a", 64)}, "numeric loopback"},
		{"a probe address without a port", []string{"runner", "--probe", "nowhere"}, "must be host:port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run(context.Background(), tt.args, &stdout, &stderr)

			if code != 2 || !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 with %q on stderr", code, stdout.String(), stderr.String(), tt.want)
			}
		})
	}
}

func TestCPythonLoopbackFlags(t *testing.T) {
	for _, address := range []string{"127.0.0.1:7600", "[::1]:7600"} {
		var stderr bytes.Buffer
		opts, code, done := parseRunnerFlags([]string{"--listen", address, "--cpython-image", "sha256:" + strings.Repeat("a", 64)}, &stderr)
		if done || code != 0 || opts.cpythonImage == "" || len(opts.engines) != 0 {
			t.Fatalf("loopback flags: opts=%+v code=%d done=%t stderr=%s", opts, code, done, stderr.String())
		}
	}
}

func TestRunWithRunnerFlagUsesTheRunnerService(t *testing.T) {
	denotest.Require(t)
	addr := freeAddress(t)
	serviceCtx, stopService := context.WithCancel(context.Background())
	serviceDone := make(chan int, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		serviceDone <- run(serviceCtx, []string{"runner", "--listen", addr}, &stdout, &stderr)
	}()
	waitForProbe(t, addr)
	script := writeTemp(t, t.TempDir(), "script.ts", `return "from the service";`)
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", "--language", "typescript", "--runner", addr, script}, &stdout, &stderr)

	if code != 0 || decodeResult(t, stdout.Bytes())["result"] != "from the service" {
		t.Fatalf("code=%d stdout=%s stderr=%s, want 0 and the result", code, stdout.String(), stderr.String())
	}
	stopService()
	select {
	case code := <-serviceDone:
		if code != 0 {
			t.Fatalf("the service exited with %d after a shutdown signal, want 0", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the service did not stop")
	}
}

func TestRunWithRunnerFlagExitsThreeWhenNothingListens(t *testing.T) {
	script := writeTemp(t, t.TempDir(), "script.ts", `return 1;`)
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"run", "--language", "typescript", "--runner", freeAddress(t), script}, &stdout, &stderr)

	if code != 3 || !strings.Contains(stderr.String(), "runner service unavailable") {
		t.Fatalf("code=%d stderr=%q, want 3 and an unavailable message", code, stderr.String())
	}
}

func TestProbeExitsOneWhenNothingListens(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"runner", "--probe", freeAddress(t)}, &stdout, &stderr)

	if code != 1 || stdout.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 1 and nothing on stdout", code, stdout.String(), stderr.String())
	}
}

// freeAddress returns a loopback address that nothing listens on right now.
func freeAddress(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// waitForProbe retries the probe command until the service at addr answers.
func waitForProbe(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var stdout, stderr bytes.Buffer
		if run(context.Background(), []string{"runner", "--probe", addr}, &stdout, &stderr) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the service at %s never answered: %s", addr, stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestDispatcherAuthenticatesTheRunnerBeforeExecuting(t *testing.T) {
	denotest.Require(t)
	t.Setenv("PNEUMATUBE_RUNNER_SECRET", "fixture-runner-match-for-local-test")
	t.Setenv("TEST_MATCHING_RUNNER_KEY", "fixture-runner-match-for-local-test")
	t.Setenv("TEST_WRONG_RUNNER_KEY", "fixture-runner-wrong-for-local-test")
	addr := freeAddress(t)
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	serviceDone := make(chan int, 1)
	go func() {
		serviceDone <- run(ctx, []string{"runner", "--listen", addr, "--engines", "deno"}, io.Discard, io.Discard)
	}()
	waitForProbe(t, addr)
	defer func() {
		stop()
		select {
		case code := <-serviceDone:
			if code != 0 {
				t.Errorf("runner stopped with exit %d", code)
			}
		case <-time.After(10 * time.Second):
			t.Error("runner did not stop")
		}
	}()

	upstream := startFake(t, cliSecret)
	for _, tc := range []struct {
		name, env, reason string
		ceiling           bool
	}{
		{name: "matching", env: "TEST_MATCHING_RUNNER_KEY"},
		{name: "ceiling", env: "TEST_MATCHING_RUNNER_KEY", ceiling: true},
		{name: "wrong", env: "TEST_WRONG_RUNNER_KEY", reason: "runner authentication failed: shared secrets do not match"},
		{name: "missing", reason: "runner authentication required: the dispatcher has no shared secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := "runners:\n  deno: " + addr + "\n  require_at_start: true\n"
			if tc.env != "" {
				settings += "  deno_secret: {env: " + tc.env + "}\n"
			}
			if tc.ceiling {
				settings += "limits:\n  wall_time: 16m\n"
			}
			cfg := writeConfig(t, upstream, settings)
			args := []string{"--config", cfg, "--listen", "127.0.0.1:0"}
			if tc.reason != "" {
				code, _, stderr := runCLI(append([]string{"serve"}, args...)...)
				if code == 0 || !strings.Contains(stderr, tc.reason) {
					t.Fatalf("serve exit %d, stderr %q, want refusal %q", code, stderr, tc.reason)
				}
				return
			}

			s := startServe(t, strings.NewReader(""), args...)
			transport := &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true}
			session := connectClient(t, transport)
			res := callTool(t, session, "execute", map[string]any{"code": "return 42;"})
			if tc.ceiling {
				if !strings.Contains(res, "limit wall_time_ms (960000) exceeds the runner service ceiling of 900000; adjust --max-wall-time on the runner service") {
					t.Fatalf("execution reply = %s, want a ceiling refusal", res)
				}
			} else if got := decodeResult(t, []byte(res))["result"]; got != float64(42) {
				t.Fatalf("execution result = %v, want 42", got)
			}
			if code := s.stopAndWait(t); code != 0 {
				t.Fatalf("serve stopped with exit %d", code)
			}
		})
	}
}

func TestRunnerRefusesOpenListenerBeforeStartingSandbox(t *testing.T) {
	for _, name := range []string{"PNEUMATUBE_RUNNER_SECRET", "PNEUMATUBE_RUNNER_SECRET_FILE", "PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED"} {
		if original, found := os.LookupEnv(name); found {
			t.Setenv(name, original)
		} else {
			t.Setenv(name, "")
		}
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	code, _, stderr := runCLI("runner", "--listen", ":0", "--engines", "deno")
	if code != 2 || !strings.Contains(stderr, "refusing to listen beyond loopback without a runner secret; set PNEUMATUBE_RUNNER_SECRET or PNEUMATUBE_RUNNER_SECRET_FILE, or opt out with --allow-unauthenticated or PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true") {
		t.Fatalf("runner exit %d, stderr %q, want the open-listener refusal", code, stderr)
	}
}
