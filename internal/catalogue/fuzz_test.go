package catalogue_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// maxFuzzStubBytes bounds the text a model could be sent for one tool, however large its schema.
const maxFuzzStubBytes = 1 << 20

// FuzzParseHints feeds arbitrary bytes to the hints file reader. A file that parses holds only
// entries that obey the documented limits, and parsing it twice gives the same answers.
func FuzzParseHints(f *testing.F) {
	for _, seed := range hintSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		hints, err := catalogue.ParseHints(data)
		if err != nil {
			return
		}
		if hints.Len() < 1 || hints.Len() > catalogue.MaxHintEntries {
			t.Fatalf("a file with %d entries was accepted; the limit is %d", hints.Len(), catalogue.MaxHintEntries)
		}
		again, err := catalogue.ParseHints(data)
		if err != nil || again.Len() != hints.Len() {
			t.Fatalf("parsing the same file twice differed: %v", err)
		}
		for _, name := range []string{"", "get_report", "list_items", "a", "\x00", "[", "é"} {
			first, ok1 := hints.For(name)
			second, ok2 := again.For(name)
			if first != second || ok1 != ok2 {
				t.Fatalf("For(%q) is not deterministic: %+v then %+v", name, first, second)
			}
			if ok1 {
				checkHintLimits(t, first)
			}
		}
	})
}

func checkHintLimits(t *testing.T, h catalogue.Hint) {
	t.Helper()
	for key, field := range map[string]struct {
		text string
		max  int
	}{"returns": {h.Returns, catalogue.MaxHintReturnsRunes}, "example": {h.Example, catalogue.MaxHintExampleRunes}, "note": {h.Note, catalogue.MaxHintNoteRunes}} {
		if n := len([]rune(field.text)); n > field.max {
			t.Fatalf("%s holds %d characters; the limit is %d", key, n, field.max)
		}
		if strings.ContainsFunc(field.text, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			t.Fatalf("%s holds a control character: %q", key, field.text)
		}
	}
}

// FuzzBuildNames turns arbitrary tool names into function names. Every tool must get a distinct,
// valid name, so that no tool overwrites another, and the result must not depend on the order the
// upstream listed the tools in.
func FuzzBuildNames(f *testing.F) {
	for _, seed := range nameSeeds() {
		f.Add(seed, false)
		f.Add(seed, true)
	}
	f.Fuzz(func(t *testing.T, raw string, namespaced bool) {
		tools := fuzzTools(strings.Split(raw, "\n"), namespaced)
		built := catalogue.Build("up", tools)

		if built.Len() != len(tools) {
			t.Fatalf("%d tools became %d functions", len(tools), built.Len())
		}
		seenName, seenType := map[string]bool{}, map[string]bool{}
		for _, fn := range built.Functions() {
			if err := runner.ValidateFunctionName(fn.Name); err != nil || len(fn.Name) > catalogue.MaxFunctionNameLen {
				t.Fatalf("function name %q for tool %q is not usable: %v", fn.Name, fn.Tool, err)
			}
			if seenName[fn.Name] || seenType[fn.TypeName] || fn.TypeName == "" {
				t.Fatalf("name %q or type name %q is empty or repeated", fn.Name, fn.TypeName)
			}
			seenName[fn.Name], seenType[fn.TypeName] = true, true
			if got, ok := built.Lookup(fn.Name); !ok || got.Tool != fn.Tool {
				t.Fatalf("Lookup(%q) = %q, want tool %q", fn.Name, got.Tool, fn.Tool)
			}
		}

		reversed := slices.Clone(tools)
		slices.Reverse(reversed)
		if got, want := catalogue.Build("up", reversed).Names(), built.Names(); !slices.Equal(got, want) {
			t.Fatalf("the names depend on the order of the tools:\n%q\n%q", got, want)
		}
		checkCleanNamesKept(t, tools, built)
	})
}

// checkCleanNamesKept requires that a tool whose name needs no change keeps it when other tools
// arrive, as long as no other tool carries the same name.
func checkCleanNamesKept(t *testing.T, tools []upstream.Tool, built *catalogue.Catalogue) {
	t.Helper()
	count := map[string]int{}
	for _, tool := range tools {
		count[tool.Name]++
	}
	for _, tool := range tools {
		if count[tool.Name] != 1 {
			continue
		}
		alone := catalogue.Build("up", []upstream.Tool{tool}).Functions()[0].Name
		if alone != tool.Name {
			continue
		}
		if got, ok := built.Lookup(tool.Name); !ok || got.Tool != tool.Name {
			t.Fatalf("tool %q has a clean name alone but was renamed among others", tool.Name)
		}
	}
}

// fuzzTools builds one tool per distinct name, as the upstream client does: it drops a repeated
// name before the catalogue sees the list.
func fuzzTools(names []string, namespaced bool) []upstream.Tool {
	const maxTools = 64
	var tools []upstream.Tool
	seen := map[string]bool{}
	for _, name := range names {
		if len(tools) == maxTools {
			break
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		tool := upstream.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}
		if namespaced {
			tool.Source = "src"
			tool.Name = "src" + upstream.NamespaceSeparator + name
		}
		tools = append(tools, tool)
	}
	return tools
}

