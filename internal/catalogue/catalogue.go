// Package catalogue turns an upstream tool list into the functions a script can call, and
// answers the two questions a model asks before writing a script: which functions exist
// (Search) and what do they look like (Describe).
//
// Function names are stable: they depend only on the upstream tool names, never on the order
// the upstream listed them in. A name that is already a clean identifier is never changed by
// the arrival of another tool.
package catalogue

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// Class says what a function may do. It is derived from the tool's annotations, and an operator's
// policy.reads declaration can make a write function a read (see WithDeclaredReads). Policy hides
// every function that is not a read unless it is named in allow_writes.
type Class string

// Function classes. Tool annotations distinguish reads and writes. ClassPrivate and ClassOutward
// are reserved.
const (
	// ClassRead: the tool declares that it does not modify its environment, or the operator
	// declared it a read (Function.DeclaredRead) and the upstream did not say otherwise.
	ClassRead Class = "read"
	// ClassWrite: anything not declared read-only. It is the default.
	ClassWrite Class = "write"
	// ClassPrivate is reserved for functions that return data restricted to a trusted environment.
	ClassPrivate Class = "private"
	// ClassOutward is reserved for functions that send data to the outside world.
	ClassOutward Class = "outward"
)

// Function is one callable function and everything known about the tool behind it.
type Function struct {
	// Name is the function's name in scripts: [a-z0-9_], starting with a letter or underscore.
	Name string
	// TypeName is the stem of this function's TypeScript type names (NameArgs, NameResult). It
	// is unique across the catalogue.
	TypeName string
	// Tool is the dispatch key. For a namespaced source it includes the source prefix.
	Tool string
	// Upstream names the upstream the tool came from.
	Upstream    string
	Description string
	// InputSchema and OutputSchema are the upstream's JSON schemas; OutputSchema is nil when
	// the tool declared none.
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  upstream.Annotations
	Class        Class
	// DeclaredRead is true when the operator, not the upstream, made the function a read: the
	// tool carries no read-only annotation and policy.reads names it. Annotations still holds
	// only what the upstream said.
	DeclaredRead bool
	// Hint is the operator's note on what the function returns, or nil. WithHints sets it.
	Hint *Hint

	input  *node
	output *node
}

// Adjustment records a tool whose function name differs from its tool name.
type Adjustment struct {
	Tool     string
	Function string
	// Reason lists why: "characters changed", "reserved name", "collision".
	Reason string
}

// Catalogue is the set of functions for one upstream.
type Catalogue struct {
	functions   []Function // sorted by Name
	byName      map[string]int
	adjustments []Adjustment
	routes      *routeGraph
	lookups     *lookupIndex
	ranking     []functionIndex
}

