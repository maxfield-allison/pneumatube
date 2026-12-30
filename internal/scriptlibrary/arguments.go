package scriptlibrary

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// maxProblems and maxListedFields bound the two lists of an argument error, so that a long
	// list of problems never pushes the accepted fields out of the message.
	maxProblems     = 6
	maxListedFields = 16
	// maxProblemRunes bounds one problem, which quotes names and schema values.
	maxProblemRunes    = 120
	maxFieldNameRunes  = 40
	maxArgumentMessage = 1200
	// maxShapeDepth and maxShapeFields bound the shape shown for a nested field.
	maxShapeDepth  = 2
	maxShapeFields = 8
	// anyKey stands in a path for a key the schema does not name, which may be data.
	anyKey = "*"
	// typeObject is JSON Schema's name for an object.
	typeObject = "object"
)

// argumentError says what is wrong with arguments that the schema refused. It is derived from the
// schema and the shape of the arguments, never from the validator's error text, and it repeats no
// argument value: only field names and what the schema itself says.
func argumentError(schema *jsonschema.Schema, arguments json.RawMessage) error {
	var problems []string
	var value any
	object := map[string]any{}
	switch err := json.Unmarshal(arguments, &value); {
	case err != nil:
		problems = []string{"arguments must be a JSON object"}
	default:
		var ok bool
		if object, ok = value.(map[string]any); !ok {
			problems = []string{"arguments must be a JSON object, got " + jsonKind(value)}
			object = map[string]any{}
		}
	}
	// Without a usable object, this still lists the required fields as missing.
	problems = append(problems, diagnose(schema, object, "")...)
	if len(problems) == 0 {
		// The broken rule is one that diagnose does not read, such as "not" or "dependentRequired".
		problems = []string{"they break a rule of the schema"}
	}
	message := "arguments do not match the saved script input schema: " +
		joinBounded(problems, maxProblems, "; ") + ". " + acceptedFields(schema)
	return errors.New(cutBytes(message, maxArgumentMessage))
}

// diagnose lists how value breaks schema, for the keywords a script's input schema commonly uses.
// It reports nothing for a keyword it does not read.
func diagnose(schema *jsonschema.Schema, value any, path string) []string {
	// A referenced schema is not followed.
	if schema == nil || schema.Ref != "" || schema.DynamicRef != "" {
		return nil
	}
	if want := wantedTypes(schema); len(want) > 0 && !matchesType(want, value) {
		return []string{expected(path, strings.Join(want, " or ")+", got "+jsonKind(value))}
	}
	var problems []string
	if schema.Const != nil && !reflect.DeepEqual(*schema.Const, value) {
		problems = append(problems, expected(path, literal(*schema.Const)))
	}
	if schema.Enum != nil && !slices.ContainsFunc(schema.Enum, func(e any) bool { return reflect.DeepEqual(e, value) }) {
		options := make([]string, len(schema.Enum))
		for i, option := range schema.Enum {
			options[i] = literal(option)
		}
		problems = append(problems, expected(path, "one of "+strings.Join(options, ", ")))
	}
	switch typed := value.(type) {
	case float64:
		problems = append(problems, diagnoseNumber(schema, typed, path)...)
	case string:
		problems = append(problems, diagnoseString(schema, typed, path)...)
	case []any:
		problems = append(problems, diagnoseArray(schema, typed, path)...)
	case map[string]any:
		problems = append(problems, diagnoseObject(schema, typed, path)...)
	}
	for _, part := range schema.AllOf {
		problems = append(problems, diagnose(part, value, path)...)
	}
	problems = append(problems, diagnoseChoice(schema.AnyOf, value, path)...)
	return append(problems, diagnoseChoice(schema.OneOf, value, path)...)
}

// diagnoseChoice reports an anyOf or oneOf only when every form has a problem it can name.
func diagnoseChoice(forms []*jsonschema.Schema, value any, path string) []string {
	var types, first []string
	for _, form := range forms {
		problems := diagnose(form, value, path)
		if len(problems) == 0 {
			return nil
		}
		types = append(types, wantedTypes(form)...)
		first = append(first, problems[0])
	}
	switch {
	case len(forms) == 0:
		return nil
	case len(types) >= len(forms) && !matchesType(types, value):
		return []string{expected(path, strings.Join(types, " or ")+", got "+jsonKind(value))}
	}
	return []string{"no allowed form matches (" + strings.Join(first, " | ") + ")"}
}

