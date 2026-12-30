package catalogue

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds that keep a hostile or enormous schema from costing more than a small, fixed amount.
const (
	// maxSchemaNodes bounds the nodes built from one schema, which also bounds the cost of a
	// $ref chain that fans out.
	maxSchemaNodes = 2000
	// maxSchemaDepth bounds nesting while parsing, whatever the inline depth of a stub.
	maxSchemaDepth = 12
	// maxEnumMembers is the most enum values listed; a longer enum degrades to its base type.
	maxEnumMembers = 30
	// maxUnionMembers is the most anyOf or oneOf members listed; a longer union degrades to the
	// generic type.
	maxUnionMembers = 12
	// maxPropertyNameRunes bounds a property name shown in a stub.
	maxPropertyNameRunes = 100
)

// JSON Schema type names.
const (
	typeString  = "string"
	typeNumber  = "number"
	typeInteger = "integer"
	typeBoolean = "boolean"
	typeNull    = "null"
	typeObject  = "object"
	typeArray   = "array"
)

// node is a JSON Schema reduced to what a stub shows. A schema the parser cannot read, or that
// exceeds a bound, becomes a node with any set, which every renderer prints as the generic type.
type node struct {
	any         bool
	types       []string
	nullable    bool
	description string
	enum        []literal
	union       []*node
	// hasProps is true when "properties" was present, even if empty; closed is true when
	// additionalProperties is false. Together they tell a tool that takes no arguments from a
	// schema that says nothing about its arguments.
	hasProps bool
	closed   bool
	props    []*property
	items    *node
	extra    *node
}

type property struct {
	rawName  string
	name     string
	required bool
	node     *node
}

// literal is one JSON scalar used as an enum or const value. text is its JSON encoding.
type literal struct {
	kind string // typeString, typeNumber, typeBoolean or typeNull
	text string
}

// parseSchema reads a decoded JSON Schema. It never fails: anything unreadable degrades to the
// generic node.
func parseSchema(schema any) *node {
	m, ok := schema.(map[string]any)
	if !ok {
		return &node{any: true}
	}
	p := &parser{budget: maxSchemaNodes, defs: map[string]any{}}
	for _, key := range []string{"$defs", "definitions"} {
		if defs, ok := m[key].(map[string]any); ok {
			for name, def := range defs {
				p.defs["#/"+key+"/"+name] = def
			}
		}
	}
	return p.parse(m, 0)
}

type parser struct {
	budget int
	defs   map[string]any
}

func (p *parser) parse(v any, depth int) *node {
	m, ok := v.(map[string]any)
	if !ok || depth > maxSchemaDepth || p.budget <= 0 {
		return &node{any: true}
	}
	p.budget--
	if ref, ok := m["$ref"].(string); ok {
		return p.parseRef(ref, m, depth)
	}
	n := &node{description: cleanText(stringValue(m["description"]))}
	n.types, n.nullable = readTypes(m["type"])
	if nullable, _ := m["nullable"].(bool); nullable {
		n.nullable = true
	}
	n.enum = readEnum(m)
	p.parseUnion(n, m, depth)
	p.parseAllOf(n, m, depth)
	p.parseObject(n, m, depth)
	if items, ok := m["items"].(map[string]any); ok {
		n.items = p.parse(items, depth+1)
	}
	inferType(n)
	return n
}

// parseRef follows a local reference. A reference to anything else, or one that is not found,
// is the generic node. The reference's own description wins over the target's.
func (p *parser) parseRef(ref string, m map[string]any, depth int) *node {
	target, ok := p.defs[ref]
	if !ok {
		return &node{any: true}
	}
	n := p.parse(target, depth+1)
	if d := cleanText(stringValue(m["description"])); d != "" {
		copied := *n
		copied.description = d
		return &copied
	}
	return n
}

func (p *parser) parseUnion(n *node, m map[string]any, depth int) {
	for _, key := range []string{"anyOf", "oneOf"} {
		members, ok := m[key].([]any)
		if !ok || len(members) == 0 {
			continue
		}
		if len(members) > maxUnionMembers {
			n.any = true
			return
		}
		for _, member := range members {
			n.union = append(n.union, p.parse(member, depth+1))
		}
		return
	}
}

// parseAllOf merges the object members of allOf into n. A member that is not an object schema
// is ignored, which can only loosen the stub.
func (p *parser) parseAllOf(n *node, m map[string]any, depth int) {
	members, ok := m["allOf"].([]any)
	if !ok {
		return
	}
	byName := map[string]*property{}
	for _, prop := range n.props {
		byName[prop.name] = prop
	}
	for _, member := range members {
		sub := p.parse(member, depth+1)
		if n.description == "" {
			n.description = sub.description
		}
		if len(n.types) == 0 {
			n.types = sub.types
		}
		n.hasProps = n.hasProps || sub.hasProps
		for _, prop := range sub.props {
			if existing, ok := byName[prop.name]; ok {
				existing.required = existing.required || prop.required
				continue
			}
			n.props = append(n.props, prop)
			byName[prop.name] = prop
		}
	}
	sort.Slice(n.props, func(i, j int) bool { return n.props[i].name < n.props[j].name })
}

