package catalogue

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Limits on the text a stub carries.
const (
	// MaxDescriptionRunes is the longest function description kept in a stub; more is cut.
	MaxDescriptionRunes = 1500
	// MaxFieldDescriptionRunes is the longest description kept for one argument or result field.
	MaxFieldDescriptionRunes = 300
	// MaxSignatureRunes is the longest one-line signature in search results; more is cut.
	MaxSignatureRunes = 160
	// MaxSummaryRunes is the longest one-line description shown beside a signature.
	MaxSummaryRunes = 100
	// pyWrapColumn is the width past which a Python signature is written one parameter per line.
	pyWrapColumn = 100
)

// Stub returns the full typed stub for f in the language: types for the arguments and, when the
// tool declares an output schema, for the result, then the function with its description. The
// stub is documentation for the model; the function itself is provided to the script by the
// runner.
func (f *Function) Stub(lang Language) string {
	switch lang {
	case Python:
		return pythonStub(f)
	case JavaScript:
		return javascriptStub(f)
	case TypeScript:
		return typescriptStub(f)
	}
	return typescriptStub(f)
}

// propsOf returns the arguments of the function in stub order (required first, then optional,
// each in name order). generic is true when the schema does not say what the arguments are, in
// which case the stub accepts any keyed arguments.
func propsOf(n *node) (props []*property, generic bool) {
	if !isObjectNode(n) {
		return nil, true
	}
	if len(n.props) == 0 {
		return nil, !n.hasProps && !n.closed
	}
	return orderedProps(n), false
}

// orderedProps lists n's properties with the required ones first. Within each group the order is
// by name, because the decoded schema does not keep the order the upstream wrote. A name that is
// repeated after cleaning is listed once.
func orderedProps(n *node) []*property {
	var required, optional []*property
	seen := map[string]bool{}
	for _, p := range n.props {
		if seen[p.name] {
			continue
		}
		seen[p.name] = true
		if p.required {
			required = append(required, p)
		} else {
			optional = append(optional, p)
		}
	}
	return append(required, optional...)
}

// isObjectNode reports whether n is a plain object schema.
func isObjectNode(n *node) bool {
	return n != nil && !n.any && !n.nullable && len(n.union) == 0 && len(n.enum) == 0 &&
		len(n.types) == 1 && n.types[0] == typeObject
}

// hasResultFields reports whether the output schema is an object with named fields, which a
// TypeScript stub declares as an interface.
func hasResultFields(n *node) bool { return isObjectNode(n) && len(n.props) > 0 }

// ---- TypeScript ----------------------------------------------------------------------------

func typescriptStub(f *Function) string {
	var b strings.Builder
	props, generic := propsOf(f.input)
	writeTSInterface(&b, f.TypeName+"Args", props, generic)
	result := tsUnknown
	if f.returnsText() {
		result = tsDialect.str
	}
	if f.output != nil {
		result = f.TypeName + "Result"
		b.WriteString("\n")
		if hasResultFields(f.output) {
			writeTSInterface(&b, result, orderedProps(f.output), false)
		} else {
			fmt.Fprintf(&b, "type %s = %s;\n", result, tsDialect.typeOf(f.output, 0))
		}
	}
	b.WriteString("\n")
	for _, line := range docLines(f.docText()) {
		b.WriteString(line + "\n")
	}
	fmt.Fprintf(&b, "declare function %s(args: %sArgs): Promise<%s>;\n", f.Name, f.TypeName, result)
	return b.String()
}

func writeTSInterface(b *strings.Builder, name string, props []*property, generic bool) {
	if len(props) == 0 && !generic {
		fmt.Fprintf(b, "interface %s {}\n", name)
		return
	}
	fmt.Fprintf(b, "interface %s {\n", name)
	if generic {
		b.WriteString("  [key: string]: unknown;\n")
	}
	for _, p := range props {
		if p.node != nil && p.node.description != "" {
			b.WriteString("  " + oneLineDoc(p.node.description, MaxFieldDescriptionRunes) + "\n")
		}
		fmt.Fprintf(b, "  %s;\n", tsMember(field{name: p.name, typ: tsDialect.typeOf(p.node, 1), optional: !p.required}))
	}
	b.WriteString("}\n")
}

// ---- JavaScript ----------------------------------------------------------------------------

func javascriptStub(f *Function) string {
	var b strings.Builder
	b.WriteString("/**\n")
	for _, line := range f.docText() {
		b.WriteString(strings.TrimRight(" * "+escapeCommentEnd(line), " ") + "\n")
	}
	b.WriteString(" * @param {object} args\n")
	props, generic := propsOf(f.input)
	if generic {
		b.WriteString(" * @param {Object<string, unknown>} [args.extra] - any other named arguments\n")
	}
	for _, p := range props {
		b.WriteString(jsdocParam(p) + "\n")
	}
	result := tsUnknown
	switch {
	case f.output != nil:
		result = tsDialect.typeOf(f.output, 0)
	case f.returnsText():
		result = tsDialect.str
	}
	fmt.Fprintf(&b, " * @returns {Promise<%s>}\n */\n", escapeCommentEnd(result))
	fmt.Fprintf(&b, "async function %s(args) {}\n", f.Name)
	return b.String()
}

