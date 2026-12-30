package catalogue

import (
	"strconv"
	"strings"
	"text/scanner"
)

// sourceOutput uses the upstream schema when present. The textual hint fallback accepts only
// explicit, typed object shapes such as "{ nodes: { node_id: string }[] }".
func (f *Function) sourceOutput() *node {
	if f.output != nil {
		return f.output
	}
	if f.Hint == nil || f.Hint.Kind == KindText {
		return nil
	}
	var p shapeParser
	p.Init(strings.NewReader(f.Hint.Returns))
	p.Mode = scanner.ScanIdents | scanner.ScanStrings
	p.Error = func(*scanner.Scanner, string) {}
	p.next()
	shape := p.shape(0)
	if p.token != scanner.EOF || p.ErrorCount != 0 {
		return nil
	}
	return shape
}

type shapeParser struct {
	scanner.Scanner
	token rune
}

func (p *shapeParser) next() { p.token = p.Scan() }

func (p *shapeParser) take(token rune) bool {
	if p.token != token {
		return false
	}
	p.next()
	return true
}

func (p *shapeParser) shape(depth int) *node {
	if depth > maxSchemaDepth {
		return nil
	}
	var shape *node
	switch p.token {
	case '{':
		shape = p.object(depth)
	case scanner.Ident:
		kind := p.TokenText()
		p.next()
		if sourceJSONType(kind) != 0 {
			shape = &node{types: []string{kind}}
		}
	}
	for nesting := depth; shape != nil && p.take('['); nesting++ {
		if nesting >= maxSchemaDepth || !p.take(']') {
			return nil
		}
		shape = &node{types: []string{typeArray}, items: shape}
	}
	return shape
}

func (p *shapeParser) object(depth int) *node {
	p.next()
	out := &node{types: []string{typeObject}, hasProps: true}
	seen := make(map[string]bool)
	for p.token != '}' {
		name, ok := p.fieldName()
		if !ok || seen[name] {
			return nil
		}
		seen[name] = true
		optional := p.take('?')
		if !p.take(':') {
			return nil
		}
		value := p.shape(depth + 1)
		if value == nil {
			return nil
		}
		out.props = append(out.props, &property{name: cleanName(name), rawName: name, required: !optional, node: value})
		if p.token != '}' && !p.take(',') {
			return nil
		}
	}
	p.next()
	return out
}

func (p *shapeParser) fieldName() (string, bool) {
	name := p.TokenText()
	switch p.token {
	case scanner.Ident:
		p.next()
		return name, true
	case scanner.String:
		p.next()
		value, err := strconv.Unquote(name)
		return value, err == nil
	default:
		return "", false
	}
}
