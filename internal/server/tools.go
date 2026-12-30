package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Names reserved for built-in MCP tools.
const (
	ToolSearch   = "search"
	ToolDescribe = "describe"
	ToolExecute  = "execute"
	ToolStatus   = "status"
)

// Clients that send the full tool list use tokens for these descriptions and schemas each time.
// See MaxDescriptionBytes and MaxToolListBytes, which a test enforces for the longest
// case, a server that runs all three languages. Keep each sentence concrete, and put the one
// worked example in the execute description, where the model is about to write a script.
const (
	searchDescription = `Find functions by keyword. Get up to 25 one-line signatures, with no full catalogue listing.`

	describeDescription = `Show the full definition of functions found by search: arguments, return values and notes. Pass the names exactly as search printed them (10 at most).`

	executeIntro = `Run one short script that calls functions and returns only the value you return, so big results never reach you.`

	// executeScriptRules is the contract of a TypeScript or JavaScript script.
	executeScriptRules = `Script rules: write the body of an async function. Top-level await and return work. Each function is a global that takes ONE object, like await list_items({status: "open"}). console.log goes to logs, not the result.`

	// executePythonRules is the contract of a Python script, in two sentences.
	executePythonRules = `Python rules: call each function with keyword arguments, like await list_items(status="open"). The last expression or a top-level return is the result; print goes to logs.`

	// statusDescription is the optional status tool's whole text for the model. It is not part of
	// the three descriptions MaxDescriptionBytes bounds: see MaxStatusToolBytes.
	statusDescription = `Show whether each upstream answers and how many script slots are in use. No arguments.`

	executeNoState = `Nothing is kept between runs.`

	executeHandleReuse = `Use store_result to keep the result for a later script.`

	executeReply = `The reply has ok, result, logs, error (type, message, line, retry), calls, warnings, and flags when the result or logs were cut. If ok is false, fix the script using error, or rerun it if retry is now or later.`

	// executeCallErrorScript and executeCallErrorPython say how a script reads why a call failed.
	// Monty gives an exception no attributes, so Python reads it through a function; see runner.py.
	executeCallErrorScript = `A failed call throws an Error with .kind and .retry`
	executeCallErrorPython = `call_error_info(e) gives a failed call's kind and retry`

	// executeScriptExample and executePythonExample are the code argument of the worked example.
	// A test runs both against the bundled fake, so that the examples in the description work.
	executeScriptExample = `const r = await list_items({status: 'open'}); const u = await get_user({id: r.items[0].owner_id}); return {title: r.items[0].title, owner: u.name};`
	executePythonExample = `r = await list_items(status='open')\nu = await get_user(id=r['items'][0]['owner_id'])\nu['name']`
)

// Size budgets for what reaches the model before it has used any tool. They hold for a server
// that runs TypeScript, JavaScript and Python, which is the longest the text gets.
const (
	// MaxDescriptionBytes bounds the three tool descriptions together.
	MaxDescriptionBytes = 1550
	// MaxToolListBytes bounds the default tools/list reply, including names, descriptions and
	// input schemas.
	MaxToolListBytes = 2880
	// MaxStatusToolBytes bounds what the optional status tool adds to the tools/list reply: its
	// name, description, annotation and empty schema. A server with Options.StatusTool set may
	// reach MaxToolListBytes plus this, and the three descriptions stay inside MaxDescriptionBytes
	// beside it.
	MaxStatusToolBytes = 240
)

// Names of the properties the tool schemas share.
const (
	propType        = "type"
	propLanguage    = "language"
	propFormat      = "format"
	propDescription = "description"
	jsonString      = "string"
)

type searchInput struct {
	Query    string `json:"query"`
	Limit    int    `json:"limit,omitempty"`
	Language string `json:"language,omitempty"`
}

type describeInput struct {
	Names    []string `json:"names"`
	Language string   `json:"language,omitempty"`
	Format   string   `json:"format,omitempty"`
}

