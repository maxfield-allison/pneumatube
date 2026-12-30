package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

// Mode is one way of giving the model its tools.
type Mode string

// The modes. The code modes differ only in the script language the server defaults to.
const (
	ModePlain          Mode = "plain"
	ModeCodeTypeScript Mode = "code-typescript"
	ModeCodeJavaScript Mode = "code-javascript"
	ModeCodePython     Mode = "code-python"
)

// AllModes lists every mode in the order a report shows them.
func AllModes() []Mode {
	return []Mode{ModePlain, ModeCodeTypeScript, ModeCodeJavaScript, ModeCodePython}
}

// ParseMode reads a mode name.
func ParseMode(name string) (Mode, error) {
	for _, m := range AllModes() {
		if string(m) == name {
			return m, nil
		}
	}
	names := make([]string, 0, len(AllModes()))
	for _, m := range AllModes() {
		names = append(names, string(m))
	}
	return "", fmt.Errorf("unknown mode %q; use %s", name, strings.Join(names, ", "))
}

// Language returns the script language of a code mode, and false for plain.
func (m Mode) Language() (catalogue.Language, bool) {
	switch m {
	case ModeCodeTypeScript:
		return catalogue.TypeScript, true
	case ModeCodeJavaScript:
		return catalogue.JavaScript, true
	case ModeCodePython:
		return catalogue.Python, true
	case ModePlain:
		return "", false
	}
	return "", false
}

// Offer says how many tools a run was given of how many the policy leaves visible.
type Offer struct {
	Offered int
	Visible int
	// SkippedName counts visible tools left out because their names cannot be a function name
	// in the chat API (letters, digits, '_' and '-', at most 64 bytes).
	SkippedName int
}

// CallResult is what one tool call returns to the model.
type CallResult struct {
	Text    string
	IsError bool
	// Repair is true when the call was a script that failed, which the model must correct and run again.
	Repair bool
}

// Backend gives a model its tools and carries out the calls it makes.
type Backend interface {
	Mode() Mode
	// Tools returns the tools to offer for a task.
	Tools(task Task) ([]ToolDef, Offer)
	// Call runs one tool call. Its arguments are a valid JSON object.
	Call(ctx context.Context, tool string, args json.RawMessage) CallResult
}

// functionNamePattern is what the chat API accepts as a function name.
var functionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// PlainBackend offers the upstream's visible tools as they are and calls the upstream directly.
type PlainBackend struct {
	caller   dispatch.Caller
	funcs    []catalogue.Function // visible, in tool-name order
	byTool   map[string]catalogue.Function
	maxTools int
}

// NewPlainBackend offers the functions of visible, at most maxTools of them to a run.
func NewPlainBackend(visible *catalogue.Catalogue, caller dispatch.Caller, maxTools int) *PlainBackend {
	funcs := append([]catalogue.Function(nil), visible.Functions()...)
	sort.Slice(funcs, func(i, j int) bool { return funcs[i].Tool < funcs[j].Tool })
	byTool := make(map[string]catalogue.Function, len(funcs))
	for _, fn := range funcs {
		byTool[fn.Tool] = fn
	}
	return &PlainBackend{caller: caller, funcs: funcs, byTool: byTool, maxTools: maxTools}
}

// Mode returns ModePlain.
func (b *PlainBackend) Mode() Mode { return ModePlain }

// CheckTasks reports each task that names a tool the policy hides or the upstream lacks, or that
// names more tools than a plain run can be offered. Such a task could not pass in plain mode.
func (b *PlainBackend) CheckTasks(tasks []Task) error {
	var problems []error
	for _, task := range tasks {
		for _, name := range task.Tools {
			if _, ok := b.byTool[name]; !ok {
				problems = append(problems, fmt.Errorf("task %q: tools: %q is not a visible upstream tool", task.ID, name))
			} else if !functionNamePattern.MatchString(name) {
				problems = append(problems, fmt.Errorf("task %q: tools: %q cannot be offered as a function name in the chat API", task.ID, name))
			}
		}
		if len(task.Tools) > b.maxTools {
			problems = append(problems, fmt.Errorf("task %q: tools: lists %d tools and --plain-max-tools is %d", task.ID, len(task.Tools), b.maxTools))
		}
	}
	return errors.Join(problems...)
}