func jsdocParam(p *property) string {
	path := "args." + p.name
	if !identifierPattern.MatchString(p.name) {
		path = "args[" + jsonString(p.name) + "]"
	}
	if !p.required {
		path = "[" + path + "]"
	}
	line := fmt.Sprintf(" * @param {%s} %s", escapeCommentEnd(tsDialect.typeOf(p.node, 1)), escapeCommentEnd(path))
	if p.node != nil && p.node.description != "" {
		line += " - " + escapeCommentEnd(flatten(p.node.description, MaxFieldDescriptionRunes))
	}
	return line
}

// ---- Python --------------------------------------------------------------------------------

var pythonKeywords = toSet(
	"False", "None", "True", "and", "as", "assert", "async", "await", "break", "class", "continue",
	"def", "del", "elif", "else", "except", "finally", "for", "from", "global", "if", "import", "in",
	"is", "lambda", "nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield",
)

func pythonStub(f *Function) string {
	props, generic := propsOf(f.input)
	var params, docs, extras []string
	for _, p := range props {
		if !isPythonName(p.name) {
			extras = append(extras, jsonString(p.name))
			continue
		}
		param := p.name + ": " + pyDialect.typeOf(p.node, 1)
		if !p.required {
			param += " = ..."
		}
		params = append(params, param)
		if doc := pyParamDoc(p); doc != "" {
			docs = append(docs, doc)
		}
	}
	if generic || len(extras) > 0 {
		params = append(params, "**kwargs: "+pyAny)
	}
	if len(extras) > 0 {
		docs = append(docs, extraNamesDoc(extras))
	}
	returns := pyAny
	switch {
	case f.output != nil:
		returns = pyDialect.typeOf(f.output, 0)
	case f.returnsText():
		returns = pyDialect.str
	}
	var b strings.Builder
	b.WriteString(pySignature(f.Name, params, returns))
	b.WriteString(pyDocstring(f, docs))
	return b.String()
}

// extraNamesDoc explains how to pass arguments whose names cannot be Python keyword names.
func extraNamesDoc(extras []string) string {
	list := strings.Join(extras, ", ")
	if len(extras) == 1 {
		return "kwargs: also takes " + list + ", which is not a valid Python name; pass it as **{" + extras[0] + ": value}."
	}
	return "kwargs: also takes " + list + ", which are not valid Python names; pass them as **{name: value}."
}

func isPythonName(name string) bool {
	return identifierPattern.MatchString(name) && !strings.Contains(name, "$") && !pythonKeywords[name]
}

