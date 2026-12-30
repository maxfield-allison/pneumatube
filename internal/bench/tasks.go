// Package bench measures whether a model does better with plain tool calls or with Pneumatube's
// code mode, and in which script language. It drives a model at an OpenAI-compatible chat
// endpoint through a suite of tasks, once per mode, and records the outcome, the rounds, the
// tokens and the bytes of every run.
package bench

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Bounds on a task file, so that a wrong path or a huge file fails early and plainly.
const (
	maxTaskFileBytes = 1 << 20
	maxTasks         = 1000
	maxPromptBytes   = 16 << 10
	maxIDBytes       = 64
)

// idPattern is what a task id may look like: it names a row in a table and a key in the results.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// Task is one question for the model and the answer that counts as passing.
type Task struct {
	ID     string `yaml:"id"`
	Prompt string `yaml:"prompt"`
	// Tools names the upstream tools a plain run certainly needs. They are offered first when the
	// visible set is larger than the plain tool limit.
	Tools     []string `yaml:"tools"`
	Expect    Expect   `yaml:"expect"`
	MaxRounds int      `yaml:"max_rounds"`
}

// Expect is what the model's final answer must satisfy. Every given field must hold.
type Expect struct {
	// Contains lists strings that must all appear, ignoring case.
	Contains []string `yaml:"contains"`
	// ContainsAny lists strings of which at least one must appear, ignoring case.
	ContainsAny []string `yaml:"contains_any"`
	// Regex is an RE2 expression the answer must match. It is case-sensitive unless it starts
	// with (?i).
	Regex string `yaml:"regex"`
	// NotContains lists strings that must not appear, ignoring case.
	NotContains []string `yaml:"not_contains"`
	// Items maps each key the answer must list to its expected value. The answer is read as one
	// key=value pair per line, and every expected item must be right, with no unexpected key
	// beside them. YAML scalars such as numbers are kept as their text, and an empty value means
	// "no value".
	Items map[string]string `yaml:"items"`

	re *regexp.Regexp
}

// suite is the top level of a task file.
type suite struct {
	Tasks []Task `yaml:"tasks"`
}

// LoadTasks reads and validates a task file. The error names every problem it found, each with
// the task and the field.
func LoadTasks(path string) ([]Task, error) {
	data, err := ReadLimited(path, maxTaskFileBytes)
	if err != nil {
		return nil, fmt.Errorf("reading the task file: %w", err)
	}
	return ParseTasks(data)
}

// ParseTasks decodes and validates the YAML of a task file. Unknown keys are errors, so a
// misspelled field cannot silently weaken a check.
func ParseTasks(data []byte) ([]Task, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("the task file is empty; it needs a tasks: list")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var s suite
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("the task file is not valid: %w", err)
	}
	if len(s.Tasks) == 0 {
		return nil, errors.New("the task file has no tasks; it needs a tasks: list")
	}
	if len(s.Tasks) > maxTasks {
		return nil, fmt.Errorf("the task file has %d tasks; the limit is %d", len(s.Tasks), maxTasks)
	}
	var problems []error
	seen := map[string]bool{}
	for i := range s.Tasks {
		problems = append(problems, s.Tasks[i].validate(i+1, seen)...)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return s.Tasks, nil
}

// validate checks one task, compiles its regular expression and returns every problem. seen holds
// the ids already used.
func (t *Task) validate(position int, seen map[string]bool) []error {
	label := fmt.Sprintf("task #%d", position)
	if t.ID != "" {
		label = fmt.Sprintf("task %q", t.ID)
	}
	var problems []error
	add := func(field, format string, args ...any) {
		problems = append(problems, fmt.Errorf("%s: %s: %s", label, field, fmt.Sprintf(format, args...)))
	}
	switch {
	case t.ID == "":
		add("id", "is required")
	case len(t.ID) > maxIDBytes || !idPattern.MatchString(t.ID):
		add("id", "must be letters, digits, '_', '-' or '.', start with a letter or digit, and be at most %d bytes", maxIDBytes)
	case seen[t.ID]:
		add("id", "is used by an earlier task")
	}
	seen[t.ID] = true
	switch {
	case strings.TrimSpace(t.Prompt) == "":
		add("prompt", "is required")
	case len(t.Prompt) > maxPromptBytes:
		add("prompt", "is %d bytes; the limit is %d", len(t.Prompt), maxPromptBytes)
	}
	if t.MaxRounds < 0 {
		add("max_rounds", "must be at least 1 when set, got %d", t.MaxRounds)
	}
	problems = append(problems, t.validateTools(label)...)
	for _, err := range t.Expect.validate() {
		problems = append(problems, fmt.Errorf("%s: %w", label, err))
	}
	return problems
}

