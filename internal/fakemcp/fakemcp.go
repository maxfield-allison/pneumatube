// Package fakemcp is a small MCP server for tests and demonstrations. It is built with the same
// SDK the client uses and speaks streamable HTTP, so a test exercises the real transport.
//
// It offers generic tools with varied schemas: structured output, JSON returned as text, plain
// text, a tool error, a slow tool, a tool that needs its name adjusted, a tool whose name is a
// reserved word, and enough filler tools to spill over one list page. The data is invented.
package fakemcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultPageSize is the page size of the fake's tool list, chosen so that the catalogue spans
// several pages.
const DefaultPageSize = 5

// fillerTools is how many trivial tools are added after the named ones.
const fillerTools = 12

// defaultSlowMS is how long slow_tool sleeps when asked for nothing: longer than any sensible
// per-call timeout in a test.
const defaultSlowMS = 30_000

// Options configures the fake.
type Options struct {
	// PageSize is the number of tools per list page; zero means DefaultPageSize.
	PageSize int
	// ProxmoxInventory adds the synthetic read-only inventory tools.
	ProxmoxInventory bool
	// Chain adds the ten dependent lookups of the chain fixture (chain.go).
	Chain bool
	// ChainPad, with Chain, gives each chain record about this many bytes of recent events.
	ChainPad int
	// ExtraTools adds this many tools of other invented systems (catalogue.go).
	ExtraTools int
	// ChatCatalogue gives every fixture a chat-compatible name and labels the simulated
	// writes as read-only so a benchmark can offer the whole invented catalogue.
	ChatCatalogue bool
}

// ChainCatalogueSize is how many tools the fake lists with Chain set and nothing else added.
const ChainCatalogueSize = 30

// item is the fake's data model for list_items.
type item struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	OwnerID int    `json:"owner_id"`
	Status  string `json:"status"`
}

const (
	statusOpen   = "open"
	statusClosed = "closed"
)

var items = []item{
	{ID: 1, Title: "Fix login redirect", OwnerID: 7, Status: statusOpen},
	{ID: 2, Title: "Add CSV export", OwnerID: 8, Status: statusClosed},
	{ID: 3, Title: "Update the guide", OwnerID: 7, Status: statusOpen},
}

var users = map[int]string{7: "Ann", 8: "Bo"}

// NewServer builds the fake MCP server.
func NewServer(opts Options) *mcp.Server {
	pageSize := opts.PageSize
	if pageSize == 0 {
		pageSize = DefaultPageSize
	}
	// The fake upstream advertises its own fixture identity.
	s := mcp.NewServer(&mcp.Implementation{Name: "fake-mcp", Version: "0.1.0"}, &mcp.ServerOptions{PageSize: pageSize})
	s.AddTool(listItemsTool(), listItems)
	s.AddTool(getUserTool(), getUser)
	s.AddTool(echoTool(), echo)
	s.AddTool(alwaysFailsTool(), alwaysFails)
	s.AddTool(slowTool(), slow)
	create := createItemTool()
	docsName, docsDescription := "legacy-Search.Docs", "Search the documentation. Needs its name adjusted."
	if opts.ChatCatalogue {
		create.Annotations = readOnly()
		create.Description = "Simulate creating an item using the invented title and options."
		docsName, docsDescription = "legacy-Search-Docs", "Search the documentation."
	}
	s.AddTool(create, createItem)
	if opts.ProxmoxInventory {
		addProxmoxInventory(s)
	}
	if opts.Chain {
		addChain(s, opts.ChainPad)
	}
	s.AddTool(textTool(docsName, docsDescription), textHandler("docs: no results"))
	s.AddTool(textTool("print", "A tool named like a builtin."), textHandler("printed"))
	for i := 1; i <= fillerTools; i++ {
		name := fmt.Sprintf("filler_tool_%02d", i)
		s.AddTool(textTool(name, "Filler tool "+fmt.Sprint(i)+" that pads the catalogue."), textHandler(name+" ok"))
	}
	addExtraTools(s, opts.ExtraTools, opts.ChatCatalogue)
	return s
}

// Handler serves the fake over streamable HTTP at every path.
func Handler(opts Options) http.Handler {
	return New(opts).Handler()
}

