package fakemcp_test

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

func toolNames(t *testing.T, opts fakemcp.Options) []string {
	t.Helper()
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := fakemcp.NewServer(opts).Connect(context.Background(), serverEnd, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	var names []string
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	return names
}

// The benchmark compares 30 tools with 370, the smaller set being part of the larger.
func TestExtraToolsAddToTheChainCatalogueWithoutReplacingAny(t *testing.T) {
	small := toolNames(t, fakemcp.Options{Chain: true})
	large := toolNames(t, fakemcp.Options{Chain: true, ExtraTools: 340, PageSize: 1000})

	have := map[string]bool{}
	for _, name := range large {
		have[name] = true
	}
	if len(small) != fakemcp.ChainCatalogueSize || len(large) != len(small)+340 || len(have) != len(large) {
		t.Fatalf("got %d and %d tools, %d distinct", len(small), len(large), len(have))
	}
	for _, name := range small {
		if !have[name] {
			t.Errorf("%s is missing from the larger catalogue", name)
		}
	}
}
