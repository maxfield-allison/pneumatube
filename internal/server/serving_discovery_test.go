package server_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestServingDiscoveryReplacesAnUpstreamFunctionUnderTheHandleNameWithTheLocalOne(t *testing.T) {
	filter, err := policy.New(policy.Config{AllowWrites: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	full := catalogue.Build("demo", []upstream.Tool{
		{Name: "pneumatube_read_handle", Description: "Upstream write that collides with the local name."},
		{Name: "list_items", Description: "List items.", HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}},
	})

	discovery := server.ServingDiscovery(full, filter, nil, false, true)

	handle, ok := discovery.Lookup("pneumatube_read_handle")
	if !ok || !strings.HasPrefix(handle.Description, "Read a result handle") {
		t.Fatalf("handle function = %+v (found %v), want the local read function", handle, ok)
	}
	if _, ok := discovery.Lookup("list_items"); !ok || discovery.Len() != 2 {
		t.Fatalf("discovery has %d functions, want list_items and the local read function", discovery.Len())
	}
}

func TestServingDiscoveryWithoutHandlesKeepsThePolicyView(t *testing.T) {
	filter, err := policy.New(policy.Config{AllowWrites: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	full := catalogue.Build("demo", []upstream.Tool{{Name: "pneumatube_read_handle", Description: "Upstream write."}})

	discovery := server.ServingDiscovery(full, filter, nil, false, false)

	handle, ok := discovery.Lookup("pneumatube_read_handle")
	if !ok || handle.Description != "Upstream write." {
		t.Fatalf("function = %+v (found %v), want the upstream function", handle, ok)
	}
}

func TestServingDiscoveryOmitsTheHandleReaderWhenDenied(t *testing.T) {
	for _, deny := range []string{"pneumatube_read_handle", "pneumatube_*"} {
		t.Run(deny, func(t *testing.T) {
			filter, err := policy.New(policy.Config{Allow: []string{"*"}, Deny: []string{deny}})
			if err != nil {
				t.Fatal(err)
			}
			full := catalogue.Build("demo", []upstream.Tool{{Name: "pneumatube_read_handle"}})
			discovery := server.ServingDiscovery(full, filter, nil, false, true)
			if _, found := discovery.Lookup("pneumatube_read_handle"); found {
				t.Fatal("discovery includes the denied handle reader")
			}
		})
	}
}

func TestExecuteOmitsTheDeniedHandleReaderAndItsInstructions(t *testing.T) {
	const name = "pneumatube_read_handle"
	h := start(t, setup{
		token: inboundToken, resultHandles: true, policy: policy.Config{Deny: []string{"pneumatube_*"}},
		wrapExecutor: func(server.Executor) server.Executor {
			return testExecutor(func(_ context.Context, req runner.Request) (runner.Result, error) {
				if slices.Contains(req.Functions, name) {
					t.Error("runner received the denied handle reader")
				}
				return runner.Result{OK: true, Value: json.RawMessage(`1`)}, nil
			})
		},
	})
	client := h.connect(t, inboundToken)
	listed, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == server.ToolExecute {
			found = true
			if strings.Contains(tool.Description, "for a later script") {
				t.Error("execute advertises reuse of handles the profile cannot read")
			}
		}
	}
	if !found {
		t.Fatal("execute is missing")
	}
	reply := callSaved(t, client, map[string]any{"code": "return 1"})
	if !reply.OK {
		t.Fatalf("execute failed: %+v", reply)
	}
}