type executeInput struct {
	Code        *string         `json:"code,omitempty"`
	Language    string          `json:"language,omitempty"`
	Script      *string         `json:"script,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	StoreResult bool            `json:"store_result,omitempty"`
	asTool      bool
}

// languageSchema is the optional language argument, limited to langs.
func languageSchema(description string, langs ...catalogue.Language) map[string]any {
	values := make([]any, len(langs))
	for i, l := range langs {
		values[i] = string(l)
	}
	schema := property(jsonString, description)
	schema["enum"] = values
	return schema
}

// formatSchema is the optional format argument of describe.
func formatSchema(def catalogue.StubFormat) map[string]any {
	schema := property(jsonString, fmt.Sprintf("Compact is one line each; default %s.", def))
	schema["enum"] = []any{string(catalogue.FormatFull), string(catalogue.FormatCompact)}
	return schema
}

// property is one schema property of the given JSON type.
func property(typ, description string) map[string]any {
	return map[string]any{propType: typ, propDescription: description}
}

func withItems(schema map[string]any, itemType string) map[string]any {
	schema["items"] = map[string]any{propType: itemType}
	return schema
}

func objectSchema(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{propType: "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func searchTool(def catalogue.Language, langs []catalogue.Language, saved, scriptTools bool) *mcp.Tool {
	description := searchDescription
	if saved {
		description = "Find saved recipes and functions by task keywords (up to 25 matches). Use describe for options, then execute a saved recipe with script and arguments."
	}
	description += " Uses the first ten distinct words."
	if scriptTools {
		description += " " + scriptToolNote
	}
	return &mcp.Tool{
		Name:        ToolSearch,
		Description: description,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: objectSchema(map[string]any{
			"query":      property(jsonString, `Keywords for what you need. Empty lists functions alphabetically.`),
			"limit":      property("integer", "Most results; default 10, at most 25."),
			propLanguage: languageSchema(fmt.Sprintf("How signatures are written; default %s.", def), langs...),
		}, "query"),
	}
}

func describeTool(def catalogue.Language, langs []catalogue.Language, stubs catalogue.StubFormat) *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolDescribe,
		Description: describeDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: objectSchema(map[string]any{
			"names":      withItems(property("array", "Function names from search."), jsonString),
			propLanguage: languageSchema(fmt.Sprintf("How definitions are written; default %s.", def), langs...),
			propFormat:   formatSchema(stubs),
		}, "names"),
	}
}

// statusTool is the optional tool that reports the health of the upstreams and the script slots.
// It takes no arguments, so its schema is the empty object.
func statusTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        ToolStatus,
		Description: statusDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: objectSchema(map[string]any{}),
	}
}

// executeTool describes execute for one profile. The saved script inputs stay in the schema for as
// long as the profile has a library, so a client holding a stale tool list is told that a script
// is unavailable. The description mentions them only while savedRun says that one can run.
func executeTool(def catalogue.Language, langs []catalogue.Language, library, savedRun, handles, scriptTools bool) *mcp.Tool {
	description := executeDescription(langs)
	props := map[string]any{
		"code":       property(jsonString, "The script body."),
		propLanguage: languageSchema(fmt.Sprintf("Script language; default %s.", def), langs...),
	}
	required := []string{"code"}
	if savedRun {
		description += "\nSaved: use script + arguments."
	}
	if library {
		props["script"] = property(jsonString, "Saved script name, instead of code and language.")
		props["arguments"] = property("object", "Inputs for the saved script.")
		required = nil
	}
	if handles {
		description = strings.Replace(description, executeNoState, executeHandleReuse, 1)
		props["store_result"] = property("boolean", "Return only a private result handle and its type and size.")
	}
	if scriptTools {
		description += "\n" + scriptToolNote
	}
	return &mcp.Tool{
		Name:        ToolExecute,
		Description: description,
		InputSchema: objectSchema(props, required...),
	}
}

// executeDescription writes the execute tool's text for the languages that can run: the rules of
// each language that can, and no word about one that cannot. Python is the only one with a
// second contract, so it gets its own rules and example when it runs.
func executeDescription(langs []catalogue.Language) string {
	hasScript := slices.Contains(langs, catalogue.TypeScript) || slices.Contains(langs, catalogue.JavaScript)
	hasPython := slices.Contains(langs, catalogue.Python)
	var rules []string
	if hasScript {
		rules = append(rules, executeScriptRules)
	}
	if hasPython {
		rules = append(rules, executePythonRules)
	}
	rules[len(rules)-1] += " " + executeNoState

	// The examples are JSON string contents, escaped already, so they are joined as they are.
	const exampleHead = `Example. 1: search({query: "open items owner"}). 2: describe({names: ["list_items", "get_user"]}). 3: execute({code: "`
	workflow := exampleHead + executeScriptExample + `"}).`
	switch {
	case hasScript && hasPython:
		workflow += ` Python: execute({language: "python", code: "` + executePythonExample + `"}).`
	case hasPython:
		workflow = exampleHead + executePythonExample + `"}).`
	}
	return strings.Join(append(append([]string{executeIntro}, rules...), workflow, executeReply+" "+callErrorNote(hasScript, hasPython)), "\n")
}

// callErrorNote is the sentence on reading why a call failed, for the languages that can run.
func callErrorNote(hasScript, hasPython bool) string {
	switch {
	case hasScript && hasPython:
		return executeCallErrorScript + " (Python: call_error_info(e))."
	case hasPython:
		return executeCallErrorPython + "."
	}
	return executeCallErrorScript + "."
}

// LanguageError explains why def cannot be the server's default language when only langs run.
func LanguageError(def catalogue.Language, langs []catalogue.Language) error {
	if slices.Contains(langs, def) {
		return nil
	}
	return fmt.Errorf("default_language %q cannot run scripts here; this server runs %s", def, languageList(langs))
}

// languageList names langs for a message: "typescript, javascript" or "nothing".
func languageList(langs []catalogue.Language) string {
	if len(langs) == 0 {
		return "no language"
	}
	names := make([]string, len(langs))
	for i, l := range langs {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}

// runnerLanguage converts a catalogue language to the runner's.
func runnerLanguage(lang catalogue.Language) runner.Language { return runner.Language(lang) }

func (p *profile) profileSearchTool(v *view) *mcp.Tool {
	return searchTool(p.cfg.DefaultLanguage, p.srv.opts.Languages, len(v.scripts) > len(v.scriptTools), len(v.scriptTools) > 0)
}

func (p *profile) profileExecuteTool(v *view) *mcp.Tool {
	tool := executeTool(p.cfg.DefaultLanguage, p.srv.opts.Languages, p.hasLibrary(), len(v.scripts) > 0, p.cfg.ResultHandles, len(v.scriptTools) > 0)
	if p.cfg.ResultHandles && !v.handleRead {
		tool.Description = strings.Replace(tool.Description, " "+executeHandleReuse, "", 1)
	}
	return tool
}

func (p *profile) syncCoreTools(previous, next *view) {
	hasScriptTools := len(next.scriptTools) > 0
	toolNoteChanged := previous == nil || hasScriptTools != (len(previous.scriptTools) > 0)
	if toolNoteChanged || (len(next.scripts) > 0) != (len(previous.scripts) > 0) {
		mcp.AddTool(p.mcp, p.profileExecuteTool(next), p.execute)
	}
	if toolNoteChanged || (len(next.scripts) > len(next.scriptTools)) != (len(previous.scripts) > len(previous.scriptTools)) {
		mcp.AddTool(p.mcp, p.profileSearchTool(next), p.search)
	}
}