func diagnoseNumber(schema *jsonschema.Schema, n float64, path string) []string {
	var problems []string
	bound := func(limit *float64, broken func(float64) bool, words string) {
		if limit != nil && broken(*limit) {
			problems = append(problems, expected(path, words+" "+strconv.FormatFloat(*limit, 'g', -1, 64)))
		}
	}
	bound(schema.Minimum, func(l float64) bool { return n < l }, "at least")
	bound(schema.Maximum, func(l float64) bool { return n > l }, "at most")
	bound(schema.ExclusiveMinimum, func(l float64) bool { return n <= l }, "more than")
	bound(schema.ExclusiveMaximum, func(l float64) bool { return n >= l }, "less than")
	bound(schema.MultipleOf, func(l float64) bool { return math.Mod(n, l) != 0 }, "a multiple of")
	return problems
}

func diagnoseString(schema *jsonschema.Schema, s string, path string) []string {
	var problems []string
	n := utf8.RuneCountInString(s)
	if m := schema.MinLength; m != nil && n < *m {
		problems = append(problems, expected(path, fmt.Sprintf("at least %d characters", *m)))
	}
	if m := schema.MaxLength; m != nil && n > *m {
		problems = append(problems, expected(path, fmt.Sprintf("at most %d characters", *m)))
	}
	if schema.Pattern == "" {
		return problems
	}
	// Loading the schema compiled the pattern already, so it compiles here.
	if pattern, err := regexp.Compile(schema.Pattern); err == nil && !pattern.MatchString(s) {
		problems = append(problems, expected(path, `a string matching "`+clean(schema.Pattern, maxProblemRunes)+`"`))
	}
	return problems
}

func diagnoseArray(schema *jsonschema.Schema, items []any, path string) []string {
	var problems []string
	if m := schema.MinItems; m != nil && len(items) < *m {
		problems = append(problems, expected(path, fmt.Sprintf("at least %d items, got %d", *m, len(items))))
	}
	if m := schema.MaxItems; m != nil && len(items) > *m {
		problems = append(problems, expected(path, fmt.Sprintf("at most %d items, got %d", *m, len(items))))
	}
	// Tuple forms (prefixItems, or draft-07 items arrays) are not read.
	if schema.Items == nil || len(schema.PrefixItems) > 0 {
		return problems
	}
	for i, item := range items {
		problems = append(problems, diagnose(schema.Items, item, fmt.Sprintf("%s[%d]", path, i))...)
		if len(problems) > maxProblems {
			break
		}
	}
	return problems
}

// diagnoseObject lists missing fields first, then unexpected ones, then what is wrong inside.
func diagnoseObject(schema *jsonschema.Schema, object map[string]any, path string) []string {
	var problems []string
	for _, name := range schema.Required {
		if _, ok := object[name]; !ok {
			problems = append(problems, "missing required field "+quotePath(join(path, name)))
		}
	}
	var unexpected, inside []string
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if property, ok := schema.Properties[key]; ok {
			inside = append(inside, diagnose(property, object[key], join(path, key))...)
			continue
		}
		switch {
		case matchesPatternProperty(schema, key):
		case isFalse(schema.AdditionalProperties):
			unexpected = append(unexpected, "unexpected field "+quotePath(join(path, clean(key, maxFieldNameRunes))))
		case len(inside) <= maxProblems:
			inside = append(inside, diagnose(schema.AdditionalProperties, object[key], join(path, anyKey))...)
		}
	}
	// Bounded here, so that many unexpected names cannot hide what is wrong with the known ones.
	if extra := len(unexpected) - maxProblems/2; extra > 0 {
		unexpected = append(unexpected[:maxProblems/2], fmt.Sprintf("%d more unexpected fields", extra))
	}
	return append(append(problems, unexpected...), inside...)
}

func matchesPatternProperty(schema *jsonschema.Schema, key string) bool {
	for expression := range schema.PatternProperties {
		if pattern, err := regexp.Compile(expression); err == nil && pattern.MatchString(key) {
			return true
		}
	}
	return false
}

