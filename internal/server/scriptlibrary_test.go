package server_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const inventoryScript = "script_proxmox_inventory"

func TestSavedInventoryThroughMCP(t *testing.T) {
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles()[0].Scripts) != 0 || len(profile.Scripts) != 1 {
		t.Fatal("the example should enable the inventory only on the reviewed profile")
	}
	h := start(t, setup{
		inventory: true, withDeno: true, policy: policy.Config{AllowWrites: []string{"create_item"}},
		profiles: []profileSetup{
			{name: "reviewed", scripts: profile.Scripts},
			{name: "restricted", scripts: profile.Scripts, policy: policy.Config{Deny: []string{"proxmox_get_vms"}}},
			{name: "excluded", scripts: profile.Scripts, policy: policy.Config{Deny: []string{"script_*"}}},
			{name: "partial", scripts: append(slices.Clone(profile.Scripts), loadDocsScript(t, pinnedDocs)...), policy: policy.Config{Deny: []string{"proxmox_get_vms"}}},
		},
	})
	baseline, reviewed := h.connect(t, ""), h.connectProfile(t, "reviewed", "")
	restricted := h.connectProfile(t, "restricted", "")
	excluded := h.connectProfile(t, "excluded", "")
	for _, session := range []*mcp.ClientSession{baseline, restricted, excluded} {
		assertSavedRecipeDiscovery(t, session, "proxmox inventory", inventoryScript, false)
	}
	assertSavedRecipeDiscovery(t, reviewed, "proxmox inventory", inventoryScript, true)
	partial := h.connectProfile(t, "partial", "")
	assertSavedRecipeDiscovery(t, partial, "search docs", docsScript, true)
	if got := partial.InitializeResult().Instructions; strings.Contains(got, inventoryScript) {
		t.Errorf("instructions for the partial profile advertise its unavailable inventory recipe: %q", got)
	}

	desc := text(t, call(t, reviewed, "describe", map[string]any{"names": []string{inventoryScript}, "format": "full"}))
	for _, want := range []string{"include_offline: boolean", "vm_count: number", "put the argument object in arguments"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description lacks %q: %s", want, desc)
		}
	}
	for _, scenario := range []struct {
		includeOffline bool
		want           string
	}{
		{true, `{"offline_nodes":1,"online_nodes":2,"vm_count":3}`},
		{false, `{"offline_nodes":0,"online_nodes":2,"vm_count":3}`},
	} {
		reply := callSaved(t, reviewed, map[string]any{"script": inventoryScript, "arguments": map[string]any{
			"include_offline": scenario.includeOffline,
		}})
		var value map[string]int
		if err := json.Unmarshal(reply.Result, &value); err != nil {
			t.Fatalf("saved inventory result is not a count object: %s", reply.Result)
		}
		normalized, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if !reply.OK || string(normalized) != scenario.want || reply.Script == nil ||
			reply.Script.Name != inventoryScript || reply.Script.SHA256 != profile.Scripts[0].SHA256 {
			t.Fatalf("saved inventory reply = %+v, result = %s; want %s and source identity", reply, reply.Result, scenario.want)
		}
		var calls []string
		for _, call := range reply.Calls {
			calls = append(calls, call.Name)
			if call.Origin == "" || call.Outcome != "ok" {
				t.Fatalf("upstream call evidence: %+v", call)
			}
		}
		if !slices.Equal(calls, []string{"proxmox_get_nodes", "proxmox_get_vms"}) {
			t.Fatalf("upstream calls: %v", calls)
		}
	}

	for _, args := range []map[string]any{
		{"script": inventoryScript},
		{"script": inventoryScript, "arguments": map[string]any{"include_offline": "true"}},
		{"script": inventoryScript, "arguments": map[string]any{"include_offline": true, "extra": true}},
	} {
		reply := callSaved(t, reviewed, args)
		if reply.OK || reply.Error == nil || reply.Error.Type != "invalid_script_arguments" || len(reply.Calls) != 0 {
			t.Fatalf("invalid arguments were not refused before dispatch: %+v", reply)
		}
	}
	ambiguous := callSaved(t, reviewed, map[string]any{
		"code": "", "script": inventoryScript, "arguments": map[string]any{"include_offline": true},
	})
	if ambiguous.OK || ambiguous.Error == nil || ambiguous.Error.Type != "invalid_execute" {
		t.Fatalf("mixed execution modes were not refused: %+v", ambiguous)
	}
	denied := callSaved(t, excluded, map[string]any{"script": inventoryScript, "arguments": map[string]any{"include_offline": true}})
	if denied.OK || denied.Error == nil || denied.Error.Type != "script_unavailable" || len(denied.Calls) != 0 {
		t.Fatalf("profile deny pattern was not applied to the saved script: %+v", denied)
	}
	if got := execute(t, reviewed, `return typeof script_proxmox_inventory;`); !got.OK || string(got.Result) != `"undefined"` {
		t.Fatalf("saved script was exposed inside an ad hoc script: %+v", got)
	}

	for i := range h.tools {
		if h.tools[i].Name == "proxmox_get_vms" {
			h.tools[i].Annotations.ReadOnly = false
		}
	}
	h.srv.SetTools(h.tools)
	unavailable := callSaved(t, reviewed, map[string]any{"script": inventoryScript, "arguments": map[string]any{
		"include_offline": true,
	}})
	if unavailable.OK || unavailable.Error == nil || unavailable.Error.Type != "script_unavailable" ||
		len(unavailable.Calls) != 0 {
		t.Fatalf("saved script survived loss of a read dependency: %+v", unavailable)
	}
}

