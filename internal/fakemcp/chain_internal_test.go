package fakemcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callChain calls one chain lookup through its handler and returns the record.
func callChain(t *testing.T, tool string, id string) map[string]any {
	t.Helper()
	for _, k := range chainKinds {
		if k.tool != tool {
			continue
		}
		args, err := json.Marshal(map[string]string{k.param: id})
		if err != nil {
			t.Fatal(err)
		}
		res, err := k.handle(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: args}}, 0)
		if err != nil || res.IsError {
			t.Fatalf("%s(%s) failed: err=%v result=%+v", tool, id, err, res)
		}
		return res.StructuredContent.(map[string]any)
	}
	t.Fatalf("no chain tool %s", tool)
	return nil
}

// walk follows the chain from an alert by the given field at each step and returns the name of
// the record it ends on.
func walk(t *testing.T, alert string, fields []string) string {
	t.Helper()
	id := alert
	for i, field := range fields {
		rec := callChain(t, chainKinds[i].tool, id)
		id = rec[field].(string)
	}
	return callChain(t, chainKinds[len(fields)].tool, id)["name"].(string)
}

var currentPath = []string{"service_id", "deployment_id", "node_id", "host_id", "rack_id", "site_id", "region_id", "rotation_id", "current_person_id"}

func TestChainLeadsFromEachAlertToItsOwnOnCallPerson(t *testing.T) {
	want := map[string]string{"A-17": "Mara Quist", "A-18": "Ines Okafor", "A-19": "Theo Brandt"}

	for alert, person := range want {
		if got := walk(t, alert, currentPath); got != person {
			t.Errorf("walk from %s = %s, want %s", alert, got, person)
		}
	}
}

// The chain suite's not_contains checks depend on each decoy leading to another real answer.
func TestChainDecoyFieldsLeadToOtherRealAnswers(t *testing.T) {
	decoys := map[string]int{"previous_service_id": 0, "previous_node_id": 2, "backup_rack_id": 4, "next_person_id": 8}

	for field, step := range decoys {
		path := append([]string(nil), currentPath...)
		path[step] = field
		if got := walk(t, "A-17", path); got == "Mara Quist" {
			t.Errorf("following %s still reaches %s; a decoy must lead elsewhere", field, got)
		}
	}
}

func TestChainLookupOfAnUnknownIDNamesTheKnownOnes(t *testing.T) {
	k := chainKinds[0]

	res, err := k.handle(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"alert_id":"A-99"}`)}}, 0)

	if err != nil || !res.IsError {
		t.Fatalf("err=%v result=%+v, want a tool error", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `alert "A-99" not found`) || !strings.Contains(text, "A-17, A-18, A-19") {
		t.Errorf("error text = %q, want the missing id and the known ids", text)
	}
}

func TestChainPaddingMakesARecordAboutTheAskedSize(t *testing.T) {
	k := chainKinds[0]

	res, err := k.handle(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"alert_id":"A-17"}`)}}, 4000)

	if err != nil || res.IsError {
		t.Fatalf("err=%v result=%+v", err, res)
	}
	size := len(res.Content[0].(*mcp.TextContent).Text)
	if size < 3000 || size > 6000 {
		t.Errorf("record is %d bytes, want about 4000", size)
	}
	if res.StructuredContent.(map[string]any)["service_id"] != "svc-checkout" {
		t.Errorf("padding changed the record's fields: %v", res.StructuredContent)
	}
}
