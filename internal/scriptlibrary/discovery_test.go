package scriptlibrary_test

import (
	"slices"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// listWidgets is a tool that only reads and carries no annotation.
func listWidgets() upstream.Tool {
	return upstream.Tool{Name: "list_widgets", Description: "List widgets.", InputSchema: map[string]any{"type": "object"}}
}

func discover(t *testing.T, cfg policy.Config, tools ...upstream.Tool) map[string]scriptlibrary.Available {
	t.Helper()
	filter, err := policy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	full := catalogue.Build("demo", tools)
	visible, _ := filter.Apply(full)
	entries := widgetScript(scriptlibrary.Dependency{Function: "list_widgets"})
	_, scripts, _ := scriptlibrary.Discover(entries, full, visible, filter)
	return scripts
}

func TestASavedScriptThatDependsOnAnUnannotatedReadIsAvailableOnlyWhenReadsDeclaresIt(t *testing.T) {
	without := discover(t, policy.Config{}, listWidgets())
	withAllowWrites := discover(t, policy.Config{AllowWrites: []string{"list_widgets"}}, listWidgets())
	declared := discover(t, policy.Config{Reads: []string{"list_widgets"}}, listWidgets())

	if len(without) != 0 {
		t.Errorf("without a declaration the script is available: %v", without)
	}
	if len(withAllowWrites) != 0 {
		t.Errorf("allow_writes made the script available, but it files a read under writes and the function is still not a read: %v", withAllowWrites)
	}
	got, ok := declared["script_widget_count"]
	if !ok || got.Allowed.Len() != 1 {
		t.Fatalf("with the declaration the script is not available: %v", declared)
	}
	if fn, _ := got.Allowed.Lookup("list_widgets"); fn.Class != catalogue.ClassRead || !fn.DeclaredRead {
		t.Errorf("dependency = %+v, want a read by declaration", fn)
	}
}

func TestASavedScriptStaysUnavailableWhenItsDependencyIsMarkedDestructive(t *testing.T) {
	yes := true
	tool := listWidgets()
	tool.HasAnnotations = true
	tool.Annotations = upstream.Annotations{Destructive: &yes}

	got := discover(t, policy.Config{Reads: []string{"list_widgets"}}, tool)

	if len(got) != 0 {
		t.Fatalf("a destructive dependency made the script available: %v", got)
	}
}

// readTool is a tool the upstream declares read-only.
func readTool(name string) upstream.Tool {
	return upstream.Tool{Name: name, Description: "Reads.", HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}, InputSchema: map[string]any{"type": "object"}}
}

func widgetScript(deps ...scriptlibrary.Dependency) []scriptlibrary.Entry {
	return []scriptlibrary.Entry{{
		Name: "script_widget_count", Description: "Count widgets.", Functions: deps,
		InputSchema: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"},
	}}
}

// verdictOf runs Discover on one saved script and returns its verdict and, when it is available, its dependencies.
func verdictOf(t *testing.T, cfg policy.Config, entries []scriptlibrary.Entry, tools ...upstream.Tool) (scriptlibrary.Verdict, *catalogue.Catalogue) {
	t.Helper()
	filter, err := policy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	full := catalogue.Build("demo", tools)
	visible, _ := filter.Apply(full)
	_, scripts, verdicts := scriptlibrary.Discover(entries, full, visible, filter)
	if len(verdicts) != 1 {
		t.Fatalf("verdicts = %v, want one", verdicts)
	}
	if _, ok := scripts[entries[0].Name]; ok != verdicts[0].Available {
		t.Fatalf("scripts = %v but verdict = %+v", scripts, verdicts[0])
	}
	return verdicts[0], scripts[entries[0].Name].Allowed
}

