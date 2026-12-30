package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

const (
	firstUpstreamToken  = "upstream-token-first-6a1d"
	secondUpstreamToken = "upstream-token-second-9c4e"
	thirdUpstreamToken  = "upstream-token-third-2b7f"
)

// writeTokenFile replaces the file the way an operator should: a complete new file moved over the
// old one, so a reader never sees it half written.
func writeTokenFile(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

func TestServeKeepsAnsweringWhenTheUpstreamRefusesItsTokenAndRecoversWhenTheFileIsRewritten(t *testing.T) {
	denotest.Require(t)
	gate := fakemcp.NewGate("X-Test-Token", firstUpstreamToken)
	gateway, err := fakemcp.NewGateway(func() http.Handler { return gate.Wrap(fakemcp.Handler(fakemcp.Options{})) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Stop)
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "upstream-token")
	writeTokenFile(t, tokenPath, firstUpstreamToken)
	cfg := writeTemp(t, dir, "pneumatube.yaml", "upstream:\n  name: demo\n  url: "+gateway.URL()+"\n  headers:\n    X-Test-Token:\n      file: "+tokenPath+"\n")
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true})
	run := func() string {
		return callTool(t, session, "execute", map[string]any{"code": `return await echo({text: "x"});`})
	}

	working := run()
	gate.Require(secondUpstreamToken) // the upstream stops accepting the token the file holds
	refused := run()
	searched := callTool(t, session, "search", map[string]any{"query": "echo"})
	writeTokenFile(t, tokenPath, secondUpstreamToken)
	rewritten := run()
	gate.Require(thirdUpstreamToken)
	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	fileGone := run()
	writeTokenFile(t, tokenPath, thirdUpstreamToken)
	restored := run()
	code := s.stopAndWait(t)

	if !strings.Contains(working, `"result":"echo: x"`) {
		t.Fatalf("first script = %s, want it to work", working)
	}
	for name, reply := range map[string]string{"refused": refused, "file gone": fileGone} {
		if !strings.Contains(reply, `"ok":false`) || !strings.Contains(reply, "the upstream refused the credential") {
			t.Errorf("%s script = %s, want a failure that says the credential was refused", name, reply)
		}
	}
	if !strings.HasPrefix(searched, "echo(") {
		t.Errorf("search while refused = %q, want it to answer from the catalogue", searched)
	}
	for name, reply := range map[string]string{"rewritten": rewritten, "restored": restored} {
		if !strings.Contains(reply, `"result":"echo: x"`) {
			t.Errorf("%s script = %s, want it to work without a restart", name, reply)
		}
	}
	if code != 0 {
		t.Errorf("exit code = %d, want 0 after a clean stop", code)
	}
	logs := s.stderr.String()
	for _, want := range []string{"using the value read again from its source", "could not be read again"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	for _, token := range []string{firstUpstreamToken, secondUpstreamToken, thirdUpstreamToken} {
		for what, text := range map[string]string{"log": logs, "refused reply": refused, "file gone reply": fileGone, "stdout": s.stdout.String()} {
			if strings.Contains(text, token) {
				t.Errorf("the %s carries the token %q", what, token)
			}
		}
	}
}

func TestStartupNamesATokenFileThatIsMissingOrEmptyAndExitsTwo(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, path string){
		"missing": func(*testing.T, string) {},
		"empty":   func(t *testing.T, path string) { writeTemp(t, filepath.Dir(path), filepath.Base(path), "\n") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			tokenPath := filepath.Join(dir, "upstream-token")
			setup(t, tokenPath)
			cfg := writeTemp(t, dir, "pneumatube.yaml", "upstream:\n  name: demo\n  url: http://127.0.0.1:1/mcp\n  headers:\n    X-Test-Token:\n      file: "+tokenPath+"\n")

			for _, command := range []string{"check", "serve"} {
				code, stdout, stderr := runCLI(command, "--config", cfg)

				if code != 2 || stdout != "" || !strings.Contains(stderr, "upstream.headers.X-Test-Token") || !strings.Contains(stderr, tokenPath) {
					t.Errorf("%s: code=%d stdout=%q stderr=%q, want 2 and a message naming the header and the file", command, code, stdout, stderr)
				}
			}
		})
	}
}

func TestServeTellsAScriptHowLongToWaitWhenTheUpstreamIsDownAsTheSettingSays(t *testing.T) {
	denotest.Require(t)
	tests := []struct {
		name     string
		settings string
		want     string
		wantNot  string
	}{
		{"five seconds by default", "", `"retry_after_ms":5000`, ""},
		{"the configured wait", "resilience:\n  retry_after: 1500ms\n", `"retry_after_ms":1500`, ""},
		{"zero leaves it out", "resilience:\n  retry_after: 0\n", `"kind":"unavailable"`, "retry_after_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gateway, err := fakemcp.NewGateway(func() http.Handler { return fakemcp.Handler(fakemcp.Options{}) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gateway.Stop)
			dir := t.TempDir()
			cfg := writeTemp(t, dir, "pneumatube.yaml", "upstream:\n  name: demo\n  url: "+gateway.URL()+"\n"+tt.settings)
			s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
			session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true})
			gateway.Stop()

			got := callTool(t, session, "execute", map[string]any{"code": `return await echo({text: "x"});`})
			s.stopAndWait(t)

			if !strings.Contains(got, `"ok":false`) || !strings.Contains(got, tt.want) {
				t.Errorf("reply = %s, want a failure that carries %s", got, tt.want)
			}
			if tt.wantNot != "" && strings.Contains(got, tt.wantNot) {
				t.Errorf("reply = %s, want no %s", got, tt.wantNot)
			}
		})
	}
}
