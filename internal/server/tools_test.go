package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestServerOffersExactlyThreeTools(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	listed, err := session.ListTools(context.Background(), nil)

	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"describe", "execute", "search"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
}

func TestToolDescriptionsStayWithinTheirSizeBudget(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	listed, err := session.ListTools(context.Background(), nil)

	if err != nil {
		t.Fatal(err)
	}
	descriptions := 0
	for _, tool := range listed.Tools {
		descriptions += len(tool.Description)
	}
	whole, err := json.Marshal(listed.Tools)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("descriptions: %d bytes (budget %d); whole tool list: %d bytes (budget %d)",
		descriptions, server.MaxDescriptionBytes, len(whole), server.MaxToolListBytes)
	if descriptions > server.MaxDescriptionBytes {
		t.Errorf("the three descriptions take %d bytes, over the budget of %d", descriptions, server.MaxDescriptionBytes)
	}
	if len(whole) > server.MaxToolListBytes {
		t.Errorf("the tool list takes %d bytes, over the budget of %d", len(whole), server.MaxToolListBytes)
	}
}

func TestExecuteDescriptionStatesTheScriptContractAndOneWorkedSequence(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	listed, err := session.ListTools(context.Background(), nil)

	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != server.ToolExecute {
			continue
		}
		for _, want := range []string{"body of an async function", "Top-level await and return work", "ONE object", "console.log goes to logs",
			"search({query:", "describe({names:", "execute({code:"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("execute description lacks %q:\n%s", want, tool.Description)
			}
		}
		return
	}
	t.Fatal("the tool list has no execute tool")
}

// executeTool returns the execute tool as a client lists it.
func executeTool(t *testing.T, h *harness) *mcp.Tool {
	t.Helper()
	listed, err := h.connect(t, "").ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == server.ToolExecute {
			return tool
		}
	}
	t.Fatal("the tool list has no execute tool")
	return nil
}