func (p *parser) parseObject(n *node, m map[string]any, depth int) {
	if props, ok := m["properties"].(map[string]any); ok {
		n.hasProps = true
		required := requiredSet(m["required"])
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			n.props = append(n.props, &property{
				name:     cleanName(name),
				rawName:  name,
				required: required[name],
				node:     p.parse(props[name], depth+1),
			})
		}
	}
	switch extra := m["additionalProperties"].(type) {
	case bool:
		n.closed = !extra
	case map[string]any:
		n.extra = p.parse(extra, depth+1)
	}
}

// inferType fills in the type when the schema names none but shows its shape. A node with no
// shape at all is the generic node.
func inferType(n *node) {
	if n.any || len(n.types) > 0 || len(n.union) > 0 || len(n.enum) > 0 {
		return
	}
	switch {
	case n.hasProps || n.extra != nil:
		n.types = []string{typeObject}
	case n.items != nil:
		n.types = []string{typeArray}
	default:
		n.any = true
	}
}

// readTypes reads "type", which is a string or a list of strings. "null" in a list becomes the
// nullable flag so that renderers add it once, last.
func readTypes(v any) (types []string, nullable bool) {
	var names []string
	switch t := v.(type) {
	case string:
		names = []string{t}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				names = append(names, s)
			}
		}
	}
	for _, name := range names {
		if name == typeNull && len(names) > 1 {
			nullable = true
			continue
		}
		types = append(types, name)
	}
	return types, nullable
}

// readEnum reads enum or const as scalar literals. An enum with a non-scalar member or more than
// maxEnumMembers values is dropped, so the stub shows the base type instead.
func readEnum(m map[string]any) []literal {
	if c, ok := m["const"]; ok {
		if lit, ok := scalarLiteral(c); ok {
			return []literal{lit}
		}
		return nil
	}
	values, ok := m["enum"].([]any)
	if !ok || len(values) == 0 || len(values) > maxEnumMembers {
		return nil
	}
	lits := make([]literal, 0, len(values))
	for _, v := range values {
		lit, ok := scalarLiteral(v)
		if !ok {
			return nil
		}
		lits = append(lits, lit)
	}
	return lits
}

func scalarLiteral(v any) (literal, bool) {
	switch x := v.(type) {
	case string:
		return literal{kind: typeString, text: jsonString(cleanText(x))}, true
	case bool:
		return literal{kind: typeBoolean, text: map[bool]string{true: "true", false: "false"}[x]}, true
	case float64:
		text, err := json.Marshal(x)
		return literal{kind: typeNumber, text: string(text)}, err == nil
	case nil:
		return literal{kind: typeNull, text: "null"}, true
	}
	return literal{}, false
}

func requiredSet(v any) map[string]bool {
	set := map[string]bool{}
	list, _ := v.([]any)
	for _, e := range list {
		if s, ok := e.(string); ok {
			set[s] = true
		}
	}
	return set
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

// jsonString encodes s as a JSON string without HTML escaping, so a "<" stays readable.
func jsonString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return `""`
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// cleanText makes untrusted text safe to print to a terminal and to put in a stub. It replaces
// invalid UTF-8, turns control characters other than newline and tab into spaces, and removes
// the invisible and bidirectional-control characters that can disguise what a line says.
func cleanText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case unicode.IsControl(r):
			return ' '
		case isInvisible(r):
			return -1
		}
		return r
	}, s)
}

// isInvisible reports zero-width and bidirectional-control characters.
func isInvisible(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F, // zero-width space, joiners, direction marks
		r >= 0x202A && r <= 0x202E, // bidirectional embeddings and overrides
		r >= 0x2060 && r <= 0x2064, // word joiner and invisible operators
		r >= 0x2066 && r <= 0x2069, // bidirectional isolates
		r == 0xFEFF, r == 0x00AD, r == 0x2028, r == 0x2029:
		return true
	}
	return false
}

// cleanName cleans a property name and bounds its length. The name is data: a stub quotes it
// when it is not a plain identifier.
func cleanName(name string) string {
	name = strings.NewReplacer("\n", " ", "\t", " ").Replace(cleanText(name))
	if utf8.RuneCountInString(name) > maxPropertyNameRunes {
		name = string([]rune(name)[:maxPropertyNameRunes])
	}
	return name
}
