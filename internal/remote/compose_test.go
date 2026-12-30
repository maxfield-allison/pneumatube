package remote_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// composeStack is the compose example brought up under a project of its own.
type composeStack struct {
	project string
	file    string
	env     []string
}

// compose runs `docker compose` for the stack with the stack's variables set.
func (c composeStack) compose(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	full := append([]string{"compose", "--project-name", c.project, "--file", c.file}, args...)
	cmd := exec.CommandContext(ctx, "docker", full...)
	cmd.Env = append(os.Environ(), c.env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errOut.String()), err
}

// bearerTransport sends one bearer token with every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// freeLoopbackPort returns a high port on 127.0.0.1 that nothing holds at the moment.
func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a free port: %v", err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("closing the probe listener: %v", err)
	}
	return port
}

// startComposeDemo builds and starts the demo stack of deploy/compose/docker-compose.yml and
// removes its containers and networks when the test ends. The images stay, as in the other
// container tests.
func startComposeDemo(t *testing.T) (stack composeStack, endpoint, token string) {
	t.Helper()
	suffix, tag := requireDocker(t)
	random := make([]byte, 48)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("rand: %v", err)
	}
	token = hex.EncodeToString(random[:16])
	runnerSecret := hex.EncodeToString(random[16:])
	port := freeLoopbackPort(t)
	stack = composeStack{
		project: "pneumatube-smoke-" + suffix,
		file:    filepath.Join(moduleRoot(t), "deploy", "compose", "docker-compose.yml"),
		env: []string{
			"PNEUMATUBE_TAG=" + tag, "PNEUMATUBE_PORT=" + port,
			"PNEUMATUBE_SERVER_TOKEN=" + token, "PNEUMATUBE_RUNNER_SECRET=" + runnerSecret,
		},
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
		defer cancel()
		if t.Failed() {
			logs, _, _ := stack.compose(ctx, "--profile", "demo", "logs", "--no-color", "--tail", "40")
			t.Logf("compose log:\n%s", logs)
		}
		if _, stderr, err := stack.compose(ctx, "--profile", "demo", "down", "--volumes", "--remove-orphans"); err != nil {
			t.Errorf("taking the stack down: %v %s", err, stderr)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), imageBuildTimeout)
	defer cancel()
	if stdout, stderr, err := stack.compose(ctx, "--profile", "demo", "up", "--build", "--detach", "--wait"); err != nil {
		t.Fatalf("docker compose up: %v\n%s\n%s", err, stdout, stderr)
	}
	return stack, "http://127.0.0.1:" + port + "/mcp", token
}

// connectToStack opens an MCP session on the dispatcher's published endpoint.
func connectToStack(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	transport := &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearerTransport{token}}, DisableStandaloneSSE: true,
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "smoke-test", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connecting to %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = session.Close() }) // best effort at the end of a test
	return session
}

func executeThroughStack(t *testing.T, session *mcp.ClientSession, language, code string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "execute", Arguments: map[string]any{"language": language, "code": code}})
	if err != nil || len(res.Content) == 0 {
		t.Fatalf("execute in %s: %v", language, err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("execute reply is %T, want text", res.Content[0])
	}
	return text.Text
}

func TestComposeDemoStackRunsAScriptInEachLanguageAndRefusesAWrongToken(t *testing.T) {
	stack, endpoint, token := startComposeDemo(t)

	t.Run("a TypeScript script runs in the Deno runner", func(t *testing.T) {
		session := connectToStack(t, endpoint, token)

		got := executeThroughStack(t, session, "typescript", `const r = await list_items({status: "open"}); return r.items.length;`)

		if !strings.Contains(got, `"result":2`) || !strings.Contains(got, `"outcome":"ok"`) {
			t.Fatalf("execute reply = %s, want result 2 from one successful call", got)
		}
	})

	t.Run("a Python script runs in the Monty runner", func(t *testing.T) {
		session := connectToStack(t, endpoint, token)

		got := executeThroughStack(t, session, "python", "r = await list_items(status='open')\nlen(r['items'])")

		if !strings.Contains(got, `"result":2`) || !strings.Contains(got, `"outcome":"ok"`) {
			t.Fatalf("execute reply = %s, want result 2 from one successful call", got)
		}
	})

	t.Run("a wrong or missing token gets 401", func(t *testing.T) {
		for name, header := range map[string]string{"wrong token": "Bearer not-the-token", "no token": ""} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if header != "" {
				req.Header.Set("Authorization", header)
			}

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			_ = resp.Body.Close() // the status is all this check reads

			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s: status = %d, want 401", name, resp.StatusCode)
			}
		}
	})

	t.Run("only the dispatcher is on a network with a route out", func(t *testing.T) {
		members := func(network string) string {
			return mustDocker(t, commandTimeout, "network", "inspect", "--format", `{{range .Containers}}{{.Name}} {{end}}`, stack.project+"_"+network)
		}
		internal := func(network string) string {
			return mustDocker(t, commandTimeout, "network", "inspect", "--format", "{{.Internal}}", stack.project+"_"+network)
		}

		if got := strings.TrimSpace(members("edge-net")); got != stack.project+"-dispatcher-1" {
			t.Errorf("containers on edge-net = %q, want only the dispatcher", got)
		}
		if internal("edge-net") != "false" || internal("runner-net") != "true" || internal("demo-net") != "true" {
			t.Errorf("internal flags: edge-net=%s runner-net=%s demo-net=%s, want false, true, true",
				internal("edge-net"), internal("runner-net"), internal("demo-net"))
		}
	})
}