func TestDiscoverJudgesEachDependencyByItsPinnedTool(t *testing.T) {
	yes := true
	unannotated := upstream.Tool{Name: "list-widgets", InputSchema: map[string]any{"type": "object"}}
	destructive := readTool("list-widgets")
	destructive.Annotations.Destructive = &yes
	tests := []struct {
		name   string
		cfg    policy.Config
		deps   []scriptlibrary.Dependency
		tools  []upstream.Tool
		reason string // empty means the script is available
	}{
		{"pinned adjusted name is available", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("list-widgets")}, ""},
		{"string form with an adjusted name stays unavailable", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets"}},
			[]upstream.Tool{readTool("list-widgets")},
			`function "list_widgets": name was adjusted and no tool is pinned`},
		{"a pin on a clean name that names another tool is unavailable", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("list_widgets")},
			`function "list_widgets": tool name is "list_widgets", not the pinned "list-widgets"`},
		{"a pin on a clean name that names the same tool is available", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list_widgets"}},
			[]upstream.Tool{readTool("list_widgets")}, ""},
		{"a clean tool keeps the name, so a pin on the adjusted tool does not reach it", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("list-widgets"), readTool("list_widgets")},
			`function "list_widgets": tool name is "list_widgets", not the pinned "list-widgets"`},
		{"the adjusted tool that lost the name to a clean one is reached by its suffixed name", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets_2", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("list-widgets"), readTool("list_widgets")}, ""},
		{"of two tools that adjust to one name the first by tool name owns it", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "a_b", Tool: "a.b"}},
			[]upstream.Tool{readTool("a.b"), readTool("a-b")},
			`function "a_b": tool name is "a-b", not the pinned "a.b"`},
		{"of two tools that adjust to one name the second takes the suffixed name", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "a_b_2", Tool: "a.b"}},
			[]upstream.Tool{readTool("a.b"), readTool("a-b")}, ""},
		{"an unannotated tool the read-only default hides is not visible", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{unannotated}, `function "list_widgets": not visible`},
		{"an unannotated tool stays not a read under allow_writes", policy.Config{AllowWrites: []string{"list_widgets"}},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{unannotated}, `function "list_widgets": not a read`},
		{"an unannotated tool declared a read is available", policy.Config{Reads: []string{"list_widgets"}},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{unannotated}, ""},
		{"a destructive tool a profile lets through is unavailable", policy.Config{AllowWrites: []string{"list_widgets"}},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{destructive}, `function "list_widgets": marked destructive`},
		{"a missing tool is not visible", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("other")}, `function "list_widgets": not visible`},
		{"a function that policy denies is not visible", policy.Config{Deny: []string{"list_widgets"}},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}},
			[]upstream.Tool{readTool("list-widgets")}, `function "list_widgets": not visible`},
		{"the first failing dependency is the one named", policy.Config{},
			[]scriptlibrary.Dependency{{Function: "list_widgets", Tool: "list-widgets"}, {Function: "missing_one"}, {Function: "missing_two"}},
			[]upstream.Tool{readTool("list-widgets")}, `function "missing_one": not visible`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verdict, allowed := verdictOf(t, tt.cfg, widgetScript(tt.deps...), tt.tools...)

			if verdict.Reason != tt.reason || verdict.Available != (tt.reason == "") {
				t.Fatalf("verdict = %+v, want reason %q", verdict, tt.reason)
			}
			if tt.reason == "" && allowed.Len() != len(tt.deps) {
				t.Errorf("allowed %v, want exactly the %d declared functions", allowed.Names(), len(tt.deps))
			}
		})
	}
}

func TestAPinnedDependencyDispatchesToThePinnedToolOnly(t *testing.T) {
	_, allowed := verdictOf(t, policy.Config{}, widgetScript(scriptlibrary.Dependency{Function: "list_widgets_2", Tool: "list-widgets"}),
		readTool("list-widgets"), readTool("list_widgets"), readTool("other"))

	fn, ok := allowed.Lookup("list_widgets_2")
	if !ok || fn.Tool != "list-widgets" || allowed.Len() != 1 {
		t.Fatalf("allowed = %v, fn = %+v; want only list_widgets_2 dispatching to list-widgets", allowed.Names(), fn)
	}
}

func TestAPinInANamedUpstreamConfigurationNamesTheNamespacedTool(t *testing.T) {
	tool := readTool("tracker__list-items")
	tool.Source = "tracker"
	pinned := widgetScript(scriptlibrary.Dependency{Function: "tracker__list_items", Tool: "tracker__list-items"})
	bare := widgetScript(scriptlibrary.Dependency{Function: "tracker__list_items", Tool: "list-items"})

	available, _ := verdictOf(t, policy.Config{}, pinned, tool)
	unavailable, _ := verdictOf(t, policy.Config{}, bare, tool)

	if !available.Available {
		t.Errorf("namespaced pin: %+v, want available", available)
	}
	if want := `function "tracker__list_items": tool name is "tracker__list-items", not the pinned "list-items"`; unavailable.Reason != want {
		t.Errorf("bare pin reason = %q, want %q", unavailable.Reason, want)
	}
}

func TestDiscoverGivesTheReasonForTheScriptName(t *testing.T) {
	entries := widgetScript(scriptlibrary.Dependency{Function: "list_widgets"})
	tests := []struct {
		name   string
		cfg    policy.Config
		tools  []upstream.Tool
		reason string
	}{
		{"an upstream function has the name", policy.Config{}, []upstream.Tool{readTool("list_widgets"), readTool("script_widget_count")},
			"the name conflicts with an upstream function"},
		{"policy hides the name", policy.Config{Deny: []string{"script_*"}}, []upstream.Tool{readTool("list_widgets")},
			"policy hides the script name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verdict, _ := verdictOf(t, tt.cfg, entries, tt.tools...)

			if verdict.Available || verdict.Reason != tt.reason {
				t.Fatalf("verdict = %+v, want unavailable for %q", verdict, tt.reason)
			}
		})
	}
}

func TestWithoutTypeScriptNamesEveryScript(t *testing.T) {
	entries := []scriptlibrary.Entry{{Name: "script_a"}, {Name: "script_b"}}

	got := scriptlibrary.WithoutTypeScript(entries)

	want := []scriptlibrary.Verdict{{Script: "script_a", Reason: "TypeScript cannot run"}, {Script: "script_b", Reason: "TypeScript cannot run"}}
	if !slices.Equal(got, want) {
		t.Fatalf("verdicts = %+v, want %+v", got, want)
	}
}
