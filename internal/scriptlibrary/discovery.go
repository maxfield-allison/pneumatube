package scriptlibrary

import (
	"fmt"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// The reasons a saved script is unavailable that do not name a dependency. A dependency's
// reason reads `function "name": ` followed by one of the dependency reasons below.
const (
	ReasonNoTypeScript    = "TypeScript cannot run"
	ReasonNameConflict    = "the name conflicts with an upstream function"
	ReasonPolicyHidesName = "policy hides the script name"

	reasonNotVisible  = "not visible"
	reasonNotRead     = "not a read"
	reasonDestructive = "marked destructive"
	reasonUnpinned    = "name was adjusted and no tool is pinned"
)

// Available is a saved script with its dispatch restricted to its reviewed functions.
type Available struct {
	Entry   Entry
	Allowed *catalogue.Catalogue
}

// Verdict says whether one saved script is available and, when it is not, the first reason.
type Verdict struct {
	Script    string
	Available bool
	// Reason is empty for an available script. Otherwise it is one of the fixed reasons above,
	// with the dependency's name in front of a dependency's reason.
	Reason string
}

// WithoutTypeScript gives the verdicts for entries when no runner can run TypeScript: Discover
// is not called then, and every script is unavailable for that one reason.
func WithoutTypeScript(entries []Entry) []Verdict {
	verdicts := make([]Verdict, len(entries))
	for i, entry := range entries {
		verdicts[i] = Verdict{Script: entry.Name, Reason: ReasonNoTypeScript}
	}
	return verdicts
}

// Discover makes available scripts visible alongside the upstream tools and returns a verdict for
// every entry, in manifest order. Call it for profiles that can execute TypeScript. Only the
// upstream catalogue is dispatched.
func Discover(entries []Entry, full, visible *catalogue.Catalogue, filter *policy.Filter) (*catalogue.Catalogue, map[string]Available, []Verdict) {
	scripts := make(map[string]Available, len(entries))
	verdicts := make([]Verdict, 0, len(entries))
	var discoverable []upstream.Tool
	for _, entry := range entries {
		allowed, reason := assess(entry, full, visible, filter)
		verdicts = append(verdicts, Verdict{Script: entry.Name, Available: reason == "", Reason: reason})
		if reason != "" {
			continue
		}
		scripts[entry.Name] = Available{Entry: entry, Allowed: allowed}
		discoverable = append(discoverable, upstream.Tool{
			Name: entry.Name,
			Description: "Saved script via execute(script, arguments): " + entry.Description +
				fmt.Sprintf("\nUse script %q and put the argument object in arguments.", entry.Name),
			InputSchema: entry.InputSchema, OutputSchema: entry.OutputSchema,
			HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true},
		})
	}
	return visible.WithDiscoverable(discoverable), scripts, verdicts
}

// assess returns the functions an available script may call, or the reason it is unavailable.
func assess(entry Entry, full, visible *catalogue.Catalogue, filter *policy.Filter) (*catalogue.Catalogue, string) {
	if _, conflict := full.Lookup(entry.Name); conflict {
		return nil, ReasonNameConflict
	}
	if !filter.Decide(catalogue.Function{Name: entry.Name, Class: catalogue.ClassRead}).Visible {
		return nil, ReasonPolicyHidesName
	}
	wanted := make(map[string]bool, len(entry.Functions))
	for _, dep := range entry.Functions {
		if reason := checkDependency(dep, visible); reason != "" {
			return nil, fmt.Sprintf("function %q: %s", dep.Function, reason)
		}
		wanted[dep.Function] = true
	}
	// Each dependency passed above, so the callable set is exactly the declared functions.
	return visible.Filter(func(f catalogue.Function) bool { return wanted[f.Name] }), ""
}

// checkDependency returns why the visible catalogue does not satisfy dep, or "" when it does.
// The function it finds is the one the catalogue dispatches under that name, so a pinned tool
// is compared with the tool a call would reach, not with any tool that adjusts to the same name.
func checkDependency(dep Dependency, visible *catalogue.Catalogue) string {
	f, ok := visible.Lookup(dep.Function)
	switch {
	case !ok:
		return reasonNotVisible
	case f.Annotations.Destructive != nil && *f.Annotations.Destructive:
		return reasonDestructive
	case f.Class != catalogue.ClassRead:
		return reasonNotRead
	case dep.Tool == "" && f.Name != f.Tool:
		return reasonUnpinned
	case dep.Tool != "" && f.Tool != dep.Tool:
		return fmt.Sprintf("tool name is %q, not the pinned %q", f.Tool, dep.Tool)
	}
	return ""
}
