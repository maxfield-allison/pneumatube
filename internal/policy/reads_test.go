package policy_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// unannotated is a tool whose upstream declared nothing about it, as many servers do.
func unannotated(name string) upstream.Tool {
	return upstream.Tool{Name: name, Description: "A tool.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}}
}

// destructive is a tool the upstream marks destructive without saying whether it reads.
func destructive(name string) upstream.Tool {
	yes := true
	t := unannotated(name)
	t.HasAnnotations = true
	t.Annotations = upstream.Annotations{Destructive: &yes}
	return t
}

// readsSample holds one annotated read, two unannotated tools that only read, an unannotated
// write, a destructive tool and a tool that claims to be read-only and destructive.
func readsSample() *catalogue.Catalogue {
	yes := true
	contradictory := tool("purge_cache", true)
	contradictory.Annotations.Destructive = &yes
	return catalogue.Build("demo", []upstream.Tool{
		tool("get_item", true), unannotated("list_things"), unannotated("get_thing"),
		unannotated("create_thing"), destructive("delete_thing"), contradictory,
	})
}

func applyReads(t *testing.T, cfg policy.Config) ([]string, policy.Report, *catalogue.Catalogue) {
	t.Helper()
	f, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	visible, report := f.Apply(readsSample())
	names := visible.Names()
	return names, report, visible
}

func TestAnUnannotatedToolIsHiddenUntilReadsDeclaresItARead(t *testing.T) {
	without, _, _ := applyReads(t, policy.Config{})
	with, report, visible := applyReads(t, policy.Config{Reads: []string{"list_*", "get_thing"}})

	if want := []string{"get_item"}; !slices.Equal(without, want) {
		t.Fatalf("without reads visible = %v, want %v", without, want)
	}
	if want := []string{"get_item", "get_thing", "list_things"}; !slices.Equal(with, want) {
		t.Fatalf("with reads visible = %v, want %v", with, want)
	}
	if want := []string{"get_thing", "list_things"}; !slices.Equal(report.Reads.Declared, want) {
		t.Fatalf("declared = %v, want %v", report.Reads.Declared, want)
	}
	declared, _ := visible.Lookup("list_things")
	annotated, _ := visible.Lookup("get_item")
	if declared.Class != catalogue.ClassRead || !declared.DeclaredRead || declared.Annotations.ReadOnly {
		t.Errorf("declared function = class %q declared %v upstream read-only %v, want a read by declaration that does not claim the upstream said so", declared.Class, declared.DeclaredRead, declared.Annotations.ReadOnly)
	}
	if annotated.DeclaredRead {
		t.Errorf("annotated read is marked as declared")
	}
}

func TestReadsNeverMakesAToolTheUpstreamMarksDestructiveARead(t *testing.T) {
	names, report, _ := applyReads(t, policy.Config{Reads: []string{"delete_*", "purge_cache"}})

	if want := []string{"get_item"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	want := []policy.Refusal{
		{Function: "delete_thing", Reason: policy.ReasonDestructive},
		{Function: "purge_cache", Reason: policy.ReasonDestructive},
	}
	if !slices.Equal(report.Reads.Refused, want) || len(report.Reads.Declared) != 0 {
		t.Fatalf("refused = %v declared = %v, want %v and nothing declared", report.Reads.Refused, report.Reads.Declared, want)
	}
}

func TestReadsLeavesAnAnnotatedReadAloneAndReportsNothingForIt(t *testing.T) {
	_, report, visible := applyReads(t, policy.Config{Reads: []string{"get_item"}})

	fn, _ := visible.Lookup("get_item")
	if fn.DeclaredRead || len(report.Reads.Declared) != 0 || len(report.Reads.Refused) != 0 || len(report.Reads.Unmatched) != 0 {
		t.Fatalf("function = %+v reads = %+v, want the annotated read untouched and nothing reported", fn, report.Reads)
	}
}

func TestDenyBeatsReadsAndReadsDoesNotAddToANonEmptyAllowList(t *testing.T) {
	names, report, _ := applyReads(t, policy.Config{
		Allow: []string{"get_item", "list_*"},
		Deny:  []string{"list_things"},
		Reads: []string{"list_things", "get_thing"},
	})

	if want := []string{"get_item"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	if want := []string{"list_things"}; !slices.Equal(report.Hidden[policy.RuleDeny], want) {
		t.Errorf("hidden by deny = %v, want %v", report.Hidden[policy.RuleDeny], want)
	}
	// get_thing is a read by declaration, yet not in allow, which limits what is visible.
	if !slices.Contains(report.Hidden[policy.RuleNotAllowed], "get_thing") {
		t.Errorf("hidden by allow = %v, want get_thing among them", report.Hidden[policy.RuleNotAllowed])
	}
}

func TestReadsReportsAPatternThatMatchesNothingAndOneThatOverlapsAllowWrites(t *testing.T) {
	names, report, _ := applyReads(t, policy.Config{
		Reads:       []string{"list_*", "get_things", "nothing_*"},
		AllowWrites: []string{"list_things"},
	})

	if want := []string{"get_item", "list_things"}; !slices.Equal(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}
	if want := []string{"get_things", "nothing_*"}; !slices.Equal(report.Reads.Unmatched, want) {
		t.Errorf("unmatched = %v, want %v", report.Reads.Unmatched, want)
	}
	if want := []string{"list_things"}; !slices.Equal(report.Reads.AlsoAllowWrites, want) {
		t.Errorf("also in allow_writes = %v, want %v", report.Reads.AlsoAllowWrites, want)
	}
}

func TestNewRejectsAnExactNameInBothReadsAndAllowWrites(t *testing.T) {
	for _, exact := range []bool{false, true} {
		_, err := policy.New(policy.Config{ExactAllowWrites: exact, Reads: []string{"get_thing"}, AllowWrites: []string{"get_thing"}})

		if err == nil || !strings.Contains(err.Error(), `policy.reads: "get_thing" is also in policy.allow_writes`) {
			t.Errorf("exact=%v err = %v, want the overlap named", exact, err)
		}
	}
}

func TestNewAcceptsAGlobInReadsThatOverlapsAnAllowWritesGlobInALegacyConfiguration(t *testing.T) {
	_, err := policy.New(policy.Config{Reads: []string{"get_*"}, AllowWrites: []string{"get_*"}})

	if err != nil {
		t.Fatalf("New: %v", err)
	}
}

func TestNewRequiresExactCanonicalNamesInReadsForANamedUpstreamConfiguration(t *testing.T) {
	for _, name := range []string{"*", "alpha_*", "alpha_get?", "Alpha_get", "alpha-get", "__private", "", strings.Repeat("a", 129)} {
		_, err := policy.New(policy.Config{ExactAllowWrites: true, Reads: []string{name}})
		if err == nil || !strings.Contains(err.Error(), "policy.reads") {
			t.Errorf("accepted %q: %v", name, err)
		}
	}
	if _, err := policy.New(policy.Config{Reads: []string{"alpha_*"}}); err != nil {
		t.Errorf("legacy glob refused: %v", err)
	}
	if _, err := policy.New(policy.Config{Reads: []string{"alpha_[a"}}); err == nil || !strings.Contains(err.Error(), `policy.reads: "alpha_[a" is not a valid pattern`) {
		t.Errorf("malformed pattern: err = %v, want it named", err)
	}
}

func TestANamedUpstreamConfigurationRefusesToDeclareAFunctionWhoseNameWasAdjusted(t *testing.T) {
	f, err := policy.New(policy.Config{ExactAllowWrites: true, Reads: []string{"alpha_get", "alpha_get_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	cat := catalogue.Build("demo", []upstream.Tool{unannotated("alpha_get"), unannotated("alpha_get-alias")})

	visible, report := f.Apply(cat)

	if want := []string{"alpha_get"}; !slices.Equal(visible.Names(), want) {
		t.Fatalf("visible = %v, want %v", visible.Names(), want)
	}
	if want := []policy.Refusal{{Function: "alpha_get_alias", Reason: policy.ReasonAdjustedName}}; !slices.Equal(report.Reads.Refused, want) {
		t.Fatalf("refused = %v, want %v", report.Reads.Refused, want)
	}
}

func TestDecideCountsADeclaredReadAsAReadWithoutTheCatalogueChange(t *testing.T) {
	f, err := policy.New(policy.Config{Reads: []string{"get_thing"}})
	if err != nil {
		t.Fatal(err)
	}

	got := f.Decide(catalogue.Function{Name: "get_thing", Tool: "get_thing", Class: catalogue.ClassWrite})
	other := f.Decide(catalogue.Function{Name: "make_thing", Tool: "make_thing", Class: catalogue.ClassWrite})

	if !got.Visible || other.Visible || other.Rule != policy.RuleReadOnly {
		t.Fatalf("declared = %+v other = %+v, want the declared function visible and the other hidden as read_only", got, other)
	}
}
