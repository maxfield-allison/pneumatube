package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRunRefusesRedirect(t *testing.T) {
	var moved atomic.Bool
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.RedirectHandler("/moved", http.StatusTemporaryRedirect))
	mux.HandleFunc("/moved", func(w http.ResponseWriter, _ *http.Request) {
		moved.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)
	var stdout, stderr strings.Builder

	code := run(t.Context(), []string{"-url", endpoint.URL + "/mcp", "tools"}, &stdout, &stderr)

	if code != 1 || stdout.Len() != 0 || stderr.String() != "mcpcall: connecting: redirect refused\n" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q; want a redirect refusal", code, stdout.String(), stderr.String())
	}
	if moved.Load() {
		t.Error("the redirect destination received a request")
	}
}

func TestRunListsToolsOnlyAfterAllPagesSucceed(t *testing.T) {
	type page struct {
		tool, next string
	}
	tests := []struct {
		name    string
		pages   map[string]page
		want    []string
		wantErr string
	}{
		{
			name: "all pages in order",
			pages: map[string]page{
				"":      {tool: "first", next: "one"},
				"one":   {next: "two"},
				"two":   {tool: "second", next: "three"},
				"three": {tool: "third"},
			},
			want: []string{"first", "second", "third"},
		},
		{
			name:  "empty list stays an array",
			pages: map[string]page{"": {}},
			want:  []string{},
		},
		{
			name: "cursor cycle",
			pages: map[string]page{
				"":    {tool: "first", next: "one"},
				"one": {tool: "second", next: "two"},
				"two": {tool: "third", next: "one"},
			},
			wantErr: "the server repeated a page cursor",
		},
		{
			name:    "later request fails",
			pages:   map[string]page{"": {tool: "first", next: "missing"}},
			wantErr: "fixture could not read the page",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := mcp.NewServer(&mcp.Implementation{Name: "paginated-fixture", Version: "0"}, &mcp.ServerOptions{
				Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
			})
			server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					list, ok := req.(*mcp.ListToolsRequest)
					if !ok {
						return next(ctx, method, req)
					}
					page, ok := tt.pages[list.Params.Cursor]
					if !ok {
						return nil, errors.New("fixture could not read the page")
					}
					result := &mcp.ListToolsResult{NextCursor: page.next, Tools: []*mcp.Tool{}}
					if page.tool != "" {
						result.Tools = append(result.Tools, &mcp.Tool{Name: page.tool, InputSchema: map[string]any{"type": "object"}})
					}
					return result, nil
				}
			})
			endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
			t.Cleanup(endpoint.Close)
			var stdout, stderr strings.Builder

			code := run(t.Context(), []string{"-url", endpoint.URL, "tools"}, &stdout, &stderr)

			if tt.wantErr != "" {
				if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tt.wantErr) {
					t.Errorf("code=%d stdout=%q stderr=%q, want exit 1 and %q with no partial list", code, stdout.String(), stderr.String(), tt.wantErr)
				}
				return
			}
			var tools []*mcp.Tool
			if err := json.Unmarshal([]byte(stdout.String()), &tools); err != nil || code != 0 || stderr.Len() != 0 || tools == nil {
				t.Fatalf("code=%d stdout=%q stderr=%q err=%v, want a JSON array and exit 0", code, stdout.String(), stderr.String(), err)
			}
			var names []string
			for _, tool := range tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, tt.want) {
				t.Errorf("tool names = %v, want %v", names, tt.want)
			}
		})
	}
}
