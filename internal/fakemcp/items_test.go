package fakemcp_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// A script that asks for one row and reads total must still learn how many items match.
func TestListItemsCountsEveryMatchWhateverTheLimit(t *testing.T) {
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := fakemcp.NewServer(fakemcp.Options{}).Connect(context.Background(), serverEnd, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), clientEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "list_items", Arguments: map[string]any{"status": "open", "limit": 1},
	})

	if err != nil || res.IsError {
		t.Fatalf("call failed: %v %+v", err, res)
	}
	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Items []any `json:"items"`
		Total int   `json:"total"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Total != 2 {
		t.Errorf("got %d items and total %d, want 1 and 2", len(got.Items), got.Total)
	}
}
