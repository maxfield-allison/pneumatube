package fakemcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The chain fixture is a path of ten lookups, each needing an id from the one before it:
//
//	alert -> service -> deployment -> node -> host -> rack -> site -> region -> rotation -> person
//
// It exists to measure whether a model keeps its place in a long dependent chain of tool calls,
// the case where plain tool calling piles every result into the conversation. Three alerts follow
// three separate paths. Several records carry a decoy id (previous_service_id, previous_node_id,
// backup_rack_id, next_person_id) that leads down another real path, so a model that takes the
// wrong field gets a plausible but wrong answer rather than an error. The data is invented.

// chainKind is one step of the chain: its tool, the argument that names a record, and the records.
type chainKind struct {
	tool        string
	param       string
	noun        string
	description string
	// fields are the record's properties other than id, and each record holds their values in
	// the same order.
	fields  []string
	records map[string][]string
}

// fieldName is the property most kinds share.
const fieldName = "name"

// The ids repeat by design: each appears where its record is defined and where another record
// refers to it.
//
//nolint:goconst // fixture data; naming each id as a constant would hide the links it shows
var chainKinds = []chainKind{
	{
		tool: "get_alert", param: "alert_id", noun: "alert",
		description: "Look up one alert by id, such as A-17.",
		fields:      []string{"summary", "service_id", "previous_service_id"},
		records: map[string][]string{
			"A-17": {"Checkout latency over 2s", "svc-checkout", "svc-search"},
			"A-18": {"Search error rate over 5%", "svc-search", "svc-billing"},
			"A-19": {"Billing queue backlog", "svc-billing", "svc-checkout"},
		},
	},
	{
		tool: "get_service", param: "service_id", noun: "service",
		description: "Look up one service by id.",
		fields:      []string{fieldName, "deployment_id"},
		records: map[string][]string{
			"svc-checkout": {"checkout", "dep-checkout"},
			"svc-search":   {"search", "dep-search"},
			"svc-billing":  {"billing", "dep-billing"},
		},
	},
	{
		tool: "get_deployment", param: "deployment_id", noun: "deployment",
		description: "Look up one deployment by id: its image and the node it runs on now.",
		fields:      []string{"image", "node_id", "previous_node_id"},
		records: map[string][]string{
			"dep-checkout": {"checkout:4.2.1", "node-k7", "node-k2"},
			"dep-search":   {"search:2.0.3", "node-k2", "node-k9"},
			"dep-billing":  {"billing:1.8.0", "node-k9", "node-k7"},
		},
	},
	{
		tool: "get_node", param: "node_id", noun: "node",
		description: "Look up one cluster node by id and the host under it.",
		fields:      []string{fieldName, "host_id"},
		records: map[string][]string{
			"node-k7": {"k7", "host-orca"},
			"node-k2": {"k2", "host-heron"},
			"node-k9": {"k9", "host-lynx"},
		},
	},
	{
		tool: "get_host", param: "host_id", noun: "host",
		description: "Look up one physical host by id and the rack it sits in.",
		fields:      []string{fieldName, "rack_id", "backup_rack_id"},
		records: map[string][]string{
			"host-orca":  {"orca", "rack-r14", "rack-r03"},
			"host-heron": {"heron", "rack-r03", "rack-r22"},
			"host-lynx":  {"lynx", "rack-r22", "rack-r14"},
		},
	},
	{
		tool: "get_rack", param: "rack_id", noun: "rack",
		description: "Look up one rack by id and the site it stands in.",
		fields:      []string{fieldName, "site_id"},
		records: map[string][]string{
			"rack-r14": {"R14", "site-dal"},
			"rack-r03": {"R03", "site-ord"},
			"rack-r22": {"R22", "site-sea"},
		},
	},
	{
		tool: "get_site", param: "site_id", noun: "site",
		description: "Look up one site by id and its region.",
		fields:      []string{fieldName, "region_id"},
		records: map[string][]string{
			"site-dal": {"Dallas Two", "reg-south"},
			"site-ord": {"Chicago One", "reg-central"},
			"site-sea": {"Seattle Three", "reg-west"},
		},
	},
	{
		tool: "get_region", param: "region_id", noun: "region",
		description: "Look up one region by id and its on-call rotation.",
		fields:      []string{fieldName, "rotation_id"},
		records: map[string][]string{
			"reg-south":   {"South", "rot-south"},
			"reg-central": {"Central", "rot-central"},
			"reg-west":    {"West", "rot-west"},
		},
	},
	{
		tool: "get_rotation", param: "rotation_id", noun: "rotation",
		description: "Look up one on-call rotation by id: who is on call now and who is next.",
		fields:      []string{fieldName, "current_person_id", "next_person_id"},
		records: map[string][]string{
			"rot-south":   {"South on-call", "p-mara", "p-theo"},
			"rot-central": {"Central on-call", "p-ines", "p-mara"},
			"rot-west":    {"West on-call", "p-theo", "p-ines"},
		},
	},
	{
		tool: "get_person", param: "person_id", noun: "person",
		description: "Look up one person by id.",
		fields:      []string{fieldName},
		records: map[string][]string{
			"p-mara": {"Mara Quist"},
			"p-theo": {"Theo Brandt"},
			"p-ines": {"Ines Okafor"},
		},
	},
}

