// Package policy decides which functions a model may see and a script may call.
//
// Apply returns the catalogue of visible functions, and search, describe and execute work from
// it. A running script checks its admitted functions against the current profile view before it
// forwards a call.
package policy

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Rule names the rule that hid a function.
type Rule string

// The rules, in the order they are checked. A function that fails several is attributed to the
// first, so that the counts add up to the number of hidden functions.
const (
	// RuleDeny: a pattern in the deny list names the function. Deny beats every other rule.
	RuleDeny Rule = "deny"
	// RuleNotAllowed: the allow list is not empty and no pattern in it, or in allow_writes,
	// names the function.
	RuleNotAllowed Rule = "allow"
	// RuleReadOnly: the function's class is not read and no pattern in allow_writes names it. A
	// pattern in reads can make a function a read first.
	RuleReadOnly Rule = "read_only"
)

// globMeta are the characters that make a pattern more than one exact name.
const globMeta = `*?[\`

// Rules lists every rule in checking order.
var Rules = []Rule{RuleDeny, RuleNotAllowed, RuleReadOnly}

// Config holds the four pattern lists. A pattern is a glob over function names: "*" matches any
// run of characters, "?" one character and "[a-c]" a character class. Function names never
// contain a slash.
type Config struct {
	// ExactAllowWrites requires canonical exact names for write grants. Named-upstream
	// configurations enable it. A singular upstream configuration uses glob policy.
	ExactAllowWrites bool
	// Allow limits the visible functions to those it names. Empty means no limit.
	Allow []string
	// Deny hides the functions it names, whatever else says.
	Deny []string
	// AllowWrites lets the functions it names through the read-only default, and also counts as
	// naming them in Allow. Only a read function is visible without it.
	AllowWrites []string
	// Reads declares the functions it names to be reads when the upstream did not annotate their
	// tools. It changes class and nothing else: it does not add a function to Allow, it does not
	// beat Deny, and it never overrides the upstream's destructive hint. Named-upstream
	// configurations require canonical exact names, as for AllowWrites.
	Reads []string
}

// Filter applies a Config. The zero value hides every function that is not read-only.
type Filter struct {
	cfg Config
}

// New checks every pattern and returns the filter. The error names each bad pattern.
func New(cfg Config) (*Filter, error) {
	var problems []error
	if cfg.ExactAllowWrites {
		for _, list := range []struct {
			key   string
			names []string
		}{{"allow_writes", cfg.AllowWrites}, {"reads", cfg.Reads}} {
			for _, name := range list.names {
				if err := runner.ValidateFunctionName(name); err != nil {
					problems = append(problems, fmt.Errorf("policy.%s: exact canonical function name required: %w", list.key, err))
				}
			}
		}
	}
	for _, name := range cfg.Reads {
		if !strings.ContainsAny(name, globMeta) && slices.Contains(cfg.AllowWrites, name) {
			problems = append(problems, fmt.Errorf("policy.reads: %q is also in policy.allow_writes; a function is declared a read or granted as a write, not both", name))
		}
	}
	for _, list := range []struct {
		key      string
		patterns []string
	}{{"allow", cfg.Allow}, {"deny", cfg.Deny}, {"allow_writes", cfg.AllowWrites}, {"reads", cfg.Reads}} {
		for _, p := range list.patterns {
			// path.Match reports a malformed pattern whatever it is matched against.
			if _, err := path.Match(p, ""); err != nil || p == "" {
				problems = append(problems, fmt.Errorf("policy.%s: %q is not a valid pattern", list.key, p))
			}
		}
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return &Filter{cfg: cfg}, nil
}

// Decision is the outcome for one function.
type Decision struct {
	Visible bool
	// Rule is set when Visible is false.
	Rule Rule
}

// Denies reports whether the deny list names a function, including a local capability.
func (f *Filter) Denies(name string) bool {
	return matchesAny(f.cfg.Deny, name)
}

// Decide applies the rules to one function, counting a function that policy.reads declares a read
// as one.
func (f *Filter) Decide(fn catalogue.Function) Decision {
	if f.declaresRead(fn) {
		fn.Class = catalogue.ClassRead
	}
	writesAllowed := matchesAny(f.cfg.AllowWrites, fn.Name)
	if f.cfg.ExactAllowWrites {
		writesAllowed = f.AllowsDirectWrite(fn.Name)
		if fn.Class != catalogue.ClassRead && fn.Name != fn.Tool {
			writesAllowed = false
		}
	}
	switch {
	case f.Denies(fn.Name):
		return Decision{Rule: RuleDeny}
	case len(f.cfg.Allow) > 0 && !writesAllowed && !matchesAny(f.cfg.Allow, fn.Name):
		return Decision{Rule: RuleNotAllowed}
	case fn.Class != catalogue.ClassRead && !writesAllowed:
		return Decision{Rule: RuleReadOnly}
	}
	return Decision{Visible: true}
}

// declaresRead reports whether policy.reads makes the function a read. A pattern is not enough:
// the upstream's explicit statement wins (CanDeclareRead), and in a named-upstream configuration
// a function whose name was adjusted from its tool name is refused, as a write grant is, because
// the adjusted name can move to another tool when the upstream's tool list changes and a write
// that is taken for a read would be sent again.
func (f *Filter) declaresRead(fn catalogue.Function) bool {
	return fn.CanDeclareRead() && f.readsPatternMatches(fn) && f.nameIsCanonical(fn)
}

func (f *Filter) readsPatternMatches(fn catalogue.Function) bool {
	return matchesAny(f.cfg.Reads, fn.Name)
}

func (f *Filter) nameIsCanonical(fn catalogue.Function) bool {
	return !f.cfg.ExactAllowWrites || fn.Name == fn.Tool
}

// matchesAny reports whether name matches one of the patterns. New has already rejected a
// malformed pattern, so a match error cannot happen here and is treated as no match.
func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}

// Refusal names a function that a reads pattern matched and that stayed a write.
type Refusal struct {
	Function string
	// Reason says why, in words for an operator.
	Reason string
}

// Reasons a reads pattern leaves a function a write.
const (
	// ReasonDestructive: the upstream marks the tool destructive, and its statement wins.
	ReasonDestructive = "the upstream marks the tool destructive"
	// ReasonAdjustedName: the function name differs from the tool name, and policy.reads takes
	// canonical exact names only in a named-upstream configuration.
	ReasonAdjustedName = "the function name was adjusted from the tool name"
)

// ReadDeclarations says what the reads patterns did to a catalogue.
type ReadDeclarations struct {
	// Declared lists the functions that became reads by declaration, in name order.
	Declared []string
	// Refused lists the functions a pattern matched that stayed writes, in name order.
	Refused []Refusal
	// Unmatched lists the reads patterns that matched no function, in the order configured.
	Unmatched []string
	// AlsoAllowWrites lists the declared functions that an allow_writes pattern names as well.
	// The declaration decides their class and allow_writes still counts as naming them in allow.
	AlsoAllowWrites []string
}

// Report says what a Filter did to a catalogue.
type Report struct {
	// Visible is the number of functions that remain.
	Visible int
	// Hidden maps each rule to the function names it hid, in name order.
	Hidden map[Rule][]string
	// Reads says what policy.reads did. It is empty when no reads pattern is configured.
	Reads ReadDeclarations
}

// HiddenCount is the total number of hidden functions.
func (r Report) HiddenCount() int {
	n := 0
	for _, names := range r.Hidden {
		n += len(names)
	}
	return n
}

// Apply returns the catalogue of visible functions and a report of what was hidden and why. A
// function that policy.reads declares a read is a read in the result, with DeclaredRead set, so
// that every later consumer of the class (the read retry, a saved script's dependencies, a
// direct tool's hint) sees one answer.
func (f *Filter) Apply(cat *catalogue.Catalogue) (*catalogue.Catalogue, Report) {
	report := Report{Hidden: map[Rule][]string{}}
	classified := cat.WithDeclaredReads(f.declaresRead)
	report.Reads = f.describeReads(cat)
	visible := classified.Filter(func(fn catalogue.Function) bool {
		d := f.Decide(fn)
		if !d.Visible {
			report.Hidden[d.Rule] = append(report.Hidden[d.Rule], fn.Name)
		}
		return d.Visible
	})
	report.Visible = visible.Len()
	return visible, report
}

// describeReads reports what the reads patterns do to cat, the catalogue before any change.
func (f *Filter) describeReads(cat *catalogue.Catalogue) ReadDeclarations {
	var out ReadDeclarations
	if len(f.cfg.Reads) == 0 {
		return out
	}
	for _, fn := range cat.Functions() {
		if !f.readsPatternMatches(fn) {
			continue
		}
		destructive := fn.Annotations.Destructive != nil && *fn.Annotations.Destructive
		switch {
		case destructive:
			out.Refused = append(out.Refused, Refusal{Function: fn.Name, Reason: ReasonDestructive})
		case !fn.CanDeclareRead():
			// The upstream already says it is a read, so the pattern changes nothing.
		case !f.nameIsCanonical(fn):
			out.Refused = append(out.Refused, Refusal{Function: fn.Name, Reason: ReasonAdjustedName})
		default:
			out.Declared = append(out.Declared, fn.Name)
			if matchesAny(f.cfg.AllowWrites, fn.Name) {
				out.AlsoAllowWrites = append(out.AlsoAllowWrites, fn.Name)
			}
		}
	}
	for _, pattern := range f.cfg.Reads {
		if !slices.ContainsFunc(cat.Functions(), func(fn catalogue.Function) bool { return matchesAny([]string{pattern}, fn.Name) }) {
			out.Unmatched = append(out.Unmatched, pattern)
		}
	}
	return out
}
