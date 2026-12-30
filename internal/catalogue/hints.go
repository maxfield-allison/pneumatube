package catalogue

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits on the text of one hint, in runes. A hint longer than its limit is refused when the file
// is read, so that an operator sees the problem instead of a silently cut sentence, and so that a
// hint cannot make a stub grow without bound.
const (
	// MaxHintReturnsRunes bounds the one-line return shape.
	MaxHintReturnsRunes = 160
	// MaxHintExampleRunes bounds the example value.
	MaxHintExampleRunes = 160
	// MaxHintNoteRunes bounds the note.
	MaxHintNoteRunes = 200
	// MaxHintEntries bounds how many entries a hint file may hold.
	MaxHintEntries = 2000
	// MaxHintsBytes bounds one hint file.
	MaxHintsBytes = 256 << 10
)

// HintKind says what a function without an output schema returns, as far as the operator knows.
type HintKind string

// The kinds a hint may name.
const (
	// KindText: the function returns plain text, which a script receives as a string.
	KindText HintKind = "text"
	// KindJSON: the function returns JSON text that a script receives already parsed.
	KindJSON HintKind = "json"
	// KindObject: the function returns an object.
	KindObject HintKind = "object"
)

// Hint is what an operator knows about the value a function returns, written for a model that
// cannot see the upstream's own documentation.
type Hint struct {
	// Returns is a one-line description of the shape, such as "text: one VM per line, id then name".
	Returns string
	// Kind is optional. KindText also makes the stub's return type a string.
	Kind HintKind
	// Example is an optional short example of the returned value.
	Example string
	// Note is an optional one-line warning or tip.
	Note string
}

// hintEntry is a Hint with the function name or pattern it applies to.
type hintEntry struct {
	pattern string
	hint    Hint
	// literals counts the characters of pattern that are not glob syntax; it ranks how specific
	// the pattern is.
	literals int
}

// Hints is a set of return-shape hints, keyed by function name or glob pattern. The zero value
// and a nil *Hints hold no hints.
type Hints struct {
	// entries is ordered most specific first, so the first match is the one that applies.
	entries []hintEntry
}

// hintsFile is the YAML document: a single "functions" mapping.
type hintsFile struct {
	Functions map[string]*hintYAML `yaml:"functions"`
}

type hintYAML struct {
	Returns string   `yaml:"returns"`
	Kind    HintKind `yaml:"kind,omitempty"`
	Example string   `yaml:"example,omitempty"`
	Note    string   `yaml:"note,omitempty"`
}

// ParseHints reads a hint file. Keys are function names, or glob patterns in the same syntax as
// the policy lists ("*" any run of characters, "?" one character, "[a-c]" a class). The decoding
// is strict, so a misspelled key is an error. The error lists every problem, each naming the entry.
func ParseHints(data []byte) (*Hints, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("the file is empty; it needs a \"functions:\" mapping")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var doc hintsFile
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("the file is not valid: %w", err)
	}
	if len(doc.Functions) == 0 {
		return nil, errors.New("the file has no entries under \"functions:\"")
	}
	if len(doc.Functions) > MaxHintEntries {
		return nil, fmt.Errorf("the file has %d entries; the most is %d", len(doc.Functions), MaxHintEntries)
	}
	patterns := make([]string, 0, len(doc.Functions))
	for p := range doc.Functions {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)

	var problems []error
	h := &Hints{}
	for _, p := range patterns {
		hint, err := checkHint(p, doc.Functions[p])
		if err != nil {
			problems = append(problems, fmt.Errorf("functions.%q: %w", p, err))
			continue
		}
		h.entries = append(h.entries, hintEntry{pattern: p, hint: hint, literals: literalCount(p)})
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	// Exact names beat patterns; among patterns the one with more literal characters beats the
	// other; the pattern text breaks the tie. The order never depends on the file's layout.
	sort.SliceStable(h.entries, func(i, j int) bool {
		a, b := h.entries[i], h.entries[j]
		if aExact, bExact := isExactName(a.pattern), isExactName(b.pattern); aExact != bExact {
			return aExact
		}
		if a.literals != b.literals {
			return a.literals > b.literals
		}
		return a.pattern < b.pattern
	})
	return h, nil
}