// eventBytes is about the size of one padding event as JSON.
const eventBytes = 120

// addChain adds the ten chain lookups. With pad above zero, each record also carries a list of
// recent events of about pad bytes, so that a result weighs what a real API record does and a
// plain tool-calling conversation grows with every step.
func addChain(server *mcp.Server, pad int) {
	for _, k := range chainKinds {
		server.AddTool(k.toolDef(pad > 0), func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return k.handle(ctx, req, pad)
		})
	}
}

// chainEvents is the padding of one record: n invented health-check events, the same every time.
func chainEvents(noun, id string, n int) []any {
	events := make([]any, n)
	for i := range n {
		events[i] = map[string]any{
			"at":      fmt.Sprintf("2026-12-04T%02d:%02d:00Z", (i/60)%24, i%60),
			"kind":    "health_check",
			"message": fmt.Sprintf("%s %s check %d passed: p95 latency %d ms, 0 errors, 3 of 3 probes", noun, id, i+1, 10+i%37),
		}
	}
	return events
}

func (k chainKind) toolDef(padded bool) *mcp.Tool {
	props := map[string]any{"id": stringSchema("")}
	for _, f := range k.fields {
		props[f] = stringSchema("")
	}
	if padded {
		props["events"] = arrayOf(object(map[string]any{"at": stringSchema(""), "kind": stringSchema(""), "message": stringSchema("")}))
	}
	return &mcp.Tool{
		Name:         k.tool,
		Description:  k.description,
		Annotations:  readOnly(),
		InputSchema:  object(map[string]any{k.param: stringSchema("The " + k.noun + " id.")}, k.param),
		OutputSchema: object(props, "id"),
	}
}

func (k chainKind) handle(_ context.Context, req *mcp.CallToolRequest, pad int) (*mcp.CallToolResult, error) {
	var args map[string]any
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	id, _ := args[k.param].(string) // a missing or non-string id is reported as not found below
	rec, ok := k.records[id]
	if !ok {
		return errorResult(fmt.Sprintf("%s %q not found; known ids: %s", k.noun, id, k.knownIDs())), nil
	}
	structured := map[string]any{"id": id}
	for i, field := range k.fields {
		structured[field] = rec[i]
	}
	if pad > 0 {
		structured["events"] = chainEvents(k.noun, id, max(1, pad/eventBytes))
	}
	text, err := json.Marshal(structured)
	if err != nil {
		return nil, fmt.Errorf("encoding %s %s: %w", k.noun, id, err)
	}
	res := textResult(string(text))
	res.StructuredContent = structured
	return res, nil
}

// knownIDs lists the kind's ids, sorted, so a model that guessed an id can recover.
func (k chainKind) knownIDs() string {
	return strings.Join(slices.Sorted(maps.Keys(k.records)), ", ")
}
