package catalogue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// ObservedHints accumulates types from successful tool calls without retaining
// arguments, values or object keys. Its zero value is ready to use.
type ObservedHints struct {
	functions map[string]*observedShape
}

type observedShape struct {
	roots   typeSet
	members typeSet
}

type typeSet map[string]bool

// Observe adds one JSON tool result to the proposal.
func (h *ObservedHints) Observe(function string, result json.RawMessage) error {
	if err := runner.ValidateFunctionName(function); err != nil {
		return err
	}
	if !json.Valid(result) {
		return fmt.Errorf("tool result is not JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(result))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return err
	}
	shape := h.functions[function]
	if shape == nil {
		if len(h.functions) >= MaxHintEntries {
			return fmt.Errorf("more than %d functions have observed results", MaxHintEntries)
		}
		if h.functions == nil {
			h.functions = make(map[string]*observedShape)
		}
		shape = &observedShape{roots: make(typeSet), members: make(typeSet)}
		h.functions[function] = shape
	}
	shape.roots[typeOf(value)] = true
	switch collection := value.(type) {
	case []any:
		for _, member := range collection {
			shape.members[typeOf(member)] = true
		}
	case map[string]any:
		for _, member := range collection {
			shape.members[typeOf(member)] = true
		}
	}
	return nil
}

func typeOf(value any) string {
	switch v := value.(type) {
	case nil:
		return typeNull
	case bool:
		return typeBoolean
	case json.Number:
		if !strings.ContainsAny(string(v), ".eE") {
			return typeInteger
		}
		return typeNumber
	case string:
		return typeString
	case []any:
		return typeArray
	case map[string]any:
		return typeObject
	default:
		return "unknown"
	}
}

func (t typeSet) describe() []string {
	names := make([]string, 0, len(t))
	for name := range t {
		if name != typeInteger || !t[typeNumber] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (s *observedShape) hint() *hintYAML {
	roots := s.roots.describe()
	hint := &hintYAML{Returns: strings.Join(roots, " | ")}
	if len(roots) != 1 {
		return hint
	}
	memberTypes := strings.Join(s.members.describe(), " | ")
	switch roots[0] {
	case typeString:
		hint.Kind = KindText
	case typeObject:
		hint.Kind = KindObject
		if memberTypes != "" {
			hint.Returns += " with values of type " + memberTypes
		}
	case typeArray:
		if memberTypes != "" {
			hint.Returns += "<" + memberTypes + ">"
		}
	}
	return hint
}

// Proposal returns hints_file-compatible YAML from complete observations.
func (h *ObservedHints) Proposal() ([]byte, error) {
	if len(h.functions) == 0 {
		return nil, fmt.Errorf("recordings contain no successful tool results")
	}
	file := hintsFile{Functions: make(map[string]*hintYAML, len(h.functions))}
	for function, shape := range h.functions {
		file.Functions[function] = shape.hint()
	}
	data, err := yaml.Marshal(file)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxHintsBytes {
		return nil, fmt.Errorf("proposal exceeds %d bytes", MaxHintsBytes)
	}
	return data, nil
}