// FuzzSchemaStubs gives the catalogue an arbitrary JSON document as a tool's input and output
// schema. A schema the stubs cannot read must degrade to generic types: no panic, and no stub
// beyond a fixed size.
func FuzzSchemaStubs(f *testing.F) {
	for _, seed := range schemaSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var schema any
		if json.Unmarshal(data, &schema) != nil {
			return
		}
		tool := upstream.Tool{Name: "probe_tool", Description: string(data), InputSchema: schema, OutputSchema: schema}
		c := catalogue.Build("up", []upstream.Tool{tool})
		fn, ok := c.Lookup("probe_tool")
		if !ok {
			t.Fatalf("the tool is missing from the catalogue")
		}
		for _, lang := range []catalogue.Language{catalogue.TypeScript, catalogue.JavaScript, catalogue.Python} {
			for _, format := range []catalogue.StubFormat{catalogue.FormatFull, catalogue.FormatCompact} {
				if stub := fn.StubIn(lang, format); len(stub) > maxFuzzStubBytes {
					t.Fatalf("a %s %s stub holds %d bytes", lang, format, len(stub))
				}
			}
			_ = fn.Signature(lang)
			_ = c.Search(string(data), 0, lang).Text()
			_ = c.Describe([]string{string(data), "probe_tool"}, lang).Text()
		}
	})
}

func hintSeeds() []string {
	return []string{
		"functions:\n  get_report:\n    returns: plain text, one line per section\n    kind: text\n    example: \"Totals: 4\"\n    note: Not JSON, so do not parse it.\n  \"list_*\":\n    returns: \"{ items: [{ id, name }], total }\"\n",
		"functions:\n  a:\n    returns: x\n  a:\n    returns: y\n", // duplicate key
		"functions:\n  a:\n    returns: \"\x00\"\n",                // NUL byte
		"functions:\n  a:\n    returns: \"\xff\xfe\"\n",            // invalid UTF-8
		"functions:\n  a:\n    returns: \"line\\nbreak\"\n",
		"functions:\n  \"[\":\n    returns: x\n",
		"functions:\n  \"a b\":\n    returns: x\n",
		"functions: &a\n  x: &b\n    returns: *a\n",
		"a: &a [*a]\nfunctions: *a\n",
		"functions:\n" + strings.Repeat("  ", 1) + "x:\n    returns: " + strings.Repeat("[", 5000) + "\n",
		strings.Repeat("a: &a", 2) + "\n",
		"functions: {a: {returns: x, kind: json}, b: {returns: y, kind: nope}}\n",
		"", "---\n", "[]", "null", "functions:\n", "\xef\xbb\xbffunctions:\n  a:\n    returns: bom\n",
		"functions:\n  a:\n    returns: " + strings.Repeat("x", 161) + "\n",
	}
}

func nameSeeds() []string {
	return []string{
		"list_issues\nget_issue\nlistIssues\nList Issues\nlist-issues",
		"print\nprint_tool\nPrint\nclass\nawait",
		"\n\n\n",
		"a\nA\n_a\n__a\n__\n___",
		"1abc\n123\n9",
		"é\nÉ\n日本語\n\x00\n\xff",
		strings.Repeat("a", 200) + "\n" + strings.Repeat("a", 201) + "\n" + strings.Repeat("a", 64),
		"tool\ntool_2\ntool\ntool_3",
		"src__a\nsrc__src__a\n__\n__proto__",
		strings.Repeat("x_2\n", 40),
	}
}

func schemaSeeds() []string {
	return []string{
		`{"type":"object","properties":{"id":{"type":"integer"},"tags":{"type":"array","items":{"type":"string"}}},"required":["id"]}`,
		`{"$ref":"#/$defs/a","$defs":{"a":{"$ref":"#/$defs/a"}}}`,
		`{"$defs":{"a":{"properties":{"x":{"$ref":"#/$defs/b"},"y":{"$ref":"#/$defs/b"}}},"b":{"properties":{"x":{"$ref":"#/$defs/a"},"y":{"$ref":"#/$defs/a"}}}},"$ref":"#/$defs/a"}`,
		`{"anyOf":[{"type":"string"},{"type":"null"},{"enum":["a","b",1,null,true]}],"description":"*/ ''' \u0000 \u202e"}`,
		`{"allOf":[{"allOf":[{"allOf":[{"properties":{"p":{"type":"string"}}}]}]}]}`,
		`{"properties":{"":{"type":"string"},"a b":{"type":"number"},"class":{"type":"boolean"},"\u0000":{},"é":{}}}`,
		`{"type":["string","null","array"],"items":{"type":"object"},"enum":[{"a":1}],"required":"x"}`,
		`{"properties":{"a":{"properties":{"a":{"properties":{"a":{"properties":{"a":{"properties":{"a":{"properties":{"a":{"type":"string"}}}}}}}}}}}}}`,
		`{"description":"` + strings.Repeat("word ", 5000) + `"}`,
		`{"type":"object","properties":{"a":1,"b":null,"c":[],"d":"x"},"required":[1,null,{}]}`,
		`[]`, `null`, `1`, `"text"`, `{}`,
		strings.Repeat(`{"properties":{"p":`, 3000) + `{}` + strings.Repeat(`}}`, 3000),
		fmt.Sprintf(`{"enum":[%s]}`, strings.Repeat(`"v",`, 3000)+`"v"`),
	}
}