// pySignature writes the def line, keyword-only. It wraps one parameter per line when the line
// would be long.
func pySignature(name string, params []string, returns string) string {
	list := params
	if len(params) > 0 && !strings.HasPrefix(params[0], "**") {
		list = append([]string{"*"}, params...)
	}
	one := fmt.Sprintf("async def %s(%s) -> %s:", name, strings.Join(list, ", "), returns)
	if utf8.RuneCountInString(one) <= pyWrapColumn {
		return one + "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "async def %s(\n", name)
	for _, p := range list {
		fmt.Fprintf(&b, "    %s,\n", p)
	}
	fmt.Fprintf(&b, ") -> %s:\n", returns)
	return b.String()
}

// pyParamDoc writes one "Args:" line: the description, then the nested shape when the
// annotation alone (dict[str, Any]) would hide it.
func pyParamDoc(p *property) string {
	var parts []string
	if p.node != nil && p.node.description != "" {
		parts = append(parts, flatten(p.node.description, MaxFieldDescriptionRunes))
	}
	if shape, ann := pyShapeDialect.typeOf(p.node, 1), pyDialect.typeOf(p.node, 1); shape != ann {
		parts = append(parts, "Shape: "+shape)
	}
	if len(parts) == 0 {
		return ""
	}
	return p.name + ": " + strings.Join(parts, " ")
}

func pyDocstring(f *Function, argDocs []string) string {
	desc := cleanDescription(f.Description, MaxDescriptionRunes)
	returns, extras := f.returnDoc()
	if returns == "" && f.output != nil {
		if shape, ann := pyShapeDialect.typeOf(f.output, 0), pyDialect.typeOf(f.output, 0); shape != ann {
			returns = shape
		}
	}
	if desc == "" && len(argDocs) == 0 && returns == "" && len(extras) == 0 {
		return "    ...\n"
	}
	if len(argDocs) == 0 && returns == "" && len(extras) == 0 && !strings.Contains(desc, "\n") {
		return "    \"\"\"" + escapeDocstring(desc) + "\"\"\"\n"
	}
	var sections []string
	if desc != "" {
		sections = append(sections, escapeDocstring(desc))
	}
	if len(argDocs) > 0 {
		sections = append(sections, "Args:\n    "+escapeDocstring(strings.Join(argDocs, "\n    ")))
	}
	if returns != "" {
		sections = append(sections, "Returns:\n    "+escapeDocstring(returns))
	}
	if len(extras) > 0 {
		sections = append(sections, escapeDocstring(strings.Join(extras, "\n")))
	}
	body := strings.Join(sections, "\n\n")
	var b strings.Builder
	b.WriteString("    \"\"\"")
	for i, line := range strings.Split(body, "\n") {
		if i > 0 {
			b.WriteString("\n")
			if line != "" {
				b.WriteString("    ")
			}
		}
		b.WriteString(line)
	}
	b.WriteString("\n    \"\"\"\n")
	return b.String()
}

// escapeDocstring makes text safe inside a """ docstring.
func escapeDocstring(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"""`, `\"\"\"`)
	if strings.HasSuffix(s, `"`) {
		s = s[:len(s)-1] + `\"`
	}
	return s
}

// ---- one-line signatures ---------------------------------------------------------------------

// Signature returns the one-line form shown in search results: the function name, its arguments,
// the return shape when the output schema or a hint declares one, and a short description. Nested
// argument objects are not expanded. The shape is here because a model often writes its script
// straight from a search hit without calling describe, and then guesses the field names.
func (f *Function) Signature(lang Language) string {
	call := f.signatureCall(lang)
	if shape, known := f.knownReturnShape(lang); known {
		call += " -> " + shape
	}
	if summary := summaryOf(f.Description); summary != "" {
		call += " - " + summary
	}
	return call
}

// signatureCall is the function name and its arguments on one line, cut to MaxSignatureRunes.
func (f *Function) signatureCall(lang Language) string {
	props, generic := propsOf(f.input)
	var call string
	if lang == Python {
		call = f.Name + "(" + pyOneLineParams(props, generic) + ")"
	} else {
		call = f.Name + "(" + tsOneLineParams(props, generic) + ")"
	}
	return truncateRunes(call, MaxSignatureRunes)
}

func tsOneLineParams(props []*property, generic bool) string {
	if generic {
		return "{ [key: string]: " + tsUnknown + " }"
	}
	fields := make([]field, len(props))
	for i, p := range props {
		fields[i] = field{name: p.name, typ: tsDialect.typeOf(p.node, MaxInlineDepth-1), optional: !p.required}
	}
	return tsDialect.object(fields)
}

func pyOneLineParams(props []*property, generic bool) string {
	var params []string
	for _, p := range props {
		param := propertyKey(p.name) + ": " + pyDialect.typeOf(p.node, 1)
		if !p.required {
			param += " = ..."
		}
		params = append(params, param)
	}
	if generic {
		params = append(params, "**kwargs")
	}
	return strings.Join(params, ", ")
}

// summaryOf returns the first sentence of a description, on one line and cut to MaxSummaryRunes.
func summaryOf(desc string) string {
	desc = strings.TrimSpace(desc)
	if i := strings.IndexByte(desc, '\n'); i >= 0 {
		desc = desc[:i]
	}
	if i := strings.Index(desc, ". "); i >= 0 {
		desc = desc[:i+1]
	}
	return flatten(desc, MaxSummaryRunes)
}

// ---- comments and text ---------------------------------------------------------------------------

// docText is the lines of a function's doc comment: its description, then what is known about
// the value it returns.
func (f *Function) docText() []string {
	var lines []string
	if desc := cleanDescription(f.Description, MaxDescriptionRunes); desc != "" {
		lines = strings.Split(desc, "\n")
	}
	returns, extras := f.returnDoc()
	if returns != "" {
		lines = append(lines, "Returns: "+returns)
	}
	return append(lines, extras...)
}

// docLines writes lines as a JSDoc-style block comment, or nothing when there are none.
func docLines(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) == 1 {
		return []string{"/** " + escapeCommentEnd(lines[0]) + " */"}
	}
	out := []string{"/**"}
	for _, l := range lines {
		out = append(out, strings.TrimRight(" * "+escapeCommentEnd(l), " "))
	}
	return append(out, " */")
}

// oneLineDoc writes a description as a single-line doc comment.
func oneLineDoc(desc string, maxRunes int) string {
	return "/** " + escapeCommentEnd(flatten(desc, maxRunes)) + " */"
}

// escapeCommentEnd stops text from closing the comment it sits in.
func escapeCommentEnd(s string) string { return strings.ReplaceAll(s, "*/", `*\/`) }

// cleanDescription trims a description, collapses blank-line runs and cuts it to maxRunes runes.
func cleanDescription(desc string, maxRunes int) string {
	lines := strings.Split(strings.TrimSpace(desc), "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			if blank {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	return truncateRunes(strings.Join(out, "\n"), maxRunes)
}

// flatten puts text on one line, collapsing whitespace, and cuts it to maxRunes runes.
func flatten(s string, maxRunes int) string {
	return truncateRunes(strings.Join(strings.Fields(s), " "), maxRunes)
}

// truncateRunes cuts s to at most maxRunes runes, ending with "..." when it cut.
func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	const ellipsis = "..."
	return string([]rune(s)[:maxRunes-len(ellipsis)]) + ellipsis
}
