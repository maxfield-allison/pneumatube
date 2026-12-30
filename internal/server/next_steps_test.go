package server_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/policy"
)

const readCheckout = `const service = await get_service({service_id: "svc-checkout"}); `
const returnDeploymentID = readCheckout + `return {deployment: service.deployment_id};`
const deploymentHint = `deployment_id "dep-checkout" can be looked up with get_deployment({ deployment_id }), which returns image, node_id, previous_node_id.`

func TestExecuteSuggestsTheUnusedLookupForAnIDInTheResult(t *testing.T) {
	h := start(t, setup{chain: true, withDeno: true, profiles: []profileSetup{
		{name: "disabled", disableNextStepHints: true},
		{name: "hidden", policy: policy.Config{Deny: []string{"get_deployment"}}},
	}})
	for _, tt := range []struct {
		name, profile, code, want string
	}{
		{"returned ID", "default", returnDeploymentID, deploymentHint},
		{"profile override", "disabled", returnDeploymentID, ""},
		{"hidden lookup", "hidden", returnDeploymentID, ""},
		{"discarded ID", "default", readCheckout + `return service.name;`, ""},
		{"already called", "default", readCheckout + `await get_deployment({deployment_id: service.deployment_id}); return service.deployment_id;`, ""},
		{"made up ID", "default", readCheckout + `return {deployment_id: "dep-fake"};`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			session := h.connectProfile(t, tt.profile, "")
			got := callSaved(t, session, map[string]any{"code": tt.code})
			if !got.OK || got.NextStepHints != tt.want {
				t.Fatalf("execute = %+v, want success with next_step_hints %q", got, tt.want)
			}
		})
	}
}

func TestExecuteKeepsNextStepsOutOfResultHandles(t *testing.T) {
	h := start(t, setup{chain: true, withDeno: true, token: inboundToken, resultHandles: true})
	session := h.connect(t, inboundToken)

	got := callSaved(t, session, map[string]any{"code": returnDeploymentID, "store_result": true})

	if !got.OK || got.Handle == nil || got.NextStepHints != "" {
		t.Fatalf("execute = %+v, want only a stored result", got)
	}
}

func TestNextStepHintsStayWithinTheReplyBudget(t *testing.T) {
	h := start(t, setup{chain: true, withDeno: true})
	session := h.connect(t, "")
	code := readCheckout + `
const dep = await get_deployment({deployment_id: service.deployment_id});
const rack = await get_rack({rack_id: "rack-r14"});
const region = await get_region({region_id: "reg-south"});
return [dep.node_id, rack.site_id, region.rotation_id];`

	got := callSaved(t, session, map[string]any{"code": code})

	if !got.OK || strings.Count(got.NextStepHints, "can be looked up") != 2 || len(got.NextStepHints) > 240 {
		t.Fatalf("next_step_hints = %q, want two suggestions within 240 bytes", got.NextStepHints)
	}
}
