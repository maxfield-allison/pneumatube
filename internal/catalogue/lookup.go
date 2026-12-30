package catalogue

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Lookup hints name a read function that can look up a typed ID from a search result.
const (
	// maxLookupTakers is the most functions named for one id field. A field that more functions
	// could take than this gets no line, because a long list does not tell the model which one.
	maxLookupTakers = 3
	// maxLookupLines bounds the lines one search adds.
	maxLookupLines = 3
	idSuffix       = "_id"
)

// idTaker is a read function whose only required argument is an id.
type idTaker struct {
	name     string
	param    string
	resultID string
}

// lookupHints returns at most maxLookupLines lines, one per id field in the hits' results that
// some function not already shown can look up, or nil.
func (c *Catalogue) lookupHints(hits []SearchHit, lang Language) []string {
	shown := make(map[string]bool, len(hits))
	var fields []string
	seen := map[string]bool{}
	for _, h := range hits {
		shown[h.Function] = true
		for _, name := range c.lookupFields(h.Function) {
			if !seen[name] {
				seen[name] = true
				fields = append(fields, name)
			}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	var takers []idTaker
	if c.lookups == nil {
		takers = c.idTakers()
	}
	var lines []string
	for _, field := range fields {
		chosen := c.lookupChoices(field, takers)
		lines = appendLookupLine(lines, field, chosen, shown, lang)
		if len(lines) == maxLookupLines {
			break
		}
	}
	return lines
}

type lookupIndex struct {
	fields  map[string][]string
	choices map[string][]idTaker
}

// WithLookupHints indexes lookup hints once for a finished discovery catalogue.
func (c *Catalogue) WithLookupHints() *Catalogue {
	index := &lookupIndex{fields: make(map[string][]string), choices: make(map[string][]idTaker)}
	takers := indexLookupTakers(c.idTakers())
	for _, f := range c.functions {
		fields := idFields(f.OutputSchema)
		index.fields[f.Name] = fields
		for _, field := range fields {
			if _, ok := index.choices[field]; !ok {
				index.choices[field] = takers.choices(field)
			}
		}
	}
	out := *c
	out.lookups = index
	out.ranking = make([]functionIndex, len(c.functions))
	for i := range c.functions {
		out.ranking[i] = indexFunction(&c.functions[i])
	}
	return &out
}

type lookupTakers struct {
	exact, result, suffix map[string][]idTaker
}

func indexLookupTakers(takers []idTaker) lookupTakers {
	index := lookupTakers{
		exact:  make(map[string][]idTaker),
		result: make(map[string][]idTaker),
		suffix: make(map[string][]idTaker),
	}
	for _, taker := range takers {
		if taker.param != "id" {
			addLookupTaker(index.exact, taker.param, taker)
			continue
		}
		if taker.resultID != "" {
			addLookupTaker(index.result, taker.resultID, taker)
		}
		// Function names are capped, so indexing their suffixes is bounded per taker.
		for name := lookupWords(taker.name); name != ""; {
			addLookupTaker(index.suffix, name, taker)
			_, name, _ = strings.Cut(name, " ")
		}
	}
	return index
}

func addLookupTaker(index map[string][]idTaker, key string, taker idTaker) {
	// Keep one extra as an overflow marker. Four matches suppress the whole hint.
	if len(index[key]) <= maxLookupTakers {
		index[key] = append(index[key], taker)
	}
}

func (index lookupTakers) choices(field string) []idTaker {
	if exact := index.exact[field]; len(exact) > 0 {
		return exact
	}
	fromResult := index.result[field]
	fromName := index.suffix[lookupWords(strings.TrimSuffix(field, idSuffix))]
	if len(fromResult) > maxLookupTakers || len(fromName) == 0 {
		return fromResult
	}
	if len(fromName) > maxLookupTakers || len(fromResult) == 0 {
		return fromName
	}
	both := slices.Clone(fromResult)
	for _, taker := range fromName {
		if !slices.Contains(fromResult, taker) {
			both = append(both, taker)
		}
	}
	slices.SortFunc(both, func(a, b idTaker) int { return strings.Compare(a.name, b.name) })
	return both
}

func lookupWords(name string) string {
	parts := words(name)
	for i, part := range parts {
		parts[i] = stem(part)
	}
	return strings.Join(parts, " ")
}

func (c *Catalogue) lookupFields(function string) []string {
	if c.lookups != nil {
		return c.lookups.fields[function]
	}
	if f, ok := c.Lookup(function); ok {
		return idFields(f.OutputSchema)
	}
	return nil
}

func (c *Catalogue) lookupChoices(field string, takers []idTaker) []idTaker {
	if c.lookups != nil {
		return c.lookups.choices[field]
	}
	return matchingIDTakers(field, takers)
}

func matchingIDTakers(field string, takers []idTaker) []idTaker {
	var exact []idTaker
	for _, t := range takers {
		if t.param == field {
			exact = append(exact, t)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	var generic []idTaker
	for _, t := range takers {
		if t.param == "id" && t.matchesType(field) {
			generic = append(generic, t)
		}
	}
	return generic
}

func appendLookupLine(lines []string, field string, chosen []idTaker, shown map[string]bool, lang Language) []string {
	if len(chosen) > maxLookupTakers {
		return lines
	}
	var calls []string
	for _, t := range chosen {
		if !shown[t.name] {
			calls = append(calls, lookupCall(t, lang))
		}
	}
	if len(calls) == 0 {
		return lines
	}
	return append(lines, fmt.Sprintf("To turn %s into a name or details, call %s.", field, strings.Join(calls, " or ")))
}

// idTakers lists the read functions whose input schema requires
// exactly one argument named id or ending in _id, in name order.
func (c *Catalogue) idTakers() []idTaker {
	var out []idTaker
	for _, f := range c.functions {
		if f.Class != ClassRead {
			continue
		}
		var in struct {
			Required []string `json:"required"`
		}
		if json.Unmarshal(f.InputSchema, &in) != nil || len(in.Required) != 1 {
			continue
		}
		if p := in.Required[0]; p == "id" || strings.HasSuffix(p, idSuffix) {
			taker := idTaker{name: f.Name, param: p}
			if p == "id" {
				taker.resultID = lookupResultID(&f)
			}
			out = append(out, taker)
		}
	}
	return out
}

// A generic lookup can declare its type through a single top-level scalar ID.
func lookupResultID(f *Function) string {
	props, _ := propsOf(f.sourceOutput())
	var result string
	for _, p := range props {
		if !strings.HasSuffix(p.rawName, idSuffix) || !compatibleSource(p.node, jsonStringType|jsonInteger|jsonFraction) {
			continue
		}
		if result != "" {
			return ""
		}
		result = p.rawName
	}
	return result
}

// A generic id must identify the entity named by the function's last words or a
// typed ID in its declared result. Use the same simple plural folding as search.
func (t idTaker) matchesType(field string) bool {
	if t.resultID == field {
		return true
	}
	entity := words(strings.TrimSuffix(field, idSuffix))
	name := words(t.name)
	if len(entity) == 0 || len(name) < len(entity) {
		return false
	}
	for i, part := range name[len(name)-len(entity):] {
		if stem(part) != stem(entity[i]) {
			return false
		}
	}
	return true
}

// lookupCall writes a call the way a script in lang makes it.
func lookupCall(t idTaker, lang Language) string {
	if lang == Python {
		return fmt.Sprintf("%s(%s=...)", t.name, t.param)
	}
	return fmt.Sprintf("%s({ %s })", t.name, t.param)
}

// idFields returns the property names ending in _id anywhere in a result schema, sorted. A
// missing or unreadable schema has none.
func idFields(schema json.RawMessage) []string {
	if len(schema) == 0 {
		return nil
	}
	var root any
	if json.Unmarshal(schema, &root) != nil {
		return nil
	}
	found := map[string]bool{}
	collectIDFields(root, 0, found)
	out := make([]string, 0, len(found))
	for name := range found {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func collectIDFields(node any, depth int, found map[string]bool) {
	m, ok := node.(map[string]any)
	if !ok || depth > maxSchemaDepth {
		return
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for name, sub := range props {
			if strings.HasSuffix(name, idSuffix) {
				found[name] = true
			}
			collectIDFields(sub, depth+1, found)
		}
	}
	if items, ok := m["items"]; ok {
		collectIDFields(items, depth+1, found)
	}
}
