package catalogue_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestParseHintsReadsEveryField(t *testing.T) {
	h, err := catalogue.ParseHints([]byte(`functions:
  get_report:
    returns: plain text, one line per section
    kind: text
    example: "Totals: 4"
    note: Not JSON.
`))

	if err != nil {
		t.Fatal(err)
	}
	got, ok := h.For("get_report")
	want := catalogue.Hint{Returns: "plain text, one line per section", Kind: catalogue.KindText, Example: "Totals: 4", Note: "Not JSON."}
	if !ok || got != want {
		t.Fatalf("hint = %+v (found %v), want %+v", got, ok, want)
	}
	if h.Len() != 1 {
		t.Errorf("Len = %d, want 1", h.Len())
	}
}

func TestParseHintsRefusesAFileThatCannotBeUsedAndNamesTheProblem(t *testing.T) {
	tests := []struct {
		name string
		file string
		want string
	}{
		{"an empty file", "", "the file is empty"},
		{"no functions key", "other: 1\n", "field other not found"},
		{"an empty functions mapping", "functions: {}\n", "no entries"},
		{"not YAML", "functions: [unclosed\n", "not valid"},
		{"a misspelled field", "functions:\n  a_tool:\n    return: text\n", "field return not found"},
		{"an entry with no fields", "functions:\n  a_tool:\n", `functions."a_tool": the entry is empty`},
		{"an entry of empty strings", "functions:\n  a_tool:\n    returns: \"\"\n", `functions."a_tool": the entry is empty`},
		{"an unknown kind", "functions:\n  a_tool:\n    returns: x\n    kind: xml\n", `kind "xml" must be text, json or object`},
		{"a kind with no returns", "functions:\n  a_tool:\n    kind: text\n    note: x\n", "kind needs a \"returns\" line"},
		{"a returns over the limit", "functions:\n  a_tool:\n    returns: " + strings.Repeat("x", catalogue.MaxHintReturnsRunes+1) + "\n", "returns is 161 characters; the most is 160"},
		{"an example over the limit", "functions:\n  a_tool:\n    returns: x\n    example: " + strings.Repeat("x", catalogue.MaxHintExampleRunes+1) + "\n", "example is 161 characters; the most is 160"},
		{"a note over the limit", "functions:\n  a_tool:\n    returns: x\n    note: " + strings.Repeat("x", catalogue.MaxHintNoteRunes+1) + "\n", "note is 201 characters; the most is 200"},
		{"a note on two lines", "functions:\n  a_tool:\n    returns: x\n    note: \"one\\ntwo\"\n", "note must be one line"},
		{"a malformed pattern", "functions:\n  \"a_[tool\":\n    returns: x\n", "the key is not a valid pattern"},
		{"a key with a space", "functions:\n  \"a tool\":\n    returns: x\n", "no spaces"},
		{"a key written twice", "functions:\n  a_tool:\n    returns: x\n  a_tool:\n    returns: y\n", "already defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, err := catalogue.ParseHints([]byte(tt.file))

			if err == nil || h != nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ParseHints = %v, %v; want an error containing %q", h, err, tt.want)
			}
		})
	}
}

func TestParseHintsReportsEveryBadEntryTogether(t *testing.T) {
	_, err := catalogue.ParseHints([]byte("functions:\n  one:\n    returns: x\n    kind: xml\n  two:\n    returns: y\n    kind: yaml\n"))

	if err == nil || !strings.Contains(err.Error(), `functions."one"`) || !strings.Contains(err.Error(), `functions."two"`) {
		t.Fatalf("error = %v, want both entries named", err)
	}
}

func TestParseHintsAcceptsTextAtItsLimits(t *testing.T) {
	file := "functions:\n  a_tool:\n    returns: " + strings.Repeat("r", catalogue.MaxHintReturnsRunes) +
		"\n    example: " + strings.Repeat("e", catalogue.MaxHintExampleRunes) +
		"\n    note: " + strings.Repeat("n", catalogue.MaxHintNoteRunes) + "\n"

	if _, err := catalogue.ParseHints([]byte(file)); err != nil {
		t.Fatalf("a hint at every limit was refused: %v", err)
	}
}

