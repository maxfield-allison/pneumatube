package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"index/suffixarray"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Bounds on a report, so that a large result yields a report a person can read.
const (
	// maxFindings bounds each list of values the report names. The counts stay exact.
	maxFindings = 50
	// maxFindingRunes bounds one named value.
	maxFindingRunes = 120
	// maxFindingPathBytes bounds the path of one finding, which a deeply nested result or a long
	// key could otherwise make as long as the result itself.
	maxFindingPathBytes = 240
	// minSubstringBytes is the shortest string looked for inside a longer upstream string. A
	// shorter one, such as "a" or "ok", is found in almost any text and would count as copied
	// without meaning anything, so it must equal a whole upstream value instead.
	minSubstringBytes = 3
	// Short audits can search the corpus in place without allocating an index.
	directSubstringSearches = 128
	// maxNestedJSONDepth bounds how many times a string that holds JSON is opened. Upstreams
	// often return a JSON document as text; a document inside that is rare.
	maxNestedJSONDepth = 2
)

// How a value in the result relates to the values the calls returned.
const (
	// classCopied: the value matches an upstream value, or text inside one.
	classCopied = "copied"
	// classComposed: every part of the string, split at separators, is copied.
	classComposed = "composed"
	// classDerived: neither the value nor all of its parts match the recording.
	classDerived = "derived"
)

// Report is the version 1 audit of one script's result against its recorded calls.
type Report struct {
	Version      int             `json:"version"`
	Language     runner.Language `json:"language"`
	SourceSHA256 string          `json:"source_sha256"`
	// Calls and UpstreamBytes describe the recording; ResultBytes is the returned value.
	Calls         int `json:"calls"`
	FailedCalls   int `json:"failed_calls"`
	UpstreamBytes int `json:"upstream_bytes"`
	ResultBytes   int `json:"result_bytes"`
	// ResultTruncated says the value was cut at its size limit, so the audit read only its
	// first bytes as one string.
	ResultTruncated bool   `json:"result_truncated"`
	Values          Values `json:"values"`
	// Placeholders counts placeholder text in the whole result, by kind.
	Placeholders []PlaceholderCount `json:"placeholders"`
	// PlaceholderValues and Derived name values for review, in the order the result holds
	// them, each list cut at 50. The omitted counts say how many more there are.
	PlaceholderValues        []Finding `json:"placeholder_values"`
	PlaceholderValuesOmitted int       `json:"placeholder_values_omitted"`
	Derived                  []Finding `json:"derived"`
	DerivedOmitted           int       `json:"derived_omitted"`
}

// Values counts the strings and numbers of the result by how they match the recording. Booleans, nulls,
// empty strings and object keys are not counted.
type Values struct {
	Total    int `json:"total"`
	Copied   int `json:"copied"`
	Composed int `json:"composed"`
	Derived  int `json:"derived"`
	// WithPlaceholder counts strings that hold placeholder text, whatever their class.
	WithPlaceholder int `json:"with_placeholder"`
}

// Finding is one value of the result and where it sits, as a path such as $.items[3].owner.
type Finding struct {
	Path  string `json:"path"`
	Value string `json:"value"`
}

// New audits result, the value a script returned, against the trace of the calls it made.
// truncated says the runner cut the value. The result must be the script's own JSON value.
func New(trace *recording.Trace, result json.RawMessage, truncated bool) (*Report, error) {
	report := &Report{
		Version: 1, Language: trace.Language, SourceSHA256: trace.SourceSHA256,
		Calls: len(trace.Calls), ResultBytes: len(result), ResultTruncated: truncated,
		Placeholders: Placeholders(trace.Language, result),
		// Empty lists encode as [], so a consumer can read their length without a null check.
		PlaceholderValues: []Finding{}, Derived: []Finding{},
	}
	if report.Placeholders == nil {
		report.Placeholders = []PlaceholderCount{}
	}
	source := newUpstream()
	for _, call := range trace.Calls {
		if call.Error != nil {
			report.FailedCalls++
			continue
		}
		report.UpstreamBytes += len(call.Result)
		if err := source.add(call.Result); err != nil {
			return nil, fmt.Errorf("a recorded result is not valid JSON: %w", err)
		}
	}
	value, err := decode(result)
	if err != nil {
		return nil, fmt.Errorf("the script's result is not valid JSON: %w", err)
	}
	walk(value, "$", func(path, text string, isString bool) {
		if text == "" {
			return
		}
		report.Values.Total++
		class := source.classify(text, isString)
		switch class {
		case classCopied:
			report.Values.Copied++
		case classComposed:
			report.Values.Composed++
		default:
			report.Values.Derived++
			report.Derived, report.DerivedOmitted = appendFinding(report.Derived, report.DerivedOmitted, path, text)
		}
		if isString && hasPlaceholder(trace.Language, text) {
			report.Values.WithPlaceholder++
			report.PlaceholderValues, report.PlaceholderValuesOmitted = appendFinding(report.PlaceholderValues, report.PlaceholderValuesOmitted, path, text)
		}
	})
	return report, nil
}

func appendFinding(list []Finding, omitted int, path, value string) ([]Finding, int) {
	if len(list) == maxFindings {
		return list, omitted + 1
	}
	return append(list, Finding{Path: cutPath(path), Value: cut(value, maxFindingRunes)}), omitted
}