// isFalse reports whether schema is the schema "false", which the library reads as {"not":{}}.
func isFalse(schema *jsonschema.Schema) bool {
	return schema != nil && schema.Not != nil && reflect.ValueOf(*schema.Not).IsZero()
}

// fieldNames returns the fields schema names, the required ones first.
func fieldNames(schema *jsonschema.Schema) []string {
	var optional []string
	for name := range schema.Properties {
		if !slices.Contains(schema.Required, name) {
			optional = append(optional, name)
		}
	}
	slices.Sort(optional)
	return append(slices.Clone(schema.Required), optional...)
}

// shape describes what a field takes, including the fields inside an object or an array's items,
// which a caller cannot otherwise learn from the error. It is empty when the schema gives no type.
func shape(schema *jsonschema.Schema, depth int) string {
	if schema == nil {
		return ""
	}
	types := strings.Join(wantedTypes(schema), " or ")
	switch {
	case depth >= maxShapeDepth:
		return types
	case types == "array":
		if item := shape(schema.Items, depth+1); item != "" {
			return "array of " + item
		}
	case types == typeObject && len(schema.Properties) > 0:
		names := fieldNames(schema)
		for i, name := range names {
			label := clean(name, maxFieldNameRunes)
			if !slices.Contains(schema.Required, name) {
				label += "?"
			}
			if inner := shape(schema.Properties[name], depth+1); inner != "" {
				label += ": " + inner
			}
			names[i] = label
		}
		return "{" + joinBounded(names, maxShapeFields, ", ") + "}"
	}
	return types
}

// acceptedFields lists the top-level fields of schema, the required ones first and marked.
func acceptedFields(schema *jsonschema.Schema) string {
	names := fieldNames(schema)
	if len(names) == 0 {
		if isFalse(schema.AdditionalProperties) {
			return "Accepted fields: none; supply {}"
		}
		return "The schema names no fields"
	}
	for i, name := range names {
		var notes []string
		if slices.Contains(schema.Required, name) {
			notes = append(notes, "required")
		}
		if takes := shape(schema.Properties[name], 0); takes != "" {
			notes = append(notes, takes)
		}
		names[i] = quotePath(name)
		if len(notes) > 0 {
			names[i] += " (" + strings.Join(notes, ", ") + ")"
		}
	}
	return "Accepted fields: " + joinBounded(names, maxListedFields, ", ")
}

func joinBounded(items []string, limit int, separator string) string {
	if len(items) <= limit {
		return strings.Join(items, separator)
	}
	return strings.Join(items[:limit], separator) + fmt.Sprintf("%sand %d more", separator, len(items)-limit)
}

func wantedTypes(schema *jsonschema.Schema) []string {
	if schema.Type != "" {
		return []string{schema.Type}
	}
	return schema.Types
}

func matchesType(want []string, value any) bool {
	got := jsonKind(value)
	return slices.Contains(want, got) || (got == "integer" && slices.Contains(want, "number"))
}

// jsonKind names the JSON type of a decoded value, as JSON Schema does.
func jsonKind(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if typed == math.Trunc(typed) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	default:
		return typeObject
	}
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// expected words one problem at path, which is empty for the arguments object itself.
func expected(path, what string) string {
	if path == "" {
		return cutRunes("arguments: expected "+what, maxProblemRunes)
	}
	return cutRunes(quotePath(path)+": expected "+what, maxProblemRunes)
}

// literal writes a value the schema holds, never one from the arguments.
func literal(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "a fixed value"
	}
	return clean(string(encoded), maxFieldNameRunes)
}

func quotePath(path string) string { return `"` + clean(path, maxProblemRunes/2) + `"` }

// clean makes a name safe to repeat: unprintable runes, which include line breaks, terminal
// escapes and direction overrides, become "?", and a long name is cut.
func clean(s string, limit int) string {
	return cutRunes(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s), limit)
}

func cutRunes(s string, limit int) string {
	count := 0
	for i := range s {
		if count == limit {
			return s[:i] + "..."
		}
		count++
	}
	return s
}

func cutBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit - len("...")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}