func TestHintsForPrefersTheMostSpecificKeyWhateverTheFileOrder(t *testing.T) {
	forward := "functions:\n  \"*\":\n    returns: any\n  \"list_*\":\n    returns: list\n  \"list_vm*\":\n    returns: vm list\n  list_vms:\n    returns: exact\n"
	backward := "functions:\n  list_vms:\n    returns: exact\n  \"list_vm*\":\n    returns: vm list\n  \"list_*\":\n    returns: list\n  \"*\":\n    returns: any\n"
	tests := []struct{ name, want string }{
		{"list_vms", "exact"}, {"list_vm_snapshots", "vm list"}, {"list_nodes", "list"}, {"get_user", "any"},
	}
	for _, file := range []string{forward, backward} {
		h, err := catalogue.ParseHints([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range tests {
			if got, _ := h.For(tt.name); got.Returns != tt.want {
				t.Errorf("hint for %s = %q, want %q", tt.name, got.Returns, tt.want)
			}
		}
	}
}

func TestNilHintsHoldNothing(t *testing.T) {
	var h *catalogue.Hints

	if _, ok := h.For("anything"); ok || h.Len() != 0 {
		t.Fatalf("a nil Hints answered a lookup or has a length")
	}
}

func TestUnmatchedHintsListsKeysThatNameNoFunction(t *testing.T) {
	h, err := catalogue.ParseHints([]byte("functions:\n  get_user:\n    returns: x\n  gone_tool:\n    returns: x\n  \"list_z*\":\n    returns: x\n  \"list_*\":\n    returns: x\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := catalogue.Build("demo", []upstream.Tool{simpleTool("get_user", ""), simpleTool("list_items", "")})

	got := c.UnmatchedHints(h)

	if want := "gone_tool, list_z*"; strings.Join(got, ", ") != want {
		t.Fatalf("unmatched = %v, want %s", got, want)
	}
}

// hinted builds a catalogue of one tool and applies the hint file to it.
func hinted(t *testing.T, tool upstream.Tool, file string) *catalogue.Function {
	t.Helper()
	h, err := catalogue.ParseHints([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	f, ok := catalogue.Build("demo", []upstream.Tool{tool}).WithHints(h).Lookup(tool.Name)
	if !ok {
		t.Fatalf("no function %s", tool.Name)
	}
	return &f
}

const reportHint = `functions:
  get_report:
    returns: plain text, one line per section
    kind: text
    example: "Totals: 4"
    note: Not JSON.
`

func reportTool() upstream.Tool {
	return upstream.Tool{Name: "get_report", Description: "Fetch a report.", InputSchema: obj(map[string]any{"id": str("Report id.")}, "id")}
}

func TestStubTypesATextHintAsAStringInEveryLanguage(t *testing.T) {
	f := hinted(t, reportTool(), reportHint)

	tests := []struct {
		lang catalogue.Language
		want string
	}{
		{catalogue.TypeScript, `interface GetReportArgs {
  /** Report id. */
  id: string;
}

/**
 * Fetch a report.
 * Returns: text: plain text, one line per section
 * Example: Totals: 4
 * Note: Not JSON.
 */
declare function get_report(args: GetReportArgs): Promise<string>;
`},
		{catalogue.JavaScript, `/**
 * Fetch a report.
 * Returns: text: plain text, one line per section
 * Example: Totals: 4
 * Note: Not JSON.
 * @param {object} args
 * @param {string} args.id - Report id.
 * @returns {Promise<string>}
 */
async function get_report(args) {}
`},
		{catalogue.Python, `async def get_report(*, id: str) -> str:
    """Fetch a report.

    Args:
        id: Report id.

    Returns:
        text: plain text, one line per section

    Example: Totals: 4
    Note: Not JSON.
    """
`},
	}
	for _, tt := range tests {
		t.Run(string(tt.lang), func(t *testing.T) {
			if got := f.Stub(tt.lang); got != tt.want {
				t.Errorf("stub =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestStubKeepsTheGenericTypeForAJSONHintAndPrintsItsShape(t *testing.T) {
	tool := upstream.Tool{Name: "get_report", Description: "Fetch a report.", InputSchema: obj(map[string]any{})}
	f := hinted(t, tool, "functions:\n  get_report:\n    returns: \"{ rows: [{ id, name }] }\"\n    kind: json\n")

	ts, py := f.Stub(catalogue.TypeScript), f.Stub(catalogue.Python)

	if !strings.Contains(ts, "Promise<unknown>") || !strings.Contains(ts, " * Returns: json: { rows: [{ id, name }] }\n") {
		t.Errorf("TypeScript stub =\n%s\nwant Promise<unknown> and the shape in the comment", ts)
	}
	if !strings.Contains(py, "-> Any:") || !strings.Contains(py, "Returns:\n        json: { rows: [{ id, name }] }\n") {
		t.Errorf("Python stub =\n%s\nwant -> Any and the shape under Returns", py)
	}
}

func TestStubLetsTheOutputSchemaWinAndStillAddsExampleAndNote(t *testing.T) {
	tool := upstream.Tool{
		Name: "get_report", Description: "Fetch a report.", InputSchema: obj(map[string]any{}),
		OutputSchema: obj(map[string]any{"total": map[string]any{"type": "integer"}}, "total"),
	}
	f := hinted(t, tool, reportHint)

	ts, py := f.Stub(catalogue.TypeScript), f.Stub(catalogue.Python)

	wantTS := `interface GetReportResult {
  total: number;
}

/**
 * Fetch a report.
 * Example: Totals: 4
 * Note: Not JSON.
 */
declare function get_report(args: GetReportArgs): Promise<GetReportResult>;
`
	if !strings.HasSuffix(ts, wantTS) {
		t.Errorf("TypeScript stub =\n%s\nwant it to end with\n%s", ts, wantTS)
	}
	if strings.Contains(ts, "plain text") || strings.Contains(py, "plain text") || strings.Contains(py, "-> str") {
		t.Errorf("the hint's shape or kind overrode the output schema:\n%s\n%s", ts, py)
	}
	if !strings.Contains(py, "Returns:\n        {total: int}\n\n    Example: Totals: 4\n    Note: Not JSON.\n") {
		t.Errorf("Python stub =\n%s\nwant the schema shape, then the example and note", py)
	}
}

func TestStubSaysTheReturnShapeIsUndeclaredWhenThereIsNeitherSchemaNorHint(t *testing.T) {
	tool := upstream.Tool{Name: "find_things", Description: "Find things.", InputSchema: obj(map[string]any{})}
	f := hinted(t, tool, "functions:\n  other_tool:\n    returns: x\n")

	ts, js := f.Stub(catalogue.TypeScript), f.Stub(catalogue.JavaScript)

	const line = "Returns: shape not declared; return a small slice first to see it."
	if !strings.Contains(ts, " * "+line+"\n") || !strings.Contains(js, " * "+line+"\n") {
		t.Fatalf("stubs lack the undeclared line:\n%s\n%s", ts, js)
	}
}

func TestStubKeepsAHostileHintInsideItsComment(t *testing.T) {
	file := "functions:\n  get_report:\n    returns: \"ends */ declare function evil(): void;\"\n    note: 'triple \"\"\" and \\ end\"'\n"
	f := hinted(t, reportTool(), file)

	ts, js, py := f.Stub(catalogue.TypeScript), f.Stub(catalogue.JavaScript), f.Stub(catalogue.Python)

	if strings.Contains(ts, "*/ declare") || strings.Contains(js, "*/ declare") {
		t.Errorf("a hint closed the comment early:\n%s\n%s", ts, js)
	}
	if strings.Contains(py, `""" and`) || !strings.Contains(py, `\"\"\" and`) {
		t.Errorf("Python stub does not escape the triple quote:\n%s", py)
	}
}

func TestWithHintsLeavesNamesAndTheOriginalCatalogueAlone(t *testing.T) {
	original := catalogue.Build("demo", []upstream.Tool{reportTool(), simpleTool("find_things", "Find things.")})
	h, err := catalogue.ParseHints([]byte(reportHint))
	if err != nil {
		t.Fatal(err)
	}

	hintedCat := original.WithHints(h)

	if got, want := strings.Join(functionNames(hintedCat), ","), "find_things,get_report"; got != want {
		t.Errorf("names = %s, want %s", got, want)
	}
	before, _ := original.Lookup("get_report")
	after, _ := hintedCat.Lookup("get_report")
	other, _ := hintedCat.Lookup("find_things")
	if before.Hint != nil || after.Hint == nil || other.Hint != nil {
		t.Errorf("hints: original %v, hinted %v, unrelated %v; want nil, set, nil", before.Hint, after.Hint, other.Hint)
	}
}