func (t *Task) validateTools(label string) []error {
	var problems []error
	seen := map[string]bool{}
	for _, name := range t.Tools {
		switch {
		case strings.TrimSpace(name) == "":
			problems = append(problems, fmt.Errorf("%s: tools: a tool name is empty", label))
		case seen[name]:
			problems = append(problems, fmt.Errorf("%s: tools: %q is listed twice", label, name))
		}
		seen[name] = true
	}
	return problems
}

// validate compiles the regular expression and checks the lists. It reports every problem.
func (e *Expect) validate() []error {
	var problems []error
	if len(e.Contains) == 0 && len(e.ContainsAny) == 0 && e.Regex == "" && len(e.NotContains) == 0 && len(e.Items) == 0 {
		problems = append(problems, errors.New("expect: needs at least one of contains, contains_any, regex, not_contains or items, or every answer would pass"))
	}
	for _, list := range []struct {
		field  string
		values []string
	}{{"expect.contains", e.Contains}, {"expect.contains_any", e.ContainsAny}, {"expect.not_contains", e.NotContains}} {
		for _, v := range list.values {
			if v == "" {
				problems = append(problems, fmt.Errorf("%s: an empty string matches every answer", list.field))
			}
		}
	}
	if e.Regex != "" {
		re, err := regexp.Compile(e.Regex)
		if err != nil {
			problems = append(problems, fmt.Errorf("expect.regex: not a valid RE2 expression: %w", err))
		}
		e.re = re
	}
	return append(problems, e.validateItems()...)
}

// Check reports whether the final answer satisfies every expectation. When it does not, failed
// says which one failed first, in the order contains, contains_any, regex, not_contains, items.
func (e Expect) Check(answer string) (ok bool, failed string) {
	lower := strings.ToLower(answer)
	for _, want := range e.Contains {
		if !strings.Contains(lower, strings.ToLower(want)) {
			return false, fmt.Sprintf("contains %q: not found", want)
		}
	}
	if len(e.ContainsAny) > 0 && !containsAny(lower, e.ContainsAny) {
		return false, fmt.Sprintf("contains_any %q: none found", e.ContainsAny)
	}
	if e.Regex != "" {
		if e.re == nil || !e.re.MatchString(answer) && !e.re.MatchString(unfence(answer)) {
			return false, fmt.Sprintf("regex %q: no match", e.Regex)
		}
	}
	for _, banned := range e.NotContains {
		if strings.Contains(lower, strings.ToLower(banned)) {
			return false, fmt.Sprintf("not_contains %q: found", banned)
		}
	}
	if len(e.Items) > 0 {
		if score := e.ScoreItems(answer); !score.Complete() {
			return false, fmt.Sprintf("items: %d of %d right, %d missing, %d wrong, %d extra",
				score.Right, score.Expected, len(score.Missing), len(score.Wrong), len(score.Extra))
		}
	}
	return true, ""
}

// unfence returns the text inside one Markdown code fence that encloses the whole answer, and any
// other answer unchanged. Some models fence a plain answer, and an anchored regex would then reject
// a right one for its wrapping.
func unfence(answer string) string {
	inner, opened := strings.CutPrefix(strings.TrimSpace(answer), "```")
	inner, closed := strings.CutSuffix(inner, "```")
	_, body, multiline := strings.Cut(inner, "\n")
	if !opened || !closed || !multiline || strings.Contains(body, "```") {
		return answer
	}
	return strings.TrimSpace(body)
}

func containsAny(lowerAnswer string, options []string) bool {
	for _, option := range options {
		if strings.Contains(lowerAnswer, strings.ToLower(option)) {
			return true
		}
	}
	return false
}