// checkHint validates one entry and returns it with its text trimmed.
func checkHint(pattern string, raw *hintYAML) (Hint, error) {
	if raw == nil {
		return Hint{}, errors.New("the entry is empty; give it at least \"returns\"")
	}
	if pattern == "" || strings.ContainsFunc(pattern, isSpaceOrControl) {
		return Hint{}, errors.New("the key must be a function name or pattern with no spaces")
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return Hint{}, errors.New("the key is not a valid pattern")
	}
	hint := Hint{
		Returns: strings.TrimSpace(raw.Returns), Kind: HintKind(strings.TrimSpace(string(raw.Kind))),
		Example: strings.TrimSpace(raw.Example), Note: strings.TrimSpace(raw.Note),
	}
	var problems []error
	switch hint.Kind {
	case "", KindText, KindJSON, KindObject:
	default:
		problems = append(problems, fmt.Errorf("kind %q must be text, json or object", hint.Kind))
	}
	for _, field := range []struct {
		key  string
		text string
		max  int
	}{{"returns", hint.Returns, MaxHintReturnsRunes}, {"example", hint.Example, MaxHintExampleRunes}, {"note", hint.Note, MaxHintNoteRunes}} {
		if err := checkHintText(field.key, field.text, field.max); err != nil {
			problems = append(problems, err)
		}
	}
	switch {
	case hint.Kind != "" && hint.Returns == "":
		problems = append(problems, errors.New("kind needs a \"returns\" line to go with it"))
	case hint.Returns == "" && hint.Example == "" && hint.Note == "":
		problems = append(problems, errors.New("the entry is empty; give it at least \"returns\""))
	}
	return hint, errors.Join(problems...)
}

// checkHintText requires one line of at most max runes with no control characters.
func checkHintText(key, text string, maxRunes int) error {
	switch {
	case strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return fmt.Errorf("%s must be one line with no control characters", key)
	case utf8.RuneCountInString(text) > maxRunes:
		return fmt.Errorf("%s is %d characters; the most is %d", key, utf8.RuneCountInString(text), maxRunes)
	}
	return nil
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }

// isExactName reports whether the key has no glob syntax.
func isExactName(pattern string) bool { return !strings.ContainsAny(pattern, `*?[\`) }

// literalCount counts the characters of pattern that are not glob syntax.
func literalCount(pattern string) int {
	n := 0
	for _, r := range pattern {
		if !strings.ContainsRune(`*?[]\`, r) {
			n++
		}
	}
	return n
}

// Len returns the number of entries.
func (h *Hints) Len() int {
	if h == nil {
		return 0
	}
	return len(h.entries)
}

// For returns the hint that applies to a function name. An exact name beats a pattern, and a
// pattern with more literal characters beats one with fewer. Only the winning entry is used; hints
// are not merged.
func (h *Hints) For(name string) (Hint, bool) {
	if h == nil {
		return Hint{}, false
	}
	for _, e := range h.entries {
		if ok, err := path.Match(e.pattern, name); err == nil && ok {
			return e.hint, true
		}
	}
	return Hint{}, false
}

// WithHints returns a catalogue whose functions carry the hint that applies to each. Function
// names and every other field are unchanged, so it can be applied before or after a policy filter.
func (c *Catalogue) WithHints(h *Hints) *Catalogue {
	if h.Len() == 0 {
		return c
	}
	out := &Catalogue{functions: make([]Function, len(c.functions)), byName: c.byName, adjustments: c.adjustments}
	copy(out.functions, c.functions)
	for i := range out.functions {
		if hint, ok := h.For(out.functions[i].Name); ok {
			out.functions[i].Hint = &hint
		}
	}
	return out
}

// UnmatchedHints lists, in order, the hint keys that match no function of the catalogue. A
// catalogue changes as the upstream does, so this is a warning and never an error.
func (c *Catalogue) UnmatchedHints(h *Hints) []string {
	if h == nil {
		return nil
	}
	var unmatched []string
	for _, e := range h.entries {
		if !c.anyMatches(e.pattern) {
			unmatched = append(unmatched, e.pattern)
		}
	}
	sort.Strings(unmatched)
	return unmatched
}

func (c *Catalogue) anyMatches(pattern string) bool {
	for _, f := range c.functions {
		if ok, err := path.Match(pattern, f.Name); err == nil && ok {
			return true
		}
	}
	return false
}

// notDeclared is the doc line for a function whose return shape nobody has described.
const notDeclared = "shape not declared; return a small slice first to see it."

// returnDoc says what the doc comment tells about the return value. returns is the text after
// "Returns", empty when the output schema already types the result; extras are further lines.
func (f *Function) returnDoc() (returns string, extras []string) {
	h := f.Hint
	if h != nil && h.Example != "" {
		extras = append(extras, "Example: "+h.Example)
	}
	if h != nil && h.Note != "" {
		extras = append(extras, "Note: "+h.Note)
	}
	if f.output != nil {
		return "", extras
	}
	if h == nil || h.Returns == "" {
		return notDeclared, extras
	}
	return h.shape(), extras
}

// shape is the return description with its kind in front when the operator named one.
func (h *Hint) shape() string {
	if h.Kind == "" {
		return h.Returns
	}
	return string(h.Kind) + ": " + h.Returns
}

// returnsText reports whether a script receives a plain string from f, because its operator said
// so and the upstream declared no output schema.
func (f *Function) returnsText() bool {
	return f.output == nil && f.Hint != nil && f.Hint.Kind == KindText
}