func TestExecuteDescriptionStatesThePythonContractOnlyWhenPythonCanRun(t *testing.T) {
	tests := []struct {
		name      string
		setup     setup
		want      []string
		wantNot   []string
		wantLangs string
	}{
		{"typescript and javascript only", setup{withDeno: true}, []string{"Script rules:", "ONE object"}, []string{"Python", "python", "keyword arguments"}, "[typescript javascript]"},
		{"all three", setup{}, []string{"Script rules:", "ONE object", "Python rules: call each function with keyword arguments", "The last expression or a top-level return is the result; print goes to logs.", `Python: execute({language: "python", code: "`}, nil, "[typescript javascript python]"},
		{"python only", setup{withPython: true}, []string{"Python rules:", "keyword arguments", `3: execute({code: "r = await list_items(status='open')`}, []string{"Script rules:", "ONE object", "console.log", "typescript"}, "[python]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := executeTool(t, start(t, tt.setup))

			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(tool.Description, want) {
					t.Errorf("execute description lacks %q:\n%s", want, tool.Description)
				}
			}
			for _, not := range tt.wantNot {
				if strings.Contains(tool.Description, not) {
					t.Errorf("execute description has %q, which cannot run here:\n%s", not, tool.Description)
				}
			}
			var decoded struct {
				Properties struct {
					Language struct {
						Enum []string `json:"enum"`
					} `json:"language"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(schema, &decoded); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(decoded.Properties.Language.Enum); got != tt.wantLangs {
				t.Errorf("execute language enum = %s, want %s", got, tt.wantLangs)
			}
		})
	}
}

// exampleCode returns the code argument of the example that starts with prefix in the description,
// decoded the way a model's own JSON arguments would be.
func exampleCode(t *testing.T, description, prefix string) string {
	t.Helper()
	_, rest, ok := strings.Cut(description, prefix)
	if !ok {
		t.Fatalf("the description has no example starting %q:\n%s", prefix, description)
	}
	encoded, _, ok := strings.Cut(rest, `"})`)
	if !ok {
		t.Fatalf("the example after %q does not end with \"}):\n%s", prefix, rest)
	}
	var code string
	if err := json.Unmarshal([]byte(`"`+encoded+`"`), &code); err != nil {
		t.Fatalf("the example %q is not a JSON string: %v", encoded, err)
	}
	return code
}

func TestTheExamplesInTheExecuteDescriptionRunAndReturnTheOwner(t *testing.T) {
	h := start(t, setup{withDeno: true, withPython: true})
	session := h.connect(t, "")
	description := executeTool(t, h).Description
	examples := map[string]struct{ language, prefix, want string }{
		"typescript": {"typescript", `3: execute({code: "`, `{"title":"Fix login redirect","owner":"Ann"}`},
		"python":     {"python", `Python: execute({language: "python", code: "`, `"Ann"`},
	}
	for name, ex := range examples {
		t.Run(name, func(t *testing.T) {
			code := exampleCode(t, description, ex.prefix)

			res := call(t, session, server.ToolExecute, map[string]any{"code": code, "language": ex.language})

			if res.IsError || !strings.Contains(text(t, res), `"result":`+ex.want) {
				t.Fatalf("running the example %q gave %s, want result %s", code, text(t, res), ex.want)
			}
		})
	}
}

func TestSearchReturnsMatchingSignaturesAndNeverTheWholeCatalogue(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	one := call(t, session, server.ToolSearch, map[string]any{"query": "user"})
	capped := call(t, session, server.ToolSearch, map[string]any{"query": "tool", "limit": 2})
	listing := call(t, session, server.ToolSearch, map[string]any{"query": ""})

	if got, want := text(t, one), "get_user({ id: number }) - Look up one user by id.\n"; got != want {
		t.Errorf("search user = %q, want %q", got, want)
	}
	if lines := strings.Split(strings.TrimRight(text(t, capped), "\n"), "\n"); len(lines) != 3 || !strings.HasPrefix(lines[2], "Showing 2 of 14 matches.") {
		t.Errorf("search tool with limit 2 =\n%s\nwant two signatures and a paging note", text(t, capped))
	}
	if lines := strings.Split(strings.TrimRight(text(t, listing), "\n"), "\n"); len(lines) != 11 {
		t.Errorf("an empty query returned %d lines, want ten signatures and a paging note", len(lines))
	}
}

func TestDescribeReturnsTheStubInTheRequestedLanguage(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	res := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}, "language": "python"})

	if got := text(t, res); !strings.Contains(got, "async def get_user(*, id: int) -> Any:") {
		t.Fatalf("describe python = %q, want the Python stub", got)
	}
}

func TestSearchAdvertisesAndUsesTheFirstTenDistinctWords(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(listed.Tools, func(tool *mcp.Tool) bool {
		return tool.Name == server.ToolSearch && strings.Contains(tool.Description, "first ten distinct words")
	}) {
		t.Fatal("search does not describe the query word limit")
	}

	const firstNine = "qqaa qqbb qqcc qqdd qqee qqff qqgg qqhh qqii"
	atLimit := searchNames(t, session, "QQAA "+firstNine+" user")
	beyondLimit := searchNames(t, session, firstNine+" qqjj user")

	if atLimit != "get_user" || beyondLimit != "" {
		t.Errorf("tenth word matches = %q, eleventh word matches = %q, want get_user and no matches", atLimit, beyondLimit)
	}
}

func TestSearchAndDescribeAnswerAnUnknownLanguageWithAnError(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	res := call(t, session, server.ToolSearch, map[string]any{"query": "user", "language": "cobol"})

	if !res.IsError {
		t.Fatalf("result = %+v, want an error", res)
	}
}

func TestDescribeWithCompactFormatWritesOneLinePerFunction(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	res := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"list_items", "get_user"}, "format": "compact"})

	want := `// Call these with await and one object argument, for example: await name({ key: value }).
list_items({ labels?: string[]; limit?: number; status?: "open" | "closed" }) -> { items: { id: number; title: string; owner_id?: number; status?: string }[]; total: number } - List items, optionally filtered by status.
get_user({ id: number }) -> unknown - Look up one user by id.
// Compact view. Ask describe for one name with format "full" for argument types and notes.
`
	if got := text(t, res); res.IsError || got != want {
		t.Fatalf("describe compact (error %v) =\n%s\nwant\n%s", res.IsError, got, want)
	}
}

