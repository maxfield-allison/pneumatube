package catalogue_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// compactCatalogue has one function with an output schema, one with a text hint, one with a
// hint that only gives a shape, and one with neither.
func compactCatalogue(t *testing.T) *catalogue.Catalogue {
	t.Helper()
	h, err := catalogue.ParseHints([]byte(`functions:
  get_report:
    returns: plain text, one line per section
    kind: text
  "list_n*":
    returns: "{ notes: [{ id, body }] }"
    note: Pages of 50.
`))
	if err != nil {
		t.Fatal(err)
	}
	return catalogue.Build("demo", []upstream.Tool{
		{
			Name: "list_items", Description: "List items, optionally filtered by status. Supports paging.",
			InputSchema: obj(map[string]any{"status": str("Only this status."), "limit": map[string]any{"type": "integer"}}),
			OutputSchema: obj(map[string]any{
				"items": map[string]any{"type": "array", "items": obj(map[string]any{"id": map[string]any{"type": "integer"}, "title": map[string]any{"type": "string"}}, "id")},
				"total": map[string]any{"type": "integer"},
			}, "items", "total"),
		},
		reportTool(),
		simpleTool("list_notes", "List notes."),
		simpleTool("find_things", "Find things."),
	}).WithHints(h)
}

var compactNames = []string{"list_items", "get_report", "list_notes", "find_things"}

func TestDescribeCompactWritesOneLinePerFunctionInTypeScript(t *testing.T) {
	got := compactCatalogue(t).DescribeIn(compactNames, catalogue.TypeScript, catalogue.FormatCompact).Text()

	want := `// Call these with await and one object argument, for example: await name({ key: value }).
list_items({ limit?: number; status?: string }) -> { items: { id: number; title?: string }[]; total: number } - List items, optionally filtered by status.
get_report({ id: string }) -> text: plain text, one line per section - Fetch a report.
list_notes({}) -> { notes: [{ id, body }] } - List notes.
find_things({}) -> unknown - Find things.
// Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if got != want {
		t.Fatalf("compact TypeScript =\n%s\nwant\n%s", got, want)
	}
}

func TestDescribeCompactWritesOneLinePerFunctionInJavaScript(t *testing.T) {
	got := compactCatalogue(t).DescribeIn(compactNames, catalogue.JavaScript, catalogue.FormatCompact).Text()

	want := `// Call these with await and one object argument, for example: await name({ key: value }).
list_items({ limit?: number; status?: string }) -> { items: { id: number; title?: string }[]; total: number } - List items, optionally filtered by status.
get_report({ id: string }) -> text: plain text, one line per section - Fetch a report.
list_notes({}) -> { notes: [{ id, body }] } - List notes.
find_things({}) -> unknown - Find things.
// Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if got != want {
		t.Fatalf("compact JavaScript =\n%s\nwant\n%s", got, want)
	}
}

func TestDescribeCompactWritesOneLinePerFunctionInPython(t *testing.T) {
	got := compactCatalogue(t).DescribeIn(compactNames, catalogue.Python, catalogue.FormatCompact).Text()

	want := `# Call these with keyword arguments, for example: await name(key=value).
list_items(limit: int = ..., status: str = ...) -> {items: list[{id: int, title?: str}], total: int} - List items, optionally filtered by status.
get_report(id: str) -> text: plain text, one line per section - Fetch a report.
list_notes() -> { notes: [{ id, body }] } - List notes.
find_things() -> unknown - Find things.
# Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if got != want {
		t.Fatalf("compact Python =\n%s\nwant\n%s", got, want)
	}
}

func TestDescribeCompactKeepsUnknownNamesOnTheirOwnLineAndDropsTheFooterWhenNothingWasDescribed(t *testing.T) {
	c := compactCatalogue(t)

	mixed := c.DescribeIn([]string{"find_things", "find_thing"}, catalogue.Python, catalogue.FormatCompact).Text()
	none := c.DescribeIn([]string{"zzz"}, catalogue.Python, catalogue.FormatCompact).Text()

	wantMixed := `# Call these with keyword arguments, for example: await name(key=value).
find_things() -> unknown - Find things.
# unknown function "find_thing"; did you mean find_things?
# Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if mixed != wantMixed {
		t.Errorf("mixed =\n%s\nwant\n%s", mixed, wantMixed)
	}
	if strings.Contains(none, "Compact view") {
		t.Errorf("a reply that described nothing carries the compact footer:\n%s", none)
	}
}

func TestCompactCutsALongReturnShape(t *testing.T) {
	props := map[string]any{}
	for _, name := range []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"} {
		props[name] = map[string]any{"type": "string"}
	}
	tool := upstream.Tool{Name: "wide", Description: "Wide.", InputSchema: obj(nil), OutputSchema: obj(props)}
	f, _ := catalogue.Build("demo", []upstream.Tool{tool}).Lookup("wide")

	line := f.Compact(catalogue.TypeScript)

	shape := strings.SplitN(strings.SplitN(line, " -> ", 2)[1], " - Wide.", 2)[0]
	if len([]rune(shape)) != catalogue.MaxReturnShapeRunes || !strings.HasSuffix(shape, "...") {
		t.Fatalf("return shape = %q (%d runes), want it cut to %d runes with an ellipsis", shape, len([]rune(shape)), catalogue.MaxReturnShapeRunes)
	}
}

func TestStubInFullIsTheSameTextAsStub(t *testing.T) {
	c := compactCatalogue(t)
	for _, name := range compactNames {
		f, _ := c.Lookup(name)
		for _, lang := range []catalogue.Language{catalogue.TypeScript, catalogue.JavaScript, catalogue.Python} {
			if f.StubIn(lang, catalogue.FormatFull) != f.Stub(lang) {
				t.Errorf("%s in %s: StubIn(full) differs from Stub", name, lang)
			}
		}
	}
}

func TestParseStubFormatAcceptsTheTwoFormatsAndNamesTheOthers(t *testing.T) {
	if f, err := catalogue.ParseStubFormat(" Compact "); err != nil || f != catalogue.FormatCompact {
		t.Errorf("ParseStubFormat(Compact) = %q, %v", f, err)
	}
	if _, err := catalogue.ParseStubFormat("tiny"); err == nil || !strings.Contains(err.Error(), `unknown format "tiny": use full or compact`) {
		t.Errorf("ParseStubFormat(tiny) error = %v", err)
	}
}

func TestSearchHitCarriesTheReturnShapeWhenASchemaOrHintDeclaresOne(t *testing.T) {
	c := compactCatalogue(t)
	tests := []struct{ name, query, want string }{
		{"output schema", "list_items", "list_items({ limit?: number; status?: string }) -> { items: { id: number; title?: string }[]; total: number } - List items, optionally filtered by status."},
		{"text hint", "get_report", "get_report({ id: string }) -> text: plain text, one line per section - Fetch a report."},
		{"shape hint", "list_notes", "list_notes({}) -> { notes: [{ id, body }] } - List notes."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := c.Search(tt.query, 1, catalogue.TypeScript).Hits[0].Signature

			if got != tt.want {
				t.Errorf("search %q = %q, want %q", tt.query, got, tt.want)
			}
		})
	}
}

func TestSearchHitOmitsTheReturnShapeWhenNothingDeclaresOne(t *testing.T) {
	c := compactCatalogue(t)

	got := c.Search("find_things", 1, catalogue.TypeScript).Hits[0].Signature

	if want := "find_things({}) - Find things."; got != want {
		t.Errorf("search = %q, want %q", got, want)
	}
}
