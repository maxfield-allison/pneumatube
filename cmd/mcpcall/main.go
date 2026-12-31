// Command mcpcall calls one tool on an MCP server over streamable HTTP and prints the reply. It
// is a development aid for trying `pneumatube serve` by hand, not part of the product.
//
//	go run ./cmd/mcpcall -url http://127.0.0.1:8787/mcp tools
//	go run ./cmd/mcpcall -url http://127.0.0.1:8787/mcp search '{"query":"items"}'
//	go run ./cmd/mcpcall -url http://127.0.0.1:8787/mcp -token-env MCP_TOKEN execute '{"code":"return 1;"}'
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/cmd/internal/terminal"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const callTimeout = 2 * time.Minute

var errRedirect = errors.New("redirect refused")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// bearerTransport adds the bearer token to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	out := &terminal.Writer{Destination: stdout}
	defer out.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
	stdout = out
	diagnostics := &terminal.Writer{Destination: stderr}
	defer diagnostics.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
	stderr = diagnostics
	fs := flag.NewFlagSet("mcpcall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "MCP endpoint, for example http://127.0.0.1:8787/mcp (required)")
	tokenEnv := fs.String("token-env", "", "name of the environment variable that holds the bearer token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if *url == "" || len(rest) == 0 || len(rest) > 2 {
		fmt.Fprintln(stderr, "usage: mcpcall -url <endpoint> [-token-env NAME] tools | <tool> ['<json arguments>']")
		return 2
	}
	httpClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirect
		},
	}
	if *tokenEnv != "" {
		httpClient.Transport = bearerTransport{token: os.Getenv(*tokenEnv)}
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	// This version identifies the example client in MCP handshakes.
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpcall", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: *url, HTTPClient: httpClient, DisableStandaloneSSE: true}, nil)
	if err != nil {
		reportError(stderr, "connecting", err)
		return 1
	}
	defer session.Close() //nolint:errcheck // the command is ending; nothing can act on a close error

	if rest[0] == "tools" {
		return listTools(ctx, session, stdout, stderr)
	}
	return callTool(ctx, session, rest, stdout, stderr)
}

func listTools(ctx context.Context, session *mcp.ClientSession, stdout, stderr io.Writer) int {
	tools, err := readTools(ctx, session)
	if err != nil {
		reportError(stderr, "listing tools", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(tools); err != nil {
		fmt.Fprintf(stderr, "mcpcall: writing the list: %v\n", err)
		return 1
	}
	return 0
}

// readTools follows the pages of the tool list within the limits the dispatcher puts on an
// upstream server. A list over a limit is an error, never a shortened list.
func readTools(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	tools := make([]*mcp.Tool, 0)
	seen := map[string]bool{}
	var cursor string
	for range upstream.MaxPages {
		page, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		if len(tools)+len(page.Tools) > upstream.MaxTools {
			return nil, fmt.Errorf("the server listed more than %d tools", upstream.MaxTools)
		}
		tools = append(tools, page.Tools...)
		cursor = page.NextCursor
		if cursor == "" {
			return tools, nil
		}
		if seen[cursor] {
			return nil, errors.New("the server repeated a page cursor")
		}
		seen[cursor] = true
	}
	return nil, fmt.Errorf("the server listed more than %d pages", upstream.MaxPages)
}

func callTool(ctx context.Context, session *mcp.ClientSession, rest []string, stdout, stderr io.Writer) int {
	var arguments map[string]any
	if len(rest) == 2 {
		if err := json.Unmarshal([]byte(rest[1]), &arguments); err != nil {
			fmt.Fprintf(stderr, "mcpcall: the arguments must be a JSON object: %v\n", err)
			return 2
		}
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: rest[0], Arguments: arguments})
	if err != nil {
		reportError(stderr, "calling "+rest[0], err)
		return 1
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			fmt.Fprintln(stdout, tc.Text)
		}
	}
	if res.IsError {
		return 1
	}
	return 0
}

func reportError(stderr io.Writer, action string, err error) {
	if errors.Is(err, errRedirect) {
		// The HTTP client's error includes the redirect target, which need not be safe to print.
		err = errRedirect
	}
	fmt.Fprintf(stderr, "mcpcall: %s: %v\n", action, err)
}