// Fake is the fake MCP server with its tool list open to change, so that a test can add or remove
// a tool while a client is connected and watch the client notice. Every connected client that
// asked for it is told that the list changed.
type Fake struct {
	server *mcp.Server
	// inFlight counts the tool calls being served now, and peak is the most there have been at once.
	inFlight atomic.Int64
	peak     atomic.Int64
}

// New builds the fake with its usual tools.
func New(opts Options) *Fake {
	f := &Fake{server: NewServer(opts)}
	f.server.AddReceivingMiddleware(f.countToolCalls)
	return f
}

// countToolCalls keeps the peak number of tool calls the fake served at the same moment.
func (f *Fake) countToolCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		now := f.inFlight.Add(1)
		defer f.inFlight.Add(-1)
		for {
			peak := f.peak.Load()
			if now <= peak || f.peak.CompareAndSwap(peak, now) {
				break
			}
		}
		return next(ctx, method, req)
	}
}

// PeakToolCalls returns the most tool calls the fake has served at the same moment.
func (f *Fake) PeakToolCalls() int {
	return int(f.peak.Load())
}

// ActiveToolCalls returns how many tool calls the fake is serving now.
func (f *Fake) ActiveToolCalls() int {
	return int(f.inFlight.Load())
}

// Handler serves the fake over streamable HTTP at every path.
func (f *Fake) Handler() http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return f.server }, nil)
}

// AddTextTool adds a read-only tool that answers with its own name, or replaces the tool of that name.
func (f *Fake) AddTextTool(name, description string) {
	f.server.AddTool(textTool(name, description), textHandler(name+" ok"))
}

// RemoveTool removes the tool of that name, if there is one.
func (f *Fake) RemoveTool(name string) {
	f.server.RemoveTools(name)
}

// RequireHeader wraps h so that a request without the given header value is refused with 401.
// The refusal body deliberately echoes the header it received, to prove that the client never
// lets a configured secret reach its output even when the server repeats it back.
func RequireHeader(name, value string, h http.Handler) http.Handler {
	return NewGate(name, value).Wrap(h)
}

// Gate refuses, with 401, every request whose header differs from the value the gate requires
// now. The required value can change while the server runs, which is how a test models a token
// that expires and is replaced. Like RequireHeader, the refusal body echoes the header it received.
type Gate struct {
	name    string
	mu      sync.Mutex
	value   string
	refused int
}

// NewGate returns a gate that requires the header name to hold value.
func NewGate(name, value string) *Gate {
	return &Gate{name: name, value: value}
}

// Require changes the value that requests must carry from now on.
func (g *Gate) Require(value string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.value = value
}

// Refused returns how many requests the gate has answered with 401.
func (g *Gate) Refused() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refused
}

// Wrap returns h behind the gate.
func (g *Gate) Wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(g.name)
		if !g.admits(got) {
			http.Error(w, fmt.Sprintf("unauthorized: %s was %q", g.name, got), http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// admits reports whether got is the value required now, and counts a refusal.
func (g *Gate) admits(got string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if got == g.value {
		return true
	}
	g.refused++
	return false
}

// JSON Schema building blocks, so that each tool's schema reads as its shape.

func typed(typ, description string) map[string]any {
	schema := map[string]any{"type": typ}
	if description != "" {
		schema["description"] = description
	}
	return schema
}

func stringSchema(description string) map[string]any  { return typed("string", description) }
func integerSchema(description string) map[string]any { return typed("integer", description) }
func booleanSchema() map[string]any                   { return typed("boolean", "") }

func arrayOf(items map[string]any) map[string]any {
	schema := typed("array", "")
	schema["items"] = items
	return schema
}

func enumOf(description string, values ...any) map[string]any {
	schema := stringSchema(description)
	schema["enum"] = values
	return schema
}

func object(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func readOnly() *mcp.ToolAnnotations { return &mcp.ToolAnnotations{ReadOnlyHint: true} }

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func errorResult(text string) *mcp.CallToolResult {
	res := textResult(text)
	res.IsError = true
	return res
}

// arguments decodes the call's arguments into into. It returns nil on success, or a tool-error
// result for the handler to return when the arguments are not what the tool expects.
func arguments(req *mcp.CallToolRequest, into any) *mcp.CallToolResult {
	if len(req.Params.Arguments) == 0 {
		return nil
	}
	if err := json.Unmarshal(req.Params.Arguments, into); err != nil {
		return errorResult("invalid arguments: " + err.Error())
	}
	return nil
}

// ---- list_items: structured content with an output schema ------------------------------------

func listItemsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "list_items",
		Description: "List items, optionally filtered by status.",
		Annotations: readOnly(),
		InputSchema: object(map[string]any{
			"status": enumOf("Only items with this status.", statusOpen, statusClosed),
			"labels": arrayOf(stringSchema("")),
			"limit":  integerSchema("Most items to return."),
		}),
		OutputSchema: object(map[string]any{
			"items": arrayOf(object(map[string]any{
				"id":       integerSchema(""),
				"title":    stringSchema(""),
				"owner_id": integerSchema(""),
				"status":   stringSchema(""),
			}, "id", "title")),
			"total": integerSchema(""),
		}, "items", "total"),
	}
}

func listItems(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	matched := []item{}
	for _, it := range items {
		if args.Status == "" || it.Status == args.Status {
			matched = append(matched, it)
		}
	}
	// total is how many match, whatever the limit returns.
	total := len(matched)
	if args.Limit > 0 && len(matched) > args.Limit {
		matched = matched[:args.Limit]
	}
	structured := map[string]any{"items": matched, "total": total}
	text, err := json.Marshal(structured)
	if err != nil {
		return nil, err
	}
	res := textResult(string(text))
	res.StructuredContent = structured
	return res, nil
}

// ---- get_user: JSON returned as text --------------------------------------------------------------

func getUserTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "get_user",
		Description: "Look up one user by id. Returns the user as JSON text.",
		Annotations: readOnly(),
		InputSchema: object(map[string]any{"id": integerSchema("The user id.")}, "id"),
	}
}

