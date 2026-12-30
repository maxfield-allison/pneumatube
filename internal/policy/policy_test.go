package policy_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func tool(name string, readOnly bool) upstream.Tool {
	return upstream.Tool{
		Name:           name,
		Description:    "A tool.",
		HasAnnotations: true,
		Annotations:    upstream.Annotations{ReadOnly: readOnly},
		InputSchema:    map[string]any{"type": "object", "properties": map[string]any{}},
	}
}

// sample has three read functions and two write functions.
func sample() *catalogue.Catalogue {
	return catalogue.Build("demo", []upstream.Tool{
		tool("list_items", true), tool("get_item", true), tool("list_users", true),
		tool("create_item", false), tool("delete_item", false),
	})
}

func apply(t *testing.T, cfg policy.Config) (names []string, report policy.Report) {
	t.Helper()
	f, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	visible, report := f.Apply(sample())
	for _, fn := range visible.Functions() {
		names = append(names, fn.Name)
	}
	return names, report
}

func TestApplyShowsOnlyReadFunctionsByDefault(t *testing.T) {
	names, report := apply(t, policy.Config{})

	if want := []string{"get_item", "list_items", "list_users"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	if want := []string{"create_item", "delete_item"}; !slices.Equal(report.Hidden[policy.RuleReadOnly], want) {
		t.Fatalf("hidden by read_only = %v, want %v", report.Hidden[policy.RuleReadOnly], want)
	}
}

func TestApplyExposesAWriteFunctionOnlyWhenAllowWritesNamesIt(t *testing.T) {
	names, _ := apply(t, policy.Config{AllowWrites: []string{"create_*"}})

	if want := []string{"create_item", "get_item", "list_items", "list_users"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
}

func TestApplyKeepsOnlyAllowedFunctionsWhenAnAllowListIsSet(t *testing.T) {
	names, report := apply(t, policy.Config{Allow: []string{"list_*"}})

	if want := []string{"list_items", "list_users"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	if want := []string{"create_item", "delete_item", "get_item"}; !slices.Equal(report.Hidden[policy.RuleNotAllowed], want) {
		t.Fatalf("hidden by allow = %v, want %v", report.Hidden[policy.RuleNotAllowed], want)
	}
}

func TestApplyLetsDenyBeatAllowAndAllowWrites(t *testing.T) {
	names, report := apply(t, policy.Config{
		Allow:       []string{"*_item", "list_*"},
		AllowWrites: []string{"create_item", "delete_item"},
		Deny:        []string{"list_items", "delete_*"},
	})

	if want := []string{"create_item", "get_item", "list_users"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	if want := []string{"delete_item", "list_items"}; !slices.Equal(report.Hidden[policy.RuleDeny], want) {
		t.Fatalf("hidden by deny = %v, want %v", report.Hidden[policy.RuleDeny], want)
	}
}

func TestApplyCountsEachHiddenFunctionUnderTheFirstRuleThatHidesIt(t *testing.T) {
	_, report := apply(t, policy.Config{Allow: []string{"get_*"}, Deny: []string{"create_item"}})

	if report.Visible != 1 || report.HiddenCount() != 4 {
		t.Fatalf("visible=%d hidden=%d, want 1 and 4", report.Visible, report.HiddenCount())
	}
	if len(report.Hidden[policy.RuleDeny]) != 1 || len(report.Hidden[policy.RuleNotAllowed]) != 3 || len(report.Hidden[policy.RuleReadOnly]) != 0 {
		t.Fatalf("hidden = %v, want 1 by deny, 3 by allow and none by read_only", report.Hidden)
	}
}

func TestApplyDoesNotRenameTheFunctionsThatRemain(t *testing.T) {
	full := catalogue.Build("demo", []upstream.Tool{tool("print", true), tool("print_tool", false)})
	f, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}

	visible, _ := f.Apply(full)

	// "print_tool" is a clean name and keeps it; "print" is reserved and moves to "print_tool_2".
	if _, ok := visible.Lookup("print_tool_2"); !ok || visible.Len() != 1 {
		t.Fatalf("visible = %v, want print_tool_2 only", visible.Names())
	}
}

func TestNewRejectsAMalformedPatternAndNamesIt(t *testing.T) {
	_, err := policy.New(policy.Config{Deny: []string{"list_[a"}, Allow: []string{""}})

	if err == nil || !strings.Contains(err.Error(), `policy.deny: "list_[a" is not a valid pattern`) || !strings.Contains(err.Error(), `policy.allow: "" is not a valid pattern`) {
		t.Fatalf("err = %v, want both bad patterns named", err)
	}
}
