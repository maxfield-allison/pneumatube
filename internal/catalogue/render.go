package catalogue

import (
	"regexp"
	"strings"
)

// MaxInlineDepth is how many levels of nested object are written out in a stub. An object
// nested deeper than this is shown as a generic string-keyed map.
const MaxInlineDepth = 3

// field is one entry of an inline object type, already rendered.
type field struct {
	name     string
	typ      string
	optional bool
}

// dialect holds how one target language writes each kind of type. The walk over the schema is
// shared; only the spelling differs.
type dialect struct {
	any, str, num, integer, boolean, null string
	array                                 func(elem string) string
	record                                func(value string) string
	object                                func(fields []field) string
	union                                 func(parts []string) string
	literals                              func(lits []literal) string
}

// typeOf renders n. depth is how many objects enclose n; an object at MaxInlineDepth becomes
// the generic map.
func (d *dialect) typeOf(n *node, depth int) string {
	if n == nil || n.any {
		return d.any
	}
	var parts []string
	switch {
	case len(n.union) > 0:
		for _, member := range n.union {
			parts = append(parts, d.typeOf(member, depth))
		}
	case len(n.enum) > 0:
		parts = append(parts, d.literals(n.enum))
	default:
		for _, t := range n.types {
			parts = append(parts, d.single(n, t, depth))
		}
	}
	if n.nullable {
		parts = append(parts, d.null)
	}
	return d.join(parts)
}

// join combines union members, dropping repeats. A union that contains the generic type is the
// generic type.
func (d *dialect) join(parts []string) string {
	seen := map[string]bool{}
	unique := parts[:0:0]
	for _, p := range parts {
		if p == d.any {
			return d.any
		}
		if !seen[p] {
			seen[p] = true
			unique = append(unique, p)
		}
	}
	switch len(unique) {
	case 0:
		return d.any
	case 1:
		return unique[0]
	}
	return d.union(unique)
}

// single renders one JSON type name of n.
func (d *dialect) single(n *node, jsonType string, depth int) string {
	switch jsonType {
	case typeString:
		return d.str
	case typeNumber:
		return d.num
	case typeInteger:
		return d.integer
	case typeBoolean:
		return d.boolean
	case typeNull:
		return d.null
	case typeArray:
		elem := d.any
		if n.items != nil {
			elem = d.typeOf(n.items, depth+1)
		}
		return d.array(elem)
	case typeObject:
		return d.objectType(n, depth)
	}
	return d.any
}

func (d *dialect) objectType(n *node, depth int) string {
	switch {
	case depth >= MaxInlineDepth:
		return d.record(d.any)
	case len(n.props) == 0 && n.extra != nil:
		return d.record(d.typeOf(n.extra, depth+1))
	case len(n.props) == 0 && n.hasProps:
		return d.object(nil)
	case len(n.props) == 0:
		return d.record(d.any)
	}
	return d.object(d.fields(n, depth+1))
}

// fields renders the properties of n in stub order.
func (d *dialect) fields(n *node, depth int) []field {
	props := orderedProps(n)
	fields := make([]field, len(props))
	for i, p := range props {
		fields[i] = field{name: p.name, typ: d.typeOf(p.node, depth), optional: !p.required}
	}
	return fields
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// propertyKey writes a property name bare when it is a plain identifier and quoted otherwise.
func propertyKey(name string) string {
	if identifierPattern.MatchString(name) {
		return name
	}
	return jsonString(name)
}

// Spellings that appear in more than one dialect.
const (
	tsUnknown = "unknown"
	pyAny     = "Any"
	pyNone    = "None"
)

// tsDialect writes TypeScript types. JSDoc uses the same spelling.
var tsDialect = &dialect{
	any: tsUnknown, str: "string", num: "number", integer: "number", boolean: "boolean", null: "null",
	array: func(elem string) string {
		if strings.Contains(elem, " | ") {
			return "(" + elem + ")[]"
		}
		return elem + "[]"
	},
	record: func(value string) string { return "Record<string, " + value + ">" },
	object: func(fields []field) string {
		if len(fields) == 0 {
			return "{}"
		}
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = tsMember(f)
		}
		return "{ " + strings.Join(parts, "; ") + " }"
	},
	union: func(parts []string) string { return strings.Join(parts, " | ") },
	literals: func(lits []literal) string {
		parts := make([]string, len(lits))
		for i, l := range lits {
			parts[i] = l.text
		}
		return strings.Join(parts, " | ")
	},
}

// tsMember writes one object member, such as `state?: "open" | "closed"`.
func tsMember(f field) string {
	key := propertyKey(f.name)
	if f.optional {
		key += "?"
	}
	return key + ": " + f.typ
}

// pyLiterals writes enum values as a typing.Literal.
func pyLiterals(lits []literal) string {
	parts := make([]string, len(lits))
	for i, l := range lits {
		switch l.kind {
		case typeBoolean:
			parts[i] = map[string]string{"true": "True", "false": "False"}[l.text]
		case typeNull:
			parts[i] = pyNone
		default:
			parts[i] = l.text
		}
	}
	return "Literal[" + strings.Join(parts, ", ") + "]"
}

// pyDialect writes Python annotations. Every object is a dict[str, Any]: Python has no inline
// object type, and the shape of a nested object goes in the docstring (see pyShapeDialect).
var pyDialect = &dialect{
	any: pyAny, str: "str", num: "float", integer: "int", boolean: "bool", null: pyNone,
	array:    func(elem string) string { return "list[" + elem + "]" },
	record:   func(value string) string { return "dict[str, " + value + "]" },
	object:   func([]field) string { return "dict[str, " + pyAny + "]" },
	union:    func(parts []string) string { return strings.Join(parts, " | ") },
	literals: pyLiterals,
}

// pyShapeDialect is pyDialect with objects written out, for docstrings: {name: str, tags?: list[str]}.
var pyShapeDialect = &dialect{
	any: pyAny, str: "str", num: "float", integer: "int", boolean: "bool", null: pyNone,
	array:  pyDialect.array,
	record: pyDialect.record,
	object: func(fields []field) string {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = tsMember(f)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	},
	union:    pyDialect.union,
	literals: pyLiterals,
}