func TestSavedRunReceivesOnlyReviewedFunctionsAndRejectsOutOfContractResult(t *testing.T) {
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, setup{
		inventory: true, scripts: profile.Scripts, policy: policy.Config{AllowWrites: []string{"create_item"}},
		limits: runner.Limits{MaxCalls: 2}, token: inboundToken, resultHandles: true,
		wrapExecutor: func(_ server.Executor) server.Executor {
			return inventoryExecutor{t: t}
		},
	})
	session := h.connect(t, inboundToken)
	reply := callSaved(t, session, map[string]any{"script": inventoryScript, "arguments": map[string]any{"include_offline": true}})
	if reply.OK || reply.Error == nil || reply.Error.Type != "invalid_script_result" || string(reply.Result) != "null" {
		t.Fatalf("out-of-contract result escaped: %+v", reply)
	}
	h.tools = append(h.tools, upstream.Tool{Name: inventoryScript})
	h.srv.SetTools(h.tools)
	reply = callSaved(t, session, map[string]any{"script": inventoryScript, "arguments": map[string]any{"include_offline": true}})
	if reply.OK || reply.Error == nil || reply.Error.Type != "script_unavailable" {
		t.Fatalf("did not refuse a name collision: %+v", reply)
	}
}

func TestSavedRunStopsForwardingAfterCatalogueRevokesReadDependency(t *testing.T) {
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	for _, asTool := range []bool{false, true} {
		name := "execute"
		if asTool {
			name = inventoryScript
		}
		t.Run(name, func(t *testing.T) {
			var h *harness
			setup := setup{
				inventory: true, scripts: profile.Scripts,
				wrapExecutor: func(_ server.Executor) server.Executor {
					return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
						return revokeInventoryDependency(ctx, t, h, req)
					})
				},
			}
			if asTool {
				setup.scriptTools = []string{inventoryScript}
			}
			h = start(t, setup)
			session := h.connect(t, "")
			args := map[string]any{"include_offline": true}
			if !asTool {
				args = map[string]any{"script": inventoryScript, "arguments": args}
			}
			reply := call(t, session, name, args)
			if !reply.IsError || !strings.Contains(text(t, reply), "saved script became unavailable during execution") {
				t.Fatalf("revoked execution returned %+v", reply)
			}
		})
	}
}

func revokeInventoryDependency(ctx context.Context, t *testing.T, h *harness, req runner.Request) (runner.Result, error) {
	t.Helper()
	if _, err := req.Handler(ctx, 1, "proxmox_get_nodes", json.RawMessage(`{}`)); err != nil {
		t.Errorf("first call before revocation: %v", err)
	}
	remaining := slices.DeleteFunc(slices.Clone(h.tools), func(tool upstream.Tool) bool {
		return tool.Name == "proxmox_get_vms"
	})
	h.srv.SetTools(remaining)
	_, err := req.Handler(ctx, 2, "proxmox_get_vms", json.RawMessage(`{}`))
	if err == nil {
		t.Error("call after revocation succeeded")
		return runner.Result{OK: true}, nil
	}
	info, _ := guidance.Of(err)
	if info.Kind != guidance.KindRefused || info.Retry != guidance.RetryNo {
		t.Errorf("call after revocation guidance = %+v, want refused and no retry", info)
	}
	return runner.Result{Error: &runner.ErrorInfo{Type: "Error", Message: err.Error()}}, nil
}

type testExecutor func(context.Context, runner.Request) (runner.Result, error)

func (f testExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	return f(ctx, req)
}

func callSaved(t *testing.T, session *mcp.ClientSession, args map[string]any) server.ExecuteReply {
	t.Helper()
	result := call(t, session, "execute", args)
	var reply server.ExecuteReply
	if err := json.Unmarshal([]byte(text(t, result)), &reply); err != nil {
		t.Fatalf("execute result is not an execution reply: %v, %s", err, text(t, result))
	}
	structured, err := json.Marshal(result.StructuredContent)
	var fromText, fromStructured map[string]any
	if err != nil || json.Unmarshal(structured, &fromStructured) != nil ||
		json.Unmarshal([]byte(text(t, result)), &fromText) != nil || !reflect.DeepEqual(fromText, fromStructured) {
		t.Fatalf("structured and text replies disagree: %s, %s, %v", structured, text(t, result), err)
	}
	if reply.OK == result.IsError {
		t.Fatalf("MCP error flag disagrees with execution reply: %+v", reply)
	}
	return reply
}

type inventoryExecutor struct{ t *testing.T }

func (e inventoryExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	if req.Language != runner.TypeScript || req.Limits.MaxCalls != 2 ||
		!slices.Equal(req.Functions, []string{"proxmox_get_nodes", "proxmox_get_vms"}) {
		e.t.Errorf("unexpected runner settings: language=%s max calls=%d functions=%v", req.Language, req.Limits.MaxCalls, req.Functions)
	}
	if _, err := req.Handler(ctx, 1, "create_item", json.RawMessage(`{}`)); err == nil {
		e.t.Error("the saved script dispatch allowed a write outside its manifest")
	}
	if _, err := req.Handler(ctx, 2, "list_items", json.RawMessage(`{}`)); err == nil {
		e.t.Error("the saved script dispatch allowed a read outside its manifest")
	}
	if _, err := req.Handler(ctx, 3, "pneumatube_read_handle", json.RawMessage(`{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)); err == nil || strings.Contains(err.Error(), "result handle") {
		e.t.Error("the saved script reached the ad hoc result handle handler")
	}
	return runner.Result{OK: true, Value: json.RawMessage(`{"online_nodes":"two"}`)}, nil
}