// Build creates the catalogue for the named upstream. It never fails: a tool whose schema cannot
// be read still gets a function with generic types.
func Build(upstreamName string, tools []upstream.Tool) *Catalogue {
	sorted := append([]upstream.Tool(nil), tools...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	// A repeated dispatch key must not reserve a second function name. Keep the first
	// definition, as the upstream client does before building the catalogue.
	sorted = slices.CompactFunc(sorted, func(a, b upstream.Tool) bool { return a.Name == b.Name })

	taken := newNameSet(len(sorted))
	names := make([]string, len(sorted))
	reasons := make([][]string, len(sorted))
	// Tools whose name is already a valid function name claim it first, so that adding another
	// tool can never rename them.
	for i, t := range sorted {
		if functionBase(t) == t.Name && !isReserved(t.Name) {
			names[i] = taken.claim(t.Name, "_", MaxFunctionNameLen)
		}
	}
	for i, t := range sorted {
		if names[i] != "" {
			continue
		}
		base, why := adjustedBase(t)
		names[i] = taken.claim(base, "_", MaxFunctionNameLen)
		if names[i] != base {
			why = append(why, "collision")
		}
		reasons[i] = why
	}

	c := &Catalogue{byName: map[string]int{}}
	typeNames := newNameSet(len(sorted))
	for i, t := range sorted {
		f := newFunction(upstreamName, t, names[i])
		f.TypeName = typeNames.claim(pascalCase(f.Name), "", 1<<30)
		c.functions = append(c.functions, f)
		if len(reasons[i]) > 0 {
			c.adjustments = append(c.adjustments, Adjustment{Tool: t.Name, Function: f.Name, Reason: strings.Join(reasons[i], ", ")})
		}
	}
	sort.SliceStable(c.functions, func(i, j int) bool { return c.functions[i].Name < c.functions[j].Name })
	for i, f := range c.functions {
		c.byName[f.Name] = i
	}
	return c
}

// adjustedBase returns the sanitized name for a tool and the reasons it differs from the tool name.
func adjustedBase(tool upstream.Tool) (string, []string) {
	var why []string
	base := functionBase(tool)
	if base != tool.Name {
		why = append(why, "characters changed")
	}
	if isReserved(base) {
		base = truncateName(base, MaxFunctionNameLen-len(reservedSuffix)) + reservedSuffix
		why = append(why, "reserved name")
	}
	return base, why
}

func functionBase(tool upstream.Tool) string {
	if tool.Source == "" {
		return sanitizeName(tool.Name)
	}
	prefix := tool.Source + upstream.NamespaceSeparator
	raw := strings.TrimPrefix(tool.Name, prefix)
	return truncateName(prefix+sanitizeName(raw), MaxFunctionNameLen)
}

func newFunction(upstreamName string, t upstream.Tool, name string) Function {
	if t.Source != "" {
		upstreamName = t.Source
	}
	f := Function{
		Name:        name,
		Tool:        t.Name,
		Upstream:    upstreamName,
		Description: cleanText(descriptionOf(t)),
		Annotations: t.Annotations,
		Class:       classify(t),
		input:       parseSchema(t.InputSchema),
		output:      nil,
	}
	f.InputSchema = marshalSchema(t.InputSchema)
	if t.OutputSchema != nil {
		f.OutputSchema = marshalSchema(t.OutputSchema)
		f.output = parseSchema(t.OutputSchema)
	}
	return f
}

// descriptionOf prefers the description and falls back to a title.
func descriptionOf(t upstream.Tool) string {
	switch {
	case strings.TrimSpace(t.Description) != "":
		return t.Description
	case t.Title != "":
		return t.Title
	}
	return t.Annotations.Title
}

func marshalSchema(schema any) json.RawMessage {
	if schema == nil {
		return nil
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	return data
}

// classify derives a function's class from upstream hints. Treat an absent or
// contradictory read-only declaration as a write.
func classify(t upstream.Tool) Class {
	destructive := t.Annotations.Destructive != nil && *t.Annotations.Destructive
	if t.HasAnnotations && t.Annotations.ReadOnly && !destructive {
		return ClassRead
	}
	return ClassWrite
}

// CanDeclareRead reports whether an operator may declare the function a read: it is a write
// because the upstream said nothing, or said it is not read-only, and the upstream did not mark
// it destructive. An explicit statement from the upstream wins over the operator's declaration,
// so a destructive tool stays a write, including one that also claims to be read-only.
func (f Function) CanDeclareRead() bool {
	destructive := f.Annotations.Destructive != nil && *f.Annotations.Destructive
	return f.Class == ClassWrite && !destructive
}

// WithDeclaredReads returns a catalogue in which every function that declared selects, and that
// CanDeclareRead, is a read with DeclaredRead set. Names, types and order do not change. It
// returns the catalogue itself when nothing changes.
func (c *Catalogue) WithDeclaredReads(declared func(Function) bool) *Catalogue {
	var out *Catalogue
	for i, f := range c.functions {
		if !f.CanDeclareRead() || !declared(f) {
			continue
		}
		if out == nil {
			out = &Catalogue{
				functions:   append([]Function(nil), c.functions...),
				byName:      c.byName,
				adjustments: c.adjustments,
			}
		}
		out.functions[i].Class = ClassRead
		out.functions[i].DeclaredRead = true
	}
	if out == nil {
		return c
	}
	return out
}

// Len returns the number of functions.
func (c *Catalogue) Len() int { return len(c.functions) }

// Functions returns every function in name order. The caller must not modify the result.
func (c *Catalogue) Functions() []Function { return c.functions }

// Lookup returns the function with the given script name.
func (c *Catalogue) Lookup(name string) (Function, bool) {
	i, ok := c.byName[name]
	if !ok {
		return Function{}, false
	}
	return c.functions[i], true
}

// Names returns the function names in order, which is what the runner needs as the list of
// callable functions.
func (c *Catalogue) Names() []string {
	names := make([]string, len(c.functions))
	for i, f := range c.functions {
		names[i] = f.Name
	}
	return names
}

// Adjustments lists the tools whose function name differs from the tool name, ordered by tool name.
func (c *Catalogue) Adjustments() []Adjustment { return c.adjustments }

// Filter returns a catalogue holding only the functions for which keep returns true. Every kept
// function keeps its name, so the filtered catalogue and the full one agree on what a name means
// and a filter change never renames a function.
func (c *Catalogue) Filter(keep func(Function) bool) *Catalogue {
	out := &Catalogue{byName: map[string]int{}}
	for _, f := range c.functions {
		if keep(f) {
			out.byName[f.Name] = len(out.functions)
			out.functions = append(out.functions, f)
		}
	}
	for _, a := range c.adjustments {
		if _, ok := out.byName[a.Function]; ok {
			out.adjustments = append(out.adjustments, a)
		}
	}
	return out
}

// OnlyUpstreams returns the subset owned by the named sources. Nil keeps the whole catalogue.
func (c *Catalogue) OnlyUpstreams(sources []string) *Catalogue {
	if sources == nil {
		return c
	}
	return c.Filter(func(f Function) bool { return slices.Contains(sources, f.Upstream) })
}

// WithDiscoverable adds local entries to a discovery view. Upstream functions retain
// their names and types. A local entry with an existing name is ignored.
func (c *Catalogue) WithDiscoverable(tools []upstream.Tool) *Catalogue {
	if len(tools) == 0 {
		return c
	}
	out := &Catalogue{
		functions:   append([]Function(nil), c.functions...),
		adjustments: c.adjustments,
		byName:      make(map[string]int, len(c.functions)+len(tools)),
	}
	typeNames := newNameSet(len(c.functions) + len(tools))
	names := make(map[string]bool, len(tools))
	for _, f := range c.functions {
		typeNames.taken[f.TypeName] = 1
	}
	for _, tool := range tools {
		if _, exists := c.Lookup(tool.Name); exists || names[tool.Name] {
			continue
		}
		names[tool.Name] = true
		f := newFunction("script-library", tool, tool.Name)
		f.TypeName = typeNames.claim(pascalCase(f.Name), "", 1<<30)
		out.functions = append(out.functions, f)
	}
	sort.SliceStable(out.functions, func(i, j int) bool { return out.functions[i].Name < out.functions[j].Name })
	for i, f := range out.functions {
		out.byName[f.Name] = i
	}
	return out
}
