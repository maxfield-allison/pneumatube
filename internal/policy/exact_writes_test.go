package policy_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
)

func TestExactWritePolicyRejectsPatternsAndNonFunctionEntriesAtConstruction(t *testing.T) {
	for _, name := range []string{"*", "alpha_*", "alpha_create?", "Alpha_create", "alpha-create", "__private", "", strings.Repeat("a", 129)} {
		_, err := policy.New(policy.Config{ExactAllowWrites: true, AllowWrites: []string{name}})
		if err == nil || !strings.Contains(err.Error(), "policy.allow_writes") {
			t.Fatalf("accepted %q: %v", name, err)
		}
	}
}

func TestExactWritePolicySeparatesCanonicalNamespacedToolsAndRefusesAliases(t *testing.T) {
	f, err := policy.New(policy.Config{ExactAllowWrites: true, AllowWrites: []string{"alpha_create", "alpha_create_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fn   catalogue.Function
		want bool
	}{
		{catalogue.Function{Name: "alpha_create", Tool: "alpha_create", Upstream: "alpha", Class: catalogue.ClassWrite}, true},
		{catalogue.Function{Name: "beta_create", Tool: "beta_create", Upstream: "beta", Class: catalogue.ClassWrite}, false},
		{catalogue.Function{Name: "alpha_create_alias", Tool: "alpha_create-alias", Upstream: "alpha", Class: catalogue.ClassWrite}, false},
		{catalogue.Function{Name: "alpha_create", Tool: "alpha_create!", Upstream: "alpha", Class: catalogue.ClassWrite}, false},
		{catalogue.Function{Name: "beta_read", Tool: "beta_read", Upstream: "beta", Class: catalogue.ClassRead}, true},
	} {
		if got := f.Decide(tc.fn).Visible; got != tc.want {
			t.Errorf("%+v visible=%v want=%v", tc.fn, got, tc.want)
		}
	}
	denied, err := policy.New(policy.Config{ExactAllowWrites: true, AllowWrites: []string{"alpha_create"}, Deny: []string{"alpha_*"}})
	if err != nil {
		t.Fatal(err)
	}
	if denied.Decide(catalogue.Function{Name: "alpha_create", Tool: "alpha_create", Class: catalogue.ClassWrite}).Visible {
		t.Fatal("exact grant bypassed deny")
	}
}

func TestLegacyWritePolicyKeepsGlobAndNormalizedAliasCompatibility(t *testing.T) {
	f, err := policy.New(policy.Config{AllowWrites: []string{"create_*"}})
	if err != nil {
		t.Fatal(err)
	}
	fn := catalogue.Function{Name: "create_item", Tool: "create-item", Class: catalogue.ClassWrite}
	if !f.Decide(fn).Visible {
		t.Fatal("legacy glob write no longer permitted")
	}
	if f.AllowsDirectWrite(fn.Name) {
		t.Fatal("legacy glob unexpectedly authorizes direct write")
	}
}