// cutPath keeps the first maxFindingPathBytes bytes of path, ending on a rune boundary, and marks
// the cut the way cut does.
func cutPath(path string) string {
	if len(path) <= maxFindingPathBytes {
		return path
	}
	end := maxFindingPathBytes
	for end > 0 && !utf8.RuneStart(path[end]) {
		end--
	}
	return path[:end] + "...[cut]"
}

// cut keeps the first n runes of s and marks the cut.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n]) + "...[cut]"
}

// upstream indexes every string and number the calls returned.
type upstream struct {
	strings map[string]bool
	numbers map[string]bool
	// corpus holds each distinct string once, for looking a value up inside longer text.
	corpus       []string
	textSearches int
	textIndex    *suffixarray.Index
}

func newUpstream() *upstream {
	return &upstream{strings: map[string]bool{}, numbers: map[string]bool{}}
}

// add indexes one call result.
func (u *upstream) add(raw json.RawMessage) error {
	value, err := decode(raw)
	if err != nil {
		return err
	}
	u.index(value, 0)
	return nil
}

func (u *upstream) index(value any, depth int) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			// A script often returns names an upstream gave as object keys.
			u.addString(key, depth)
			u.index(child, depth)
		}
	case []any:
		for _, child := range v {
			u.index(child, depth)
		}
	case string:
		u.addString(v, depth)
	case json.Number:
		u.numbers[v.String()] = true
	}
}

func (u *upstream) addString(s string, depth int) {
	if s == "" || u.strings[s] {
		return
	}
	u.strings[s] = true
	u.corpus = append(u.corpus, s)
	// A JSON document returned as text is opened, so that its values are found as values and
	// its numbers as numbers.
	if depth < maxNestedJSONDepth && len(s) > 1 && (s[0] == '{' || s[0] == '[') {
		if nested, err := decode(json.RawMessage(s)); err == nil {
			u.index(nested, depth+1)
		}
	}
}

// classify reports how a result value matches the recorded values.
func (u *upstream) classify(text string, isString bool) string {
	if u.found(text, isString) {
		return classCopied
	}
	if !isString {
		return classDerived
	}
	parts := strings.FieldsFunc(text, isSeparator)
	if len(parts) < 2 {
		return classDerived
	}
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" && !u.found(part, true) {
			return classDerived
		}
	}
	return classComposed
}

// isSeparator is true for the characters a script joins values with: name=value, a, b, a|b and
// lines. A space is not one, or any sentence built from upstream words would count as composed.
func isSeparator(r rune) bool {
	switch r {
	case '=', ':', ',', ';', '|', '\t', '\n', '\r':
		return true
	}
	return false
}

// found reports whether text is an upstream value or sits inside one.
func (u *upstream) found(text string, isString bool) bool {
	trimmed := strings.TrimSpace(text)
	if u.strings[text] || u.strings[trimmed] || u.numbers[trimmed] {
		return true
	}
	if len(trimmed) < minSubstringBytes {
		return false
	}
	// A number an upstream wrote inside text, such as "(ID: 104)", still came from it.
	_, err := strconv.ParseFloat(trimmed, 64)
	if !isString || err == nil {
		return u.containsNumber(trimmed)
	}
	return u.containsText(trimmed)
}

// containsText indexes the corpus once enough exact value lookups have needed substring
// checks. JSON decoding produces valid UTF-8, so 0xff can separate values without
// becoming part of any match.
func (u *upstream) containsText(text string) bool {
	if u.textSearches < directSubstringSearches {
		u.textSearches++
		return slices.ContainsFunc(u.corpus, func(value string) bool { return strings.Contains(value, text) })
	}
	if u.textIndex == nil {
		var size int
		for _, s := range u.corpus {
			size += len(s) + 1
		}
		data := make([]byte, 0, size)
		for _, s := range u.corpus {
			data = append(data, s...)
			data = append(data, 0xff)
		}
		u.textIndex = suffixarray.New(data)
	}
	return len(u.textIndex.Lookup([]byte(text), 1)) == 1
}

// containsNumber requires that no digit, sign or decimal point touches the match.
// Scan in place so a common number does not require allocating every possible match.
func (u *upstream) containsNumber(text string) bool {
	for _, s := range u.corpus {
		if len(s) < len(text) {
			continue
		}
		for rest, offset := s, 0; ; {
			i := strings.Index(rest, text)
			if i < 0 {
				break
			}
			start, end := offset+i, offset+i+len(text)
			if (start == 0 || !isNumberByte(s[start-1])) && (end == len(s) || !isNumberByte(s[end])) {
				return true
			}
			rest, offset = s[start+1:], start+1
		}
	}
	return false
}

func isNumberByte(b byte) bool { return b >= '0' && b <= '9' || b == '.' || b == '-' }

// decode reads one JSON value, keeping each number as it was written.
func decode(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return value, nil
}

// walk visits every string and number of value in a stable order: array order, and object keys
// sorted.
func walk(value any, path string, visit func(path, text string, isString bool)) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			walk(v[key], path+"."+key, visit)
		}
	case []any:
		for i, child := range v {
			walk(child, path+"["+strconv.Itoa(i)+"]", visit)
		}
	case string:
		visit(path, v, true)
	case json.Number:
		visit(path, v.String(), false)
	}
}