// Tools offers the task's own tools first and fills the rest in name order up to the limit.
func (b *PlainBackend) Tools(task Task) ([]ToolDef, Offer) {
	offer := Offer{Visible: len(b.funcs)}
	chosen := map[string]bool{}
	var defs []ToolDef
	add := func(fn catalogue.Function) {
		if chosen[fn.Tool] || len(defs) >= b.maxTools {
			return
		}
		if !functionNamePattern.MatchString(fn.Tool) {
			return
		}
		chosen[fn.Tool] = true
		defs = append(defs, ToolDef{Name: fn.Tool, Description: fn.Description, Parameters: fn.InputSchema})
	}
	for _, name := range task.Tools {
		if fn, ok := b.byTool[name]; ok {
			add(fn)
		}
	}
	for _, fn := range b.funcs {
		add(fn)
	}
	for _, fn := range b.funcs {
		if !functionNamePattern.MatchString(fn.Tool) {
			offer.SkippedName++
		}
	}
	offer.Offered = len(defs)
	return defs, offer
}

// Call makes the upstream call and turns the result into the text a model would be handed.
func (b *PlainBackend) Call(ctx context.Context, tool string, args json.RawMessage) CallResult {
	fn, ok := b.byTool[tool]
	if !ok {
		return CallResult{Text: fmt.Sprintf("error: there is no tool named %q", tool), IsError: true}
	}
	res, err := b.caller.CallTool(ctx, fn.Tool, args)
	if err != nil {
		return CallResult{Text: "error: " + err.Error(), IsError: true}
	}
	return CallResult{Text: valueText(res)}
}

// valueText writes an upstream result the way a plain tool-calling client would hand it to a
// model: text as text, anything else as compact JSON.
func valueText(res upstream.Result) string {
	if res.Kind == upstream.KindText {
		var text string
		if err := json.Unmarshal(res.Value, &text); err == nil {
			return text
		}
	}
	return string(res.Value)
}

// CodeBackend offers the tools a Pneumatube server advertises, and answers each
// call through that server, in process.
type CodeBackend struct {
	mode   Mode
	client *mcp.ClientSession
	server *mcp.ServerSession
	tools  []ToolDef
	// visible is the number of functions a script can call.
	visible int
}

// NewCodeBackend connects to srv over an in-memory transport and reads the tools it advertises.
// visible is the number of upstream functions behind them. The caller must Close the backend.
func NewCodeBackend(ctx context.Context, mode Mode, srv *mcp.Server, visible int) (*CodeBackend, error) {
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(ctx, serverEnd, nil)
	if err != nil {
		return nil, fmt.Errorf("starting the in-process server: %w", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "pneumatube-bench", Version: version.Version}, nil)
	clientSession, err := client.Connect(ctx, clientEnd, nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("connecting to the in-process server: %w", err), serverSession.Close())
	}
	b := &CodeBackend{mode: mode, client: clientSession, server: serverSession, visible: visible}
	for tool, err := range clientSession.Tools(ctx, nil) {
		if err != nil {
			return nil, errors.Join(fmt.Errorf("listing the in-process server's tools: %w", err), b.Close())
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("encoding the schema of %s: %w", tool.Name, err), b.Close())
		}
		b.tools = append(b.tools, ToolDef{Name: tool.Name, Description: tool.Description, Parameters: schema})
	}
	return b, nil
}

// Mode returns the code mode this backend was built for.
func (b *CodeBackend) Mode() Mode { return b.mode }

// Instructions returns the instructions from the MCP initialize result.
func (b *CodeBackend) Instructions() string { return b.client.InitializeResult().Instructions }

// Tools returns the advertised tools; the task makes no difference.
func (b *CodeBackend) Tools(Task) ([]ToolDef, Offer) {
	return b.tools, Offer{Offered: len(b.tools), Visible: b.visible}
}

// executeTool is the tool whose failures count as repair attempts.
const executeTool = "execute"

// Call makes the tool call on the in-process server. The model is handed the text content, which
// is what a client that reads only the content sees.
func (b *CodeBackend) Call(ctx context.Context, tool string, args json.RawMessage) CallResult {
	res, err := b.client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return CallResult{Text: "error: " + err.Error(), IsError: true, Repair: tool == executeTool}
	}
	var parts []string
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return CallResult{Text: strings.Join(parts, "\n"), IsError: res.IsError, Repair: tool == executeTool && res.IsError}
}

// Close ends the in-process session.
func (b *CodeBackend) Close() error {
	return errors.Join(b.client.Close(), b.server.Wait())
}
