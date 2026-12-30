package bench

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestExpectCheckDecidesEachKindOfExpectation(t *testing.T) {
	tests := []struct {
		name       string
		expect     Expect
		answer     string
		wantOK     bool
		wantFailed string
	}{
		{"contains ignores case", Expect{Contains: []string{"ann"}}, "The owner is ANN.", true, ""},
		{"contains needs every string", Expect{Contains: []string{"ann", "bo"}}, "Only Ann", false, `contains "bo": not found`},
		{"contains_any needs one string", Expect{ContainsAny: []string{"x", "ann"}}, "Ann", true, ""},
		{"contains_any fails when none is present", Expect{ContainsAny: []string{"x", "y"}}, "Ann", false, `contains_any ["x" "y"]: none found`},
		{"regex is case-sensitive by default", Expect{Regex: `\bAnn\b`}, "ann", false, `regex "\\bAnn\\b": no match`},
		{"regex can opt out of case", Expect{Regex: `(?i)\bann\b`}, "Ann", true, ""},
		{"not_contains ignores case", Expect{NotContains: []string{"BO"}}, "Owner: bo", false, `not_contains "BO": found`},
		{"not_contains passes when absent", Expect{NotContains: []string{"bo"}}, "Ann", true, ""},
		{"the first failing kind is reported", Expect{Contains: []string{"zz"}, NotContains: []string{"ann"}}, "Ann", false, `contains "zz": not found`},
		{"items pass when every one is right", Expect{Items: map[string]string{"a": "1", "b": ""}}, "a=1\nb=", true, ""},
		{"items fail with the counts", Expect{Items: map[string]string{"a": "1", "b": "2", "c": "3"}}, "a=1\nb=9", false, "items: 1 of 3 right, 1 missing, 1 wrong, 0 extra"},
		{"an extra key fails the items", Expect{Items: map[string]string{"a": "1"}}, "a=1\nz=5", false, "items: 1 of 1 right, 0 missing, 0 wrong, 1 extra"},
		{"items come after not_contains", Expect{NotContains: []string{"a"}, Items: map[string]string{"a": "1"}}, "a=2", false, `not_contains "a": found`},
		{"other expectations still hold beside items", Expect{Contains: []string{"done"}, Items: map[string]string{"a": "1"}}, "a=1", false, `contains "done": not found`},
		{"an empty answer fails contains", Expect{Contains: []string{"ann"}}, "", false, `contains "ann": not found`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compileRegex(t, &tt.expect)

			ok, failed := tt.expect.Check(tt.answer)

			if ok != tt.wantOK || failed != tt.wantFailed {
				t.Fatalf("Check(%q) = %v, %q; want %v, %q", tt.answer, ok, failed, tt.wantOK, tt.wantFailed)
			}
		})
	}
}

func compileRegex(t *testing.T, e *Expect) {
	t.Helper()
	if errs := e.validate(); len(errs) != 0 && e.Regex != "" {
		t.Fatalf("validate: %v", errs)
	}
}

func TestExpectRegexLooksInsideOneEnclosingFence(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		want   bool
	}{
		"plain":             {"a: 1\nb: 2", true},
		"fenced":            {"```\na: 1\nb: 2\n```\n", true},
		"fenced, language":  {"```text\na: 1\nb: 2\n```", true},
		"wrong inside":      {"```\na: 1\nb: 3\n```", false},
		"text before":       {"Here you go:\n```\na: 1\nb: 2\n```", false},
		"text after":        {"```\na: 1\nb: 2\n```\nDone.", false},
		"two fences":        {"```\na: 1\nb: 2\n```\n```\nb: 2\n```", false},
		"never closed":      {"```\na: 1\nb: 2", false},
		"one line, no body": {"```a: 1```", false},
	} {
		t.Run(name, func(t *testing.T) {
			expect := Expect{Regex: `^a: 1\nb: 2$`}
			compileRegex(t, &expect)

			if ok, failed := expect.Check(tc.answer); ok != tc.want {
				t.Errorf("Check(%q) = %v (%s), want %v", tc.answer, ok, failed, tc.want)
			}
		})
	}
}

