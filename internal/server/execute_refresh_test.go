package server_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestRunningScriptChecksEachCallAgainstTheRefreshedCatalogue(t *testing.T) {
	read := func(name string) upstream.Tool {
		return upstream.Tool{Name: name, HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}}
	}
	const first, second = "list_samples", "get_sample"
	for _, tc := range []struct {
		name  string
		fresh []upstream.Tool
		send  bool
	}{
		{name: "removed"},
		{name: "now a write", fresh: []upstream.Tool{{Name: second}}},
		{name: "different tool", fresh: []upstream.Tool{read(second + "?")}},
		{name: "unrelated change", fresh: []upstream.Tool{read(second + "!"), read("new_sample")}, send: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h *harness
			h = start(t, setup{
				withDeno: true, policy: policy.Config{AllowWrites: []string{second}},
				wrapCaller: func(dispatch.Caller) dispatch.Caller {
					return callerFunc(func(_ context.Context, name string, _ json.RawMessage) (upstream.Result, error) {
						if name == first {
							h.srv.SetTools(append([]upstream.Tool{read(first)}, tc.fresh...))
						} else if !tc.send || name != second+"!" {
							t.Errorf("unexpected dispatch to %q", name)
						}
						return upstream.Result{Value: json.RawMessage(`1`)}, nil
					})
				},
			})
			original := second + "!"
			if tc.name == "now a write" {
				original = second // Keep its identity across the class change.
			}
			h.srv.SetTools([]upstream.Tool{read(first), read(original)})
			reply := h.srv.RunScript(t.Context(), "", `
await list_samples({});
try {
    await get_sample({});
} catch (e) {
    return [e.kind, e.retry];
}
return ["ok"];
`)
			if !reply.OK || len(reply.Calls) != 2 {
				t.Fatalf("unexpected script reply: %+v", reply)
			}
			if tc.send {
				if string(reply.Result) != `["ok"]` || reply.Calls[1].Outcome != string(runner.OutcomeOK) {
					t.Fatalf("an unrelated change interfered with script: %+v", reply)
				}
			} else if string(reply.Result) != `["refused","no"]` ||
				reply.Calls[1].Outcome != string(runner.OutcomeRefused) || reply.Calls[1].Origin != "" {
				t.Fatalf("the script did not receive a local refusal: %+v", reply)
			}
		})
	}
}
