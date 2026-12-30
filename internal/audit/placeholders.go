// Package audit matches script results against recorded call results and flags placeholder text.
package audit

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// A script that formats a missing value into a string returns text that looks like data:
// "owner=" + user.name can become "owner=undefined". An upstream can return the same text.
// Only strings are read. A JSON null represents a missing value directly.

// placeholder is one piece of text a language writes for a value that is not there.
type placeholder struct {
	text string
	// word requires the text to stand alone, so that "NaN" does not match inside "NaNo".
	word bool
}

// scriptPlaceholders is what TypeScript and JavaScript write; pythonPlaceholders is what Python
// writes. Python's "nan" is left out: it is also an ordinary word and a common abbreviation.
var (
	scriptPlaceholders = []placeholder{{"undefined", true}, {"NaN", true}, {"[object Object]", false}}
	pythonPlaceholders = []placeholder{{"None", true}}
)

// PlaceholderCount is how often one placeholder text occurs in a result.
type PlaceholderCount struct {
	Text  string `json:"text"`
	Count int    `json:"count"`
}

// Placeholders counts placeholder text in the strings of a script's result, keys included, and
// returns the kinds found in a fixed order. A value that is not valid JSON has no strings to
// read and yields nothing.
func Placeholders(lang runner.Language, value json.RawMessage) []PlaceholderCount {
	table := placeholdersOf(lang)
	counts := make([]int, len(table))
	dec := json.NewDecoder(bytes.NewReader(value))
	for {
		tok, err := dec.Token()
		if err != nil {
			// io.EOF ends a whole value. Any other error means the value is not JSON, which the
			// runner has already reported in its own terms.
			break
		}
		if s, ok := tok.(string); ok {
			for i, p := range table {
				counts[i] += countPlaceholder(s, p)
			}
		}
	}
	var found []PlaceholderCount
	for i, p := range table {
		if counts[i] > 0 {
			found = append(found, PlaceholderCount{Text: p.text, Count: counts[i]})
		}
	}
	return found
}

func placeholdersOf(lang runner.Language) []placeholder {
	if lang == runner.Python {
		return pythonPlaceholders
	}
	return scriptPlaceholders
}

// hasPlaceholder reports whether s holds any placeholder text of the language.
func hasPlaceholder(lang runner.Language, s string) bool {
	for _, p := range placeholdersOf(lang) {
		if countPlaceholder(s, p) > 0 {
			return true
		}
	}
	return false
}

// countPlaceholder counts the occurrences of p in s.
func countPlaceholder(s string, p placeholder) int {
	if !p.word {
		return strings.Count(s, p.text)
	}
	n := 0
	for rest, offset := s, 0; ; {
		i := strings.Index(rest, p.text)
		if i < 0 {
			return n
		}
		start, end := offset+i, offset+i+len(p.text)
		if !wordRuneBefore(s, start) && !wordRuneAfter(s, end) {
			n++
		}
		rest, offset = s[end:], end
	}
}

func wordRuneBefore(s string, i int) bool {
	r, size := utf8.DecodeLastRuneInString(s[:i])
	return size > 0 && isWordRune(r)
}

func wordRuneAfter(s string, i int) bool {
	r, size := utf8.DecodeRuneInString(s[i:])
	return size > 0 && isWordRune(r)
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
