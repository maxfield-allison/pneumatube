package bench

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

const (
	// maxItems bounds expect.items, so that a wrong file fails early and plainly.
	maxItems = 2000
	// maxExtraKeyWords is how many words a key may have and still count as an extra item. A longer
	// key that nobody expected is prose that happens to hold an "=".
	maxExtraKeyWords = 3
	// maxItemNamesListed bounds each list of item names kept in the results. The counts beside the
	// lists stay whole.
	maxItemNamesListed = 20
)

// ItemScore is how an answer fared against the expected items of a task.
type ItemScore struct {
	// Expected is the number of items the task expects; Right is how many of them the answer got.
	Expected, Right int
	// Missing, Wrong and Extra name the keys, sorted and in full: Missing keys have no line in the
	// answer, Wrong keys have another value, Extra keys were not expected.
	Missing, Wrong, Extra []string
}

// Complete reports whether every item is right and the answer holds nothing else of the same kind.
func (s ItemScore) Complete() bool {
	return s.Right == s.Expected && len(s.Extra) == 0
}

// ScoreItems reads the answer as key=value lines and compares them with expect.items. A task
// without items scores zero of zero.
func (e Expect) ScoreItems(answer string) ItemScore {
	found := parseItems(answer, e.Items)
	score := ItemScore{Expected: len(e.Items), Missing: []string{}, Wrong: []string{}, Extra: []string{}}
	for key, want := range e.Items {
		got, ok := found[key]
		switch {
		case !ok:
			score.Missing = append(score.Missing, key)
		case got != strings.TrimSpace(want):
			score.Wrong = append(score.Wrong, key)
		default:
			score.Right++
		}
	}
	for key := range found {
		if _, expected := e.Items[key]; !expected {
			score.Extra = append(score.Extra, key)
		}
	}
	slices.Sort(score.Missing)
	slices.Sort(score.Wrong)
	slices.Sort(score.Extra)
	return score
}

// parseItems collects the key=value lines of an answer. A later line overwrites an earlier one
// with the same key. A line whose key is neither expected nor short is dropped, because a model
// that explains itself writes sentences with an "=" in them, and those are not items.
func parseItems(answer string, expected map[string]string) map[string]string {
	found := map[string]string{}
	for _, line := range strings.Split(answer, "\n") {
		key, value, ok := parseItemLine(line)
		if !ok {
			continue
		}
		if _, want := expected[key]; !want && len(strings.Fields(key)) > maxExtraKeyWords {
			continue
		}
		found[key] = value
	}
	return found
}

// parseItemLine splits one line at its first "=". Markdown that a model wraps around a line, a key
// or a value (list markers, backticks, asterisks for bold) is stripped from the ends only, so a
// value that holds an asterisk inside keeps it.
func parseItemLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	for _, marker := range []string{"-", "*", "•"} {
		// A marker counts only when a space follows, so "**key**=1" is not a list item.
		if rest, found := strings.CutPrefix(line, marker); found && rest != strings.TrimLeftFunc(rest, unicode.IsSpace) {
			line = strings.TrimSpace(rest)
			break
		}
	}
	key, value, ok = strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	key = strings.TrimFunc(key, isItemPadding)
	if key == "" {
		return "", "", false
	}
	return key, strings.TrimFunc(value, isItemPadding), true
}

// isItemPadding is whitespace or the Markdown marks a model puts around a key or a value.
func isItemPadding(r rune) bool {
	return unicode.IsSpace(r) || r == '`' || r == '*'
}

// validateItems reports every problem in expect.items. Past the limit it stops, so that a wrong
// file does not print thousands of lines.
func (e *Expect) validateItems() []error {
	if len(e.Items) > maxItems {
		return []error{fmt.Errorf("expect.items: has %d items; the limit is %d", len(e.Items), maxItems)}
	}
	var problems []error
	for _, key := range slices.Sorted(maps.Keys(e.Items)) {
		switch {
		case strings.TrimSpace(key) == "":
			problems = append(problems, errors.New("expect.items: a key is empty"))
		case strings.ContainsAny(key, "=\n\r"):
			problems = append(problems, fmt.Errorf("expect.items: key %q must not contain '=' or a newline", key))
		case strings.TrimFunc(key, isItemPadding) != key:
			// The answer's key is stripped the same way, so a key like this could never match.
			problems = append(problems, fmt.Errorf("expect.items: key %q must not start or end with a space, a backtick or an asterisk", key))
		}
		if strings.ContainsAny(e.Items[key], "\n\r") {
			problems = append(problems, fmt.Errorf("expect.items: the value of %q must be one line, because an answer gives one item per line", key))
		}
	}
	return problems
}
