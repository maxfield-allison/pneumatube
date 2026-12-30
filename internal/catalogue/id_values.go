package catalogue

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

const (
	maxIDPayloadBytes = 128 << 10
	maxTrackedIDs     = 32
	maxIDLiteralBytes = 80
)

// IDValue is a scalar from a declared typed ID property. Literal is JSON-encoded.
type IDValue struct {
	Field   string
	Literal string
	kind    jsonTypes
}

// ResultIDs reads typed IDs from the function's declared result.
func (f *Function) ResultIDs(data json.RawMessage) []IDValue {
	return declaredIDs(f.sourceOutput(), data, 0)
}

func declaredIDs(shape *node, data json.RawMessage, depth int) []IDValue {
	if shape == nil || len(data) == 0 || len(data) > maxIDPayloadBytes {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	var ids []IDValue
	collectDeclaredIDs(shape, value, depth, &ids)
	return ids
}

func collectDeclaredIDs(shape *node, value any, depth int, ids *[]IDValue) {
	if shape == nil || shape.any || depth >= maxReturnedFieldDepth || len(*ids) >= maxTrackedIDs {
		return
	}
	switch object := value.(type) {
	case map[string]any:
		for _, p := range shape.props {
			field := object[p.rawName]
			if strings.HasSuffix(p.rawName, idSuffix) {
				if id, ok := scalarID(p, field); ok && !slices.Contains(*ids, id) {
					*ids = append(*ids, id)
				}
			}
			collectDeclaredIDs(p.node, field, depth+1, ids)
			if len(*ids) >= maxTrackedIDs {
				break
			}
		}
	case []any:
		for _, item := range object {
			collectDeclaredIDs(shape.items, item, depth+1, ids)
			if len(*ids) >= maxTrackedIDs {
				break
			}
		}
	}
	for _, branch := range shape.union {
		collectDeclaredIDs(branch, value, depth, ids)
	}
}

func scalarID(p *property, value any) (IDValue, bool) {
	var literal string
	var kind jsonTypes
	switch id := value.(type) {
	case string:
		if id == "" || len(id) > maxIDLiteralBytes {
			return IDValue{}, false
		}
		literal, kind = jsonString(id), jsonStringType
	case json.Number:
		literal = id.String()
		kind = jsonInteger
		if strings.ContainsAny(literal, ".eE") {
			kind = jsonFraction
		}
	default:
		return IDValue{}, false
	}
	if len(literal) > maxIDLiteralBytes || declaredTypes(p.node)&kind == 0 {
		return IDValue{}, false
	}
	return IDValue{Field: p.rawName, Literal: literal, kind: kind}, true
}

// FindIDLookup finds the first read lookup in name order with one required argument of
// this exact ID name and JSON type. Exclude contains calls the script already made.
func (c *Catalogue) FindIDLookup(id IDValue, lang Language, exclude map[string]bool) (string, Function) {
	for _, candidate := range c.functions {
		if candidate.Class != ClassRead || exclude[candidate.Name] {
			continue
		}
		props, _ := propsOf(candidate.input)
		if len(props) == 0 || !props[0].required || props[0].rawName != id.Field ||
			declaredTypes(props[0].node)&id.kind == 0 || (len(props) > 1 && props[1].required) {
			continue
		}
		return lookupCall(idTaker{name: candidate.Name, param: id.Field}, lang), candidate
	}
	return "", Function{}
}

// IDsInResult selects declared IDs occurring as complete scalar values in the
// returned JSON. A value observed under several ID types cannot establish a type.
func IDsInResult(data json.RawMessage, observed []IDValue) []IDValue {
	if len(observed) == 0 || len(data) > maxIDPayloadBytes {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	seen := make(map[string]IDValue, len(observed))
	ambiguous := make(map[string]bool)
	for _, id := range observed {
		if earlier, exists := seen[id.Literal]; exists && earlier.Field != id.Field {
			ambiguous[id.Literal] = true
		}
		seen[id.Literal] = id
	}
	present := make(map[string]bool)
	markResultIDs(value, seen, present, 0)
	var ids []IDValue
	for _, id := range observed {
		if present[id.Literal] && !ambiguous[id.Literal] {
			ids = append(ids, id)
			delete(present, id.Literal)
		}
	}
	return ids
}

func markResultIDs(value any, observed map[string]IDValue, present map[string]bool, depth int) {
	if depth > maxSchemaDepth {
		return
	}
	switch typed := value.(type) {
	case string:
		if len(typed) <= maxIDLiteralBytes {
			markIDLiteral(jsonString(typed), observed, present)
		}
	case json.Number:
		markIDLiteral(typed.String(), observed, present)
	case map[string]any:
		for _, field := range typed {
			markResultIDs(field, observed, present, depth+1)
		}
	case []any:
		for _, item := range typed {
			markResultIDs(item, observed, present, depth+1)
		}
	}
}

func markIDLiteral(literal string, observed map[string]IDValue, present map[string]bool) {
	if _, ok := observed[literal]; ok {
		present[literal] = true
	}
}

// LookupResultFields gives up to three declared top-level fields for a lookup hint.
func (f *Function) LookupResultFields() []string {
	const maxLookupResultFields = 3
	props, _ := propsOf(f.sourceOutput())
	var fields []string
	for _, p := range props {
		if p.rawName == "id" {
			continue
		}
		fields = append(fields, propertyKey(p.name))
		if len(fields) == maxLookupResultFields {
			break
		}
	}
	return fields
}
