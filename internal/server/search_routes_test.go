package server_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/policy"
)

func TestSearchShowsMissingLinksInCallOrder(t *testing.T) {
	h := start(t, setup{chain: true, profiles: []profileSetup{
		{name: "hidden", policy: policy.Config{Deny: []string{"get_node"}}},
		{name: "disabled", disableSearchRoutes: true},
	}})
	for _, profile := range []string{"default", "hidden", "disabled"} {
		t.Run(profile, func(t *testing.T) {
			client := h.connectProfile(t, profile, "")
			got := text(t, call(t, client, "search", map[string]any{"query": "alert service rack host"}))
			if profile == "default" {
				if want := "Order: get_alert > get_service > get_deployment > get_node > get_host > get_rack"; !strings.Contains(got, want) {
					t.Fatalf("search = %q, want %q", got, want)
				}
				_, connecting, found := strings.Cut(got, "Connecting functions:\n")
				if !found || !strings.HasPrefix(connecting, "get_deployment({ deployment_id: string })") || !strings.Contains(connecting, "\nget_node({ node_id: string })") {
					t.Fatalf("missing compact bridge signatures: %s", got)
				}
			} else if strings.Contains(got, "Order:") || strings.Contains(got, "get_node(") {
				t.Fatalf("search gave unavailable route: %s", got)
			}
			if strings.Contains(got, "get_user") {
				t.Fatalf("search suggested unrelated generic ID lookup: %s", got)
			}
		})
	}
}
