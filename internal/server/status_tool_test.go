package server_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/server"
)

// The optional status tool: off unless asked for, and then a fourth tool with a short description.

// listedTools returns the tools a client sees, ordered by name.
func listedTools(t *testing.T, s setup) []*mcp.Tool {
	t.Helper()
	listed, err := start(t, s).connect(t, "").ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := listed.Tools
	slices.SortFunc(tools, func(a, b *mcp.Tool) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return tools
}

func toolNames(tools []*mcp.Tool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

func marshal(t *testing.T, value any) string {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestTheStatusToolIsAbsentByDefaultAndPresentWhenEnabled(t *testing.T) {
	off := listedTools(t, setup{})
	on := listedTools(t, setup{statusTool: true})

	if want := []string{"describe", "execute", "search"}; !slices.Equal(toolNames(off), want) {
		t.Errorf("tools by default = %v, want %v", toolNames(off), want)
	}
	if want := []string{"describe", "execute", "search", "status"}; !slices.Equal(toolNames(on), want) {
		t.Errorf("tools with the status tool on = %v, want %v", toolNames(on), want)
	}
}

func TestEnablingTheStatusToolLeavesTheOtherThreeToolsByteForByteAsTheyWere(t *testing.T) {
	off := listedTools(t, setup{})
	on := listedTools(t, setup{statusTool: true})

	for i, tool := range off {
		if got, want := marshal(t, on[i]), marshal(t, tool); got != want {
			t.Errorf("tool %s differs with the status tool on:\n got %s\nwant %s", tool.Name, got, want)
		}
	}
}

func TestTheStatusToolIsAccountedForInTheSizeBudgets(t *testing.T) {
	off := listedTools(t, setup{})
	on := listedTools(t, setup{statusTool: true})

	offBytes, onBytes := len(marshal(t, off)), len(marshal(t, on))
	statusBytes := len(marshal(t, on[len(on)-1]))
	descriptions := 0
	for _, tool := range on {
		if tool.Name != server.ToolStatus {
			descriptions += len(tool.Description)
		}
	}
	t.Logf("tool list: %d bytes without the status tool (budget %d), %d with it (budget %d); the status tool is %d bytes (budget %d)",
		offBytes, server.MaxToolListBytes, onBytes, server.MaxToolListBytes+server.MaxStatusToolBytes, statusBytes, server.MaxStatusToolBytes)
	if offBytes > server.MaxToolListBytes {
		t.Errorf("the tool list takes %d bytes without the status tool, over the budget of %d", offBytes, server.MaxToolListBytes)
	}
	if statusBytes > server.MaxStatusToolBytes {
		t.Errorf("the status tool takes %d bytes, over its budget of %d", statusBytes, server.MaxStatusToolBytes)
	}
	if onBytes > server.MaxToolListBytes+server.MaxStatusToolBytes {
		t.Errorf("the tool list takes %d bytes with the status tool, over the budgets of %d and %d together", onBytes, server.MaxToolListBytes, server.MaxStatusToolBytes)
	}
	if descriptions > server.MaxDescriptionBytes {
		t.Errorf("the other three descriptions take %d bytes beside the status tool, over the budget of %d", descriptions, server.MaxDescriptionBytes)
	}
}

// statusReply is the part of the status tool's answer the tests read.
type statusReply struct {
	Ready     bool   `json:"ready"`
	Reason    string `json:"reason"`
	Upstreams []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"upstreams"`
	Server struct {
		Slots struct {
			InUse int `json:"in_use"`
			Limit int `json:"limit"`
		} `json:"slots"`
	} `json:"server"`
}

func callStatus(t *testing.T, session *mcp.ClientSession) (statusReply, *mcp.CallToolResult) {
	t.Helper()
	res := call(t, session, server.ToolStatus, map[string]any{})
	var got statusReply
	if err := json.Unmarshal([]byte(text(t, res)), &got); err != nil {
		t.Fatalf("the status tool's text is not the snapshot: %v", err)
	}
	return got, res
}

func TestTheStatusToolReportsTheUpstreamAndTheSlotsAndFollowsAnOutage(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, statusTool: true, maxConcurrent: 3})
	session := h.connect(t, "")

	before, _ := callStatus(t, session)
	h.gateway.Stop()
	execute(t, session, `return await echo({text: "x"});`)
	after, res := callStatus(t, session)

	if !before.Ready || len(before.Upstreams) != 1 || before.Upstreams[0].Name != "fake" || before.Upstreams[0].State != "ok" || before.Server.Slots.Limit != 3 || before.Server.Slots.InUse != 0 {
		t.Errorf("before = %+v, want ready, fake ok and 0 of 3 slots in use", before)
	}
	if after.Ready || after.Upstreams[0].State != "unreachable" || after.Reason == "" {
		t.Errorf("after = %+v, want not ready, fake unreachable and a reason", after)
	}
	if res.IsError || res.StructuredContent == nil {
		t.Errorf("result error=%v structured=%v, want a report with structured content: a server that is down is still answered", res.IsError, res.StructuredContent)
	}
}
