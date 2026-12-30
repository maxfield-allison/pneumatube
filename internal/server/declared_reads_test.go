package server_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// create_item is the fake's unannotated tool: nothing in its listing says it only reads, so only
// policy.reads can make it a read.

func TestAModelSeesAnUnannotatedToolOnlyWhenPolicyReadsDeclaresIt(t *testing.T) {
	without := start(t, setup{})
	with := start(t, setup{policy: policy.Config{Reads: []string{"create_item"}}})

	hidden := searchNames(t, without.connect(t, ""), "create")
	shown := searchNames(t, with.connect(t, ""), "create")

	if hidden != "" || shown != "create_item" {
		t.Fatalf("search without = %q, with = %q, want nothing and create_item", hidden, shown)
	}
}

func TestDescribeDoesNotSayTheUpstreamDeclaredADeclaredReadReadOnly(t *testing.T) {
	h := start(t, setup{policy: policy.Config{Reads: []string{"create_item"}}})
	session := h.connect(t, "")

	got := strings.ToLower(text(t, call(t, session, "describe", map[string]any{"names": []string{"create_item"}, "format": "full"})))

	if !strings.Contains(got, "create_item") || strings.Contains(got, "read-only") || strings.Contains(got, "readonly") || strings.Contains(got, "read only") {
		t.Fatalf("describe = %q, want the function described with no claim that the upstream said it was read-only", got)
	}
}

func TestAProfilesReadsAffectOnlyThatProfile(t *testing.T) {
	h := start(t, setup{profiles: []profileSetup{
		{name: "reader", policy: policy.Config{Reads: []string{"create_item"}}},
		{name: "plain"},
	}})

	def := searchNames(t, h.connect(t, ""), "create")
	reader := searchNames(t, h.connectProfile(t, "reader", ""), "create")
	plain := searchNames(t, h.connectProfile(t, "plain", ""), "create")

	if def != "" || reader != "create_item" || plain != "" {
		t.Fatalf("search default = %q, reader = %q, plain = %q, want only the reader profile to show create_item", def, reader, plain)
	}
}

func TestTheLogNamesAFunctionAReadsPatternMatchedThatStaysAWriteAndAPatternThatMatchesNothing(t *testing.T) {
	h := start(t, setup{policy: policy.Config{Reads: []string{"create_item", "purge_*", "no_such_function"}}})
	yes := true
	purge := upstream.Tool{
		Name: "purge_cache", Description: "Purge the cache.", HasAnnotations: true,
		Annotations: upstream.Annotations{Destructive: &yes}, InputSchema: map[string]any{"type": "object"},
	}

	h.srv.SetTools(append(append([]upstream.Tool(nil), h.tools...), purge))

	stays := h.logs.linesWithMsg(t, "a reads pattern matched a function that stays a write")
	if len(stays) != 1 || stays[0]["function"] != "purge_cache" || stays[0]["reason"] != policy.ReasonDestructive {
		t.Errorf("lines = %v, want one naming purge_cache and the destructive mark", stays)
	}
	// At load purge_cache was not listed yet, so two patterns matched nothing; the refresh adds it
	// and leaves one.
	none := h.logs.linesWithMsg(t, "reads patterns match no function")
	if len(none) != 2 || none[0]["count"] != float64(2) || none[1]["count"] != float64(1) {
		t.Errorf("lines = %v, want a warning for two unmatched patterns at load and one for one after the refresh", none)
	}
	if loaded := h.logs.linesWithMsg(t, "catalogue loaded"); len(loaded) != 1 || loaded[0]["declared_reads"] != float64(1) {
		t.Errorf("catalogue loaded lines = %v, want one with declared_reads 1", loaded)
	}
}

func TestTheLogSaysNothingNewAboutReadsWhenARefreshChangesNothingAboutThem(t *testing.T) {
	h := start(t, setup{policy: policy.Config{Reads: []string{"no_such_function"}}})

	h.srv.SetTools(h.tools)

	if lines := h.logs.linesWithMsg(t, "reads patterns match no function"); len(lines) != 1 {
		t.Fatalf("lines = %v, want the warning once, at load", lines)
	}
}