func TestDescribeUsesTheConfiguredFormatUnlessTheCallNamesOne(t *testing.T) {
	h := start(t, setup{stubs: catalogue.FormatCompact})
	session := h.connect(t, "")

	byDefault := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}})
	full := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}, "format": "full"})

	if got := text(t, byDefault); !strings.Contains(got, "get_user({ id: number }) -> unknown - ") || strings.Contains(got, "declare function") {
		t.Errorf("describe with compact stubs configured =\n%s\nwant the compact line", got)
	}
	if got := text(t, full); !strings.Contains(got, "declare function get_user(args: GetUserArgs): Promise<unknown>;") {
		t.Errorf("describe with format full =\n%s\nwant the full stub", got)
	}
}

// The tool schema lists the two formats as an enum, so the MCP layer refuses anything else before
// describe runs.
func TestDescribeRefusesAnUnknownFormatAndNamesTheChoices(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")

	res := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}, "format": "tiny"})

	if got := text(t, res); !res.IsError || !strings.Contains(got, "tiny does not equal any of: [full compact]") {
		t.Fatalf("describe with format tiny = %q (error %v), want an error naming full and compact", got, res.IsError)
	}
}

func TestDescribeShowsAHintForAFunctionWithoutAnOutputSchema(t *testing.T) {
	hints, err := catalogue.ParseHints([]byte("functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n    note: Pass the id as a number.\n"))
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, setup{hints: hints})
	session := h.connect(t, "")

	full := text(t, call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}}))
	compact := text(t, call(t, session, server.ToolDescribe, map[string]any{"names": []string{"get_user"}, "format": "compact"}))

	for _, want := range []string{" * Returns: json: { id, name }\n", " * Note: Pass the id as a number.\n"} {
		if !strings.Contains(full, want) {
			t.Errorf("full stub lacks %q:\n%s", want, full)
		}
	}
	if !strings.Contains(compact, "get_user({ id: number }) -> json: { id, name } - ") {
		t.Errorf("compact line lacks the hint's shape:\n%s", compact)
	}
}

func TestSetToolsWarnsOnceAboutHintsThatMatchNoFunctionAndAgainWhenTheListChanges(t *testing.T) {
	hints, err := catalogue.ParseHints([]byte("functions:\n  gone_tool:\n    returns: x\n  \"filler_*\":\n    returns: y\n"))
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, setup{hints: hints})

	h.srv.SetTools(h.tools) // the same list again: nothing new to say
	h.srv.SetTools(h.tools[:0])

	lines := h.logs.linesWithMsg(t, "hints match no function")
	if len(lines) != 2 {
		t.Fatalf("got %d warnings, want 2 (first load, then the list that lost every filler tool): %v", len(lines), lines)
	}
	if got := fmt.Sprint(lines[0]["patterns"]); got != "[gone_tool]" {
		t.Errorf("first warning patterns = %s, want [gone_tool]", got)
	}
	if got := fmt.Sprint(lines[1]["patterns"]); got != "[filler_* gone_tool]" {
		t.Errorf("second warning patterns = %s, want [filler_* gone_tool]", got)
	}
}

// noCaller stands in for the upstream where a test builds a server that never calls it.
type noCaller struct{}

func (noCaller) CallTool(context.Context, string, json.RawMessage) (upstream.Result, error) {
	return upstream.Result{}, errors.New("no upstream in this test")
}

func TestNewRefusesAnUnknownDefaultStubFormat(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	opts := server.Options{
		UpstreamName: "fake", Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: catalogue.TypeScript,
		Filter: filter, MaxConcurrent: 1, Caller: noCaller{}, Executor: unavailable{}, Stubs: "tiny",
	}

	_, err = server.New(opts, nil)

	if err == nil || !strings.Contains(err.Error(), `Stubs: unknown format "tiny": use full or compact`) {
		t.Fatalf("New error = %v, want the stubs value named", err)
	}
}