func TestParseTasksAcceptsAFullTask(t *testing.T) {
	data := `
tasks:
  - id: open-owners
    prompt: "Who owns the open items?"
    tools: [list_items, get_user]
    max_rounds: 6
    expect:
      contains: [Ann]
      contains_any: [open, active]
      regex: '\bAnn\b'
      not_contains: [Bo]
`

	tasks, err := ParseTasks([]byte(data))

	if err != nil {
		t.Fatalf("ParseTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != "open-owners" || tasks[0].MaxRounds != 6 || len(tasks[0].Tools) != 2 {
		t.Fatalf("tasks = %+v, want one task with its fields", tasks)
	}
	if ok, _ := tasks[0].Expect.Check("Ann owns the open items"); !ok {
		t.Fatal("the parsed expectation rejects an answer that meets it")
	}
}

func TestParseTasksNamesTheTaskAndFieldOfEachProblem(t *testing.T) {
	tests := []struct {
		name string
		data string
		want []string
	}{
		{"empty file", "", []string{"the task file is empty"}},
		{"no tasks", "tasks: []\n", []string{"has no tasks"}},
		{"unknown key", "tasks:\n  - id: a\n    prompt: p\n    expectation: {}\n", []string{"expectation"}},
		{"missing id", "tasks:\n  - prompt: p\n    expect: {contains: [x]}\n", []string{"task #1: id: is required"}},
		{"bad id", "tasks:\n  - id: \"a b\"\n    prompt: p\n    expect: {contains: [x]}\n", []string{`task "a b": id: must be letters`}},
		{"duplicate id", "tasks:\n  - {id: a, prompt: p, expect: {contains: [x]}}\n  - {id: a, prompt: p, expect: {contains: [x]}}\n", []string{`task "a": id: is used by an earlier task`}},
		{"missing prompt", "tasks:\n  - {id: a, expect: {contains: [x]}}\n", []string{`task "a": prompt: is required`}},
		{"no expectation", "tasks:\n  - {id: a, prompt: p}\n", []string{`task "a": expect: needs at least one`}},
		{"empty expected string", "tasks:\n  - {id: a, prompt: p, expect: {contains: [\"\"]}}\n", []string{`task "a": expect.contains: an empty string`}},
		{"bad regex", "tasks:\n  - {id: a, prompt: p, expect: {regex: \"(\"}}\n", []string{`task "a": expect.regex: not a valid RE2 expression`}},
		{"lookahead is not RE2", "tasks:\n  - {id: a, prompt: p, expect: {regex: \"a(?=b)\"}}\n", []string{`task "a": expect.regex`}},
		{"negative max_rounds", "tasks:\n  - {id: a, prompt: p, max_rounds: -1, expect: {contains: [x]}}\n", []string{`task "a": max_rounds`}},
		{"duplicate tool", "tasks:\n  - {id: a, prompt: p, tools: [t, t], expect: {contains: [x]}}\n", []string{`task "a": tools: "t" is listed twice`}},
		{"every problem is listed", "tasks:\n  - {id: a, prompt: \"\", expect: {regex: \"(\"}}\n", []string{`task "a": prompt`, `task "a": expect.regex`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTasks([]byte(tt.data))

			if err == nil {
				t.Fatal("ParseTasks accepted an invalid file")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}

func TestScoreItemsReadsKeyValueLines(t *testing.T) {
	expected := map[string]string{"alpha": "1", "beta": "two words", "gamma": "", "a long expected key": "x"}
	tests := []struct {
		name                   string
		answer                 string
		wantRight              int
		wantMissing, wantWrong []string
		wantExtra              []string
	}{
		{"exact lines", "alpha=1\nbeta=two words\ngamma=\na long expected key=x", 4, nil, nil, nil},
		{"markdown and list markers are stripped", "- `alpha`=`1`\n* **beta**=two words\n• gamma=\n  `a long expected key=x`", 4, nil, nil, nil},
		{"whitespace around the key, the sign and the value is trimmed", "  alpha = 1  \r\nbeta=\ttwo words \ngamma=\na long expected key = x", 4, nil, nil, nil},
		{"a line without a sign is ignored", "Here are the items:\nalpha=1", 1, []string{"a long expected key", "beta", "gamma"}, nil, nil},
		{"the value is split at the first sign", "alpha=1=2", 0, []string{"a long expected key", "beta", "gamma"}, []string{"alpha"}, nil},
		{"a later duplicate overwrites an earlier one", "alpha=9\nalpha=1", 1, []string{"a long expected key", "beta", "gamma"}, nil, nil},
		{"the later duplicate can make an item wrong", "alpha=1\nalpha=9", 0, []string{"a long expected key", "beta", "gamma"}, []string{"alpha"}, nil},
		{"values compare exactly, with case", "alpha=1\nbeta=Two Words", 1, []string{"a long expected key", "gamma"}, []string{"beta"}, nil},
		{"keys compare with case", "Alpha=1", 0, []string{"a long expected key", "alpha", "beta", "gamma"}, nil, []string{"Alpha"}},
		{"a short unexpected key is an extra", "alpha=1\nzeta=3\ntwo words=4\nthree whole words=5", 1, []string{"a long expected key", "beta", "gamma"}, nil, []string{"three whole words", "two words", "zeta"}},
		{"a long unexpected key is prose", "alpha=1\nthe value of x=5 holds here\nnote that this means y = 2", 1, []string{"a long expected key", "beta", "gamma"}, nil, nil},
		{"an empty key is ignored", "=5\n`` = 6\nalpha=1", 1, []string{"a long expected key", "beta", "gamma"}, nil, nil},
		{"an empty answer misses every item", "", 0, []string{"a long expected key", "alpha", "beta", "gamma"}, nil, nil},
		{"a bold key without a space is not a list marker", "**alpha**=1", 1, []string{"a long expected key", "beta", "gamma"}, nil, nil},
		{"a value keeps an asterisk inside", "alpha=1*2", 0, []string{"a long expected key", "beta", "gamma"}, []string{"alpha"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := Expect{Items: expected}

			got := e.ScoreItems(tt.answer)

			if got.Expected != 4 || got.Right != tt.wantRight ||
				!slices.Equal(got.Missing, tt.wantMissing) || !slices.Equal(got.Wrong, tt.wantWrong) || !slices.Equal(got.Extra, tt.wantExtra) {
				t.Fatalf("ScoreItems(%q) = %+v, want right=%d missing=%v wrong=%v extra=%v", tt.answer, got, tt.wantRight, tt.wantMissing, tt.wantWrong, tt.wantExtra)
			}
		})
	}
}

func TestParseTasksReadsItemsAsText(t *testing.T) {
	data := `
tasks:
  - id: counts
    prompt: "Count each kind."
    expect:
      items:
        apples: 3
        pi: 3.10
        ready: true
        nothing:
        blank: ""
        1: one
`

	tasks, err := ParseTasks([]byte(data))

	if err != nil {
		t.Fatalf("ParseTasks: %v", err)
	}
	want := map[string]string{"apples": "3", "pi": "3.10", "ready": "true", "nothing": "", "blank": "", "1": "one"}
	got := tasks[0].Expect.Items
	if len(got) != len(want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("items[%q] = %q, want %q", k, got[k], v)
		}
	}
	if ok, failed := tasks[0].Expect.Check("apples=3\npi=3.10\nready=true\nnothing=\nblank=\n1=one"); !ok {
		t.Errorf("an answer that gives every item fails: %s", failed)
	}
}

func TestParseTasksValidatesItems(t *testing.T) {
	tooMany := new(strings.Builder)
	tooMany.WriteString("tasks:\n  - id: big\n    prompt: p\n    expect:\n      items:\n")
	for i := 0; i <= maxItems; i++ {
		fmt.Fprintf(tooMany, "        k%d: v\n", i)
	}
	tests := []struct {
		name string
		data string
		want []string
	}{
		{"an empty key", "tasks:\n  - {id: a, prompt: p, expect: {items: {\"\": x}}}\n", []string{`task "a": expect.items: a key is empty`}},
		{"a blank key", "tasks:\n  - {id: a, prompt: p, expect: {items: {\" \": x}}}\n", []string{`expect.items: a key is empty`}},
		{"a key with a sign", "tasks:\n  - {id: a, prompt: p, expect: {items: {\"a=b\": x}}}\n", []string{`expect.items: key "a=b" must not contain '=' or a newline`}},
		{"a key with a newline", "tasks:\n  - {id: a, prompt: p, expect: {items: {\"a\\nb\": x}}}\n", []string{`must not contain '=' or a newline`}},
		{"a key the answer's formatting would strip", "tasks:\n  - {id: a, prompt: p, expect: {items: {\"a*\": x}}}\n", []string{`key "a*" must not start or end`}},
		{"a value with a newline", "tasks:\n  - {id: a, prompt: p, expect: {items: {a: \"x\\ny\"}}}\n", []string{`the value of "a" must be one line`}},
		{"too many items", tooMany.String(), []string{"expect.items: has 2001 items; the limit is 2000"}},
		{"every problem is listed", "tasks:\n  - {id: a, prompt: p, expect: {items: {\"\": x, \"b=c\": y}}}\n", []string{"a key is empty", `key "b=c"`}},
		{"items do not need a second expectation", "tasks:\n  - {id: a, prompt: p, expect: {items: {}}}\n", []string{"expect: needs at least one of contains, contains_any, regex, not_contains or items"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTasks([]byte(tt.data))

			if err == nil {
				t.Fatal("ParseTasks accepted an invalid file")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}

func TestParseTasksAcceptsItemsAsTheOnlyExpectation(t *testing.T) {
	_, err := ParseTasks([]byte("tasks:\n  - {id: a, prompt: p, expect: {items: {k: v}}}\n"))

	if err != nil {
		t.Fatalf("ParseTasks: %v", err)
	}
}