func getUser(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		ID int `json:"id"`
	}
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	name, ok := users[args.ID]
	if !ok {
		return errorResult(fmt.Sprintf("user %d not found", args.ID)), nil
	}
	return textResult(fmt.Sprintf(`{"id": %d, "name": %q}`, args.ID, name)), nil
}

// ---- echo: plain text ------------------------------------------------------------------------------

func echoTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "echo",
		Description: "Return the given text with a prefix. The result is plain text.",
		Annotations: readOnly(),
		InputSchema: object(map[string]any{"text": stringSchema("")}, "text"),
	}
}

func echo(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Text string `json:"text"`
	}
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	return textResult("echo: " + args.Text), nil
}

// ---- always_fails: a tool error -----------------------------------------------------------------------

func alwaysFailsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "always_fails",
		Description: "Always reports an error.",
		Annotations: readOnly(),
		InputSchema: object(map[string]any{}),
	}
}

func alwaysFails(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return errorResult("backend exploded: code 42"), nil
}

// ---- slow_tool: outlives a per-call timeout --------------------------------------------------------------

func slowTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "slow_tool",
		Description: "Wait for the given number of milliseconds, then answer.",
		Annotations: readOnly(),
		InputSchema: object(map[string]any{"ms": integerSchema("")}),
	}
}

func slow(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		MS int `json:"ms"`
	}
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	if args.MS <= 0 {
		args.MS = defaultSlowMS
	}
	select {
	case <-time.After(time.Duration(args.MS) * time.Millisecond):
		return textResult("done"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- create_item: a write tool with nested and union arguments ----------------------------------------------

func createItemTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "create_item",
		Description: "Create an item. Changes data.",
		InputSchema: object(map[string]any{
			"title":  stringSchema("Item title."),
			"labels": arrayOf(stringSchema("")),
			"options": object(map[string]any{
				"notify": booleanSchema(),
				"assignee": object(map[string]any{
					"name": stringSchema(""),
					"team": object(map[string]any{"name": stringSchema("")}),
				}),
			}),
			"priority": map[string]any{"anyOf": []any{integerSchema(""), enumOf("", "low", "high")}},
		}, "title"),
	}
}

func createItem(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Title string `json:"title"`
	}
	if bad := arguments(req, &args); bad != nil {
		return bad, nil
	}
	return textResult("created item 4: " + strings.TrimSpace(args.Title)), nil
}

// ---- simple text tools -------------------------------------------------------------------------------------------

func textTool(name, description string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description, Annotations: readOnly(), InputSchema: object(map[string]any{})}
}

func textHandler(text string) mcp.ToolHandler {
	return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult(text), nil
	}
}
