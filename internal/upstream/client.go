package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

const clientImplementationName = "pneumatube"

// Options configures a Client.
type Options struct {
	// Name labels the upstream in result ids and logs.
	Name string
	// URL is the streamable HTTP endpoint.
	URL string
	// Command selects a stdio upstream as an absolute executable followed by argv.
	// Give exactly one of URL and Command. Command starts with an empty environment.
	Command []string
	// Headers are sent with every request. Connection and transport errors redact their values.
	// Upstream results, tool errors and rejections can echo them, including in debug logs.
	Headers []Header
	// ReloadHeaders, when set, reads the header values again from where they came from. The client
	// calls it when the upstream answers 401, and sends the request once more if a value changed,
	// so a token that was replaced needs no restart. An error from it keeps the current values.
	// It is called with no other lock of the client held and must not call the client.
	ReloadHeaders func() ([]Header, error)
	// ConnectTimeout bounds connecting, and separately bounds listing the tools.
	ConnectTimeout time.Duration
	// CallTimeout bounds each tool call, a repeat of it included: the call and every retry share
	// this one deadline.
	CallTimeout time.Duration
	// ReadRetries limits connection-failure retries for calls marked with WithRepeatable.
	// Zero disables these retries.
	// Only a failure of kind ErrUnavailable is retried; a timeout, a rejection, an oversized
	// response, a refused credential and a tool's own error are not.
	ReadRetries int
	// RetryBackoff is the pause before the first retry. Each later pause doubles, up to
	// MaxRetryBackoff, and each gets up to a quarter more at random so that calls that failed
	// together do not retry together. Zero means DefaultRetryBackoff.
	RetryBackoff time.Duration
	// MaxResponseBytes bounds one HTTP response or stdio JSON-RPC line, and one
	// shaped result; zero means DefaultMaxResponseBytes.
	MaxResponseBytes int
	// ClientVersion is reported to the upstream in the MCP handshake.
	ClientVersion string
	// OnToolsChanged, when set, is called each time the upstream says its tool list changed, and
	// once more after the watch reconnects, since a notification may have been missed meanwhile.
	// It must return at once: it runs on the watch's goroutine. See watch.go for how the
	// notification is received without loosening the bounds on ordinary calls.
	OnToolsChanged func()
	// Health, when set, is told what the client learns about the upstream: calls that came back or
	// failed, catalogue refreshes, replaced sessions and repeated reads. It is registered under
	// Name. Nil reports nothing.
	Health *health.Record
	// Logger receives operational events; nil discards them.
	Logger *slog.Logger
}

// Client is one connected MCP session. It is safe for concurrent use.
//
// A connection that breaks, or that an oversized response ends, is replaced by a fresh session on
// the next call. The call that met the failure is not repeated, because it may have taken effect,
// unless its caller marked it repeatable with WithRepeatable and Options.ReadRetries allows it.
// Two refusals are repeated once, because the upstream turned the request away before running it:
// a 401 when the credential has a new value to offer (see Options.ReloadHeaders), and a 404 for a
// session the upstream no longer knows, which is answered with a new session.
type Client struct {
	opts   Options
	redact *redactor
	creds  *credentials
	logger *slog.Logger
	seq    atomic.Uint64

	mu      sync.Mutex // guards session and broken
	session *mcp.ClientSession
	broken  bool
	closed  bool
	stdio   *stdioConnection

	// stopWatch ends the tool-change watch and watchDone closes when it has ended; both are nil
	// when no watch was asked for.
	stopWatch context.CancelFunc
	watchDone chan struct{}
}

// Connect opens a session to the upstream. Errors are written for the operator: they name the
// failure and omit every configured header value.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	if err := checkTransport(opts); err != nil {
		return nil, err
	}
	if opts.ConnectTimeout <= 0 || opts.CallTimeout <= 0 {
		return nil, errors.New("upstream: ConnectTimeout and CallTimeout must be set")
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = DefaultMaxResponseBytes
	}
	opts.Command = append([]string(nil), opts.Command...)
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	c := &Client{opts: opts, redact: newRedactor(opts.Headers), logger: logger.With("upstream", opts.Name)}
	c.creds = newCredentials(opts.Headers, opts.ReloadHeaders, c.redact, c.logger)
	opts.Health.Register(opts.Name)
	session, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	c.session = session
	opts.Health.Reached(opts.Name)
	if opts.OnToolsChanged != nil && len(opts.Command) == 0 {
		c.startWatch(ctx, opts.OnToolsChanged)
	}
	return c, nil
}

// dial opens and initializes one MCP session.
func (c *Client) dial(ctx context.Context) (*mcp.ClientSession, error) {
	if len(c.opts.Command) > 0 {
		return c.dialStdio(ctx)
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:   c.opts.URL,
		HTTPClient: c.httpClient(false),
		// Pneumatube only sends requests and reads their replies, so it needs no
		// server-initiated stream. Skipping it also keeps every response body bounded.
		DisableStandaloneSSE: true,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: clientImplementationName, Version: c.opts.ClientVersion}, nil)
	connectCtx, cancel := connectContext(ctx, c.opts.ConnectTimeout)
	defer cancel()
	session, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting to the upstream %q: %s", c.opts.Name, c.redact.text(err.Error()))
	}
	return session, nil
}

// connectContext returns a context for opening a session: it ends after timeout, or when parent
// ends, and carries none of parent's values. A call can open a new session with a context derived
// from the request that made it, and when the server receives a request the MCP library puts the
// protocol version of the client that sent it into that request's context. The transport reads
// the handshake's version header from there, so an inherited value would send that client's
// version to the upstream, which refused the handshake of any version it did not speak.
func connectContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	stop := context.AfterFunc(parent, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// current returns the live session, replacing one that broke.
func (c *Client) current(ctx context.Context) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.New("the upstream client is closed")
	}
	if !c.broken {
		return c.session, nil
	}
	// A stdio reconnect must release the previous process before a replacement starts.
	if c.stdio != nil {
		_ = c.stdio.Close()
	}
	fresh, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	// Best effort: the old session already failed, so a close error tells the operator nothing.
	_ = c.session.Close()
	c.session, c.broken = fresh, false
	c.opts.Health.SessionReplaced(c.opts.Name)
	c.logger.Info("reconnected to the upstream after a failed connection")
	if c.stdio != nil && c.opts.OnToolsChanged != nil {
		c.opts.OnToolsChanged()
	}
	return fresh, nil
}

// markBroken makes the next call open a new session, when s is still the current one.
func (c *Client) markBroken(s *mcp.ClientSession) {
	c.mu.Lock()
	var stdio *stdioConnection
	if c.session == s {
		c.broken = true
		stdio = c.stdio
	}
	c.mu.Unlock()
	if stdio != nil {
		_ = stdio.Close()
	}
}

// httpClient builds the client that adds headers, caps bodies and refuses redirects. A redirect
// would carry the configured headers to a host the operator never named.
//
// A long-lived event stream is capped per event by the MCP transport when streams is true, and
// by the byte limit like every other body when it is false.
func (c *Client) httpClient(streams bool) *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	return &http.Client{
		Transport: &roundTripper{base: base.Clone(), creds: c.creds, maxBytes: int64(c.opts.MaxResponseBytes), streams: streams},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ServerInfo returns the name and version the upstream reported, or empty strings.
func (c *Client) ServerInfo() (name, version string) {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	init := session.InitializeResult()
	if init == nil || init.ServerInfo == nil {
		return "", ""
	}
	return cleanLabel(init.ServerInfo.Name), cleanLabel(init.ServerInfo.Version)
}

// Close ends the session.
func (c *Client) Close() error {
	c.endWatch()
	c.mu.Lock()
	c.closed = true
	session := c.session
	c.mu.Unlock()
	if err := session.Close(); err != nil {
		return fmt.Errorf("closing the upstream session: %s", c.redact.text(err.Error()))
	}
	return nil
}

// ListTools returns every tool the upstream lists, following pagination within the bounds
// MaxPages and MaxTools. Tools with an unusable shape are dropped and reported in the skips.
// Tools come back in the order the upstream sent them. The result is reported to the health
// record as a catalogue refresh, unless ctx ended first.
func (c *Client) ListTools(ctx context.Context) ([]Tool, []Skip, error) {
	tools, skips, err := c.listTools(ctx)
	switch {
	case err == nil:
		c.opts.Health.CatalogueRefreshed(c.opts.Name, len(tools))
	case ctx.Err() == nil:
		var failure *listFailure
		kind := guidance.Kind("")
		if errors.As(err, &failure) {
			kind = failure.kind
		}
		c.opts.Health.CatalogueFailed(c.opts.Name, kind)
	}
	return tools, skips, err
}

// listFailure is the error of a tool list that could not be read, with the kind of failure the
// health record is told. Its text is the text of the error ListTools returns.
type listFailure struct {
	kind guidance.Kind
	text string
}

func (e *listFailure) Error() string { return e.text }

// listKind says how a failed read of one page of the tool list failed. A failure that is none of
// the recognized ones is a connection that broke.
func listKind(err error) guidance.Kind {
	var rpcErr *jsonrpc.Error
	switch {
	case errors.Is(err, ErrUnauthorized):
		return guidance.KindUnauthorized
	case errors.Is(err, context.DeadlineExceeded):
		return guidance.KindTimeout
	case errors.Is(err, errResponseTooLarge):
		return guidance.KindTooLarge
	case errors.Is(err, errRequestNotSent):
		return guidance.KindUnavailable
	case errors.As(err, &rpcErr):
		return guidance.KindRejected
	}
	return guidance.KindUnavailable
}

func (c *Client) listTools(ctx context.Context) ([]Tool, []Skip, error) {
	var (
		tools   []Tool
		skips   []Skip
		seen    = map[string]bool{}
		cursors = map[string]bool{}
		cursor  string
	)
	for page := 0; page < MaxPages; page++ {
		res, err := c.listPage(ctx, cursor)
		if err != nil {
			return nil, nil, &listFailure{kind: listKind(err), text: fmt.Sprintf("listing the upstream's tools: %s", c.redact.text(err.Error()))}
		}
		for _, raw := range res.Tools {
			tool, skip := convertTool(raw, seen)
			switch {
			case skip != nil:
				skips = append(skips, *skip)
			case len(tools) >= MaxTools:
				skips = append(skips, Skip{Tool: tool.Name, Reason: fmt.Sprintf("more than %d tools; the rest are ignored", MaxTools)})
			default:
				tools = append(tools, tool)
			}
		}
		cursor = res.NextCursor
		if cursor == "" {
			return tools, skips, nil
		}
		if cursors[cursor] {
			return nil, nil, errors.New("listing the upstream's tools: the upstream repeated a page cursor")
		}
		cursors[cursor] = true
	}
	return nil, nil, fmt.Errorf("listing the upstream's tools: more than %d pages", MaxPages)
}

// listPage reads one page of the tool list. A session the upstream no longer knows is replaced
// and the page read once more.
func (c *Client) listPage(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	for attempt := 0; ; attempt++ {
		session, err := c.current(ctx)
		if err != nil {
			return nil, err
		}
		listCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
		res, err := session.ListTools(listCtx, &mcp.ListToolsParams{Cursor: cursor})
		interrupted := listCtx.Err() != nil
		cancel()
		if err == nil {
			return res, nil
		}
		lost := errors.Is(err, mcp.ErrSessionMissing)
		if lost || (len(c.opts.Command) > 0 && !interrupted) {
			c.markBroken(session)
		}
		if !lost || attempt > 0 {
			return nil, err
		}
		c.logger.Info("the upstream no longer knows the session; opening a new one", "operation", "list_tools")
	}
}

// convertTool validates one listed tool. seen holds the names accepted so far.
func convertTool(raw *mcp.Tool, seen map[string]bool) (Tool, *Skip) {
	if raw == nil {
		return Tool{}, &Skip{Tool: "", Reason: "an empty entry in the tool list"}
	}
	switch {
	case raw.Name == "":
		return Tool{}, &Skip{Tool: raw.Name, Reason: "the tool has no name"}
	case len(raw.Name) > MaxToolNameBytes:
		return Tool{}, &Skip{Tool: truncateUTF8(raw.Name, 64), Reason: fmt.Sprintf("the tool name is longer than %d bytes", MaxToolNameBytes)}
	case !utf8.ValidString(raw.Name):
		return Tool{}, &Skip{Tool: raw.Name, Reason: "the tool name is not valid UTF-8"}
	case seen[raw.Name]:
		return Tool{}, &Skip{Tool: raw.Name, Reason: "the upstream listed this name more than once; the first entry is used"}
	}
	seen[raw.Name] = true
	tool := Tool{
		Name:         raw.Name,
		Title:        truncateUTF8(raw.Title, MaxToolNameBytes),
		Description:  truncateUTF8(raw.Description, MaxDescriptionBytes),
		InputSchema:  boundedSchema(raw.InputSchema),
		OutputSchema: boundedSchema(raw.OutputSchema),
	}
	if a := raw.Annotations; a != nil {
		tool.HasAnnotations = true
		tool.Annotations = Annotations{
			Title: truncateUTF8(a.Title, MaxToolNameBytes), ReadOnly: a.ReadOnlyHint,
			Destructive: a.DestructiveHint, Idempotent: a.IdempotentHint, OpenWorld: a.OpenWorldHint,
		}
	}
	return tool, nil
}

// boundedSchema returns the schema when it is a JSON object within MaxSchemaBytes, else nil.
func boundedSchema(schema any) any {
	if schema == nil {
		return nil
	}
	data, err := json.Marshal(schema)
	if err != nil || len(data) > MaxSchemaBytes {
		return nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil
	}
	return decoded
}

// CallTool calls one upstream tool with a JSON object of arguments and shapes the result. The
// call is bounded by the configured call timeout and by ctx, whichever ends first. A ctx whose
// cause is guidance.ErrCallDeadline ran out of the time allowed for this call, which is a timeout
// of the upstream like the client's own and not the caller going away.
//
// A tool that reports an error returns a *ToolError. Any other failure returns a *CallError, or
// the caller's own context error when the caller ended ctx first. The Result carries the id in
// every case, and counts the initial attempt and connection-failure retries.
//
// A call whose ctx carries WithRepeatable is sent again, up to Options.ReadRetries times, when its
// connection fails (ErrUnavailable). The retries wait with a growing pause, and the whole call
// stays inside the one call deadline: a pause that would reach the deadline is not started, and
// the failure is returned instead. The caller's cancellation ends the wait at once.
func (c *Client) CallTool(ctx context.Context, tool string, args json.RawMessage) (Result, error) {
	id := ResultID{Upstream: c.opts.Name, Tool: tool, Seq: c.seq.Add(1)}
	began := time.Now()
	retries := 0
	if repeatable(ctx) {
		retries = c.opts.ReadRetries
	}
	var deadline time.Time // fixed by the first attempt, so that every retry shares it
	for attempt := 1; ; attempt++ {
		res, err := c.callOnce(ctx, id, tool, args, began, &deadline)
		res.Attempts = attempt
		c.reportCall(err)
		if err == nil || attempt > retries || !errors.Is(err, ErrUnavailable) {
			return res, err
		}
		pause := retryPause(c.opts.RetryBackoff, attempt)
		if !c.waitToRetry(ctx, deadline, pause) {
			if callDeadlinePassed(ctx) {
				return res, c.timedOut(ctx, tool, err)
			}
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, err
		}
		c.opts.Health.ReadRetried(c.opts.Name)
		c.logger.Info("repeating a read after the connection failed", "result_id", id.String(), "attempt", attempt+1, "pause_ms", pause.Milliseconds())
	}
}

// waitToRetry sleeps for pause and reports whether the retry may go ahead. It is false when the
// pause would not end before the deadline of the call or of ctx, because a retry that starts
// after its deadline cannot finish, and when ctx ends first.
func (c *Client) waitToRetry(ctx context.Context, deadline time.Time, pause time.Duration) bool {
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	if pause >= time.Until(deadline) {
		return false
	}
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// retryPause is how long to wait before retry number attempt (the first retry follows attempt 1):
// the base, doubled once for each earlier retry, capped, plus up to a quarter more at random.
func retryPause(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		base = DefaultRetryBackoff
	}
	pause := base
	for range attempt - 1 {
		pause *= 2
		if pause >= MaxRetryBackoff {
			pause = MaxRetryBackoff
			break
		}
	}
	// Jitter spreads retries apart; it is not a security control, so a plain generator is right.
	return pause + rand.N(pause/4+1) //nolint:gosec // G404: jitter only
}

// callOnce sends the call one time. *deadline is the instant the call must be over: callOnce sets
// it when it is zero, from the call timeout, and uses it as it is on a later attempt.
func (c *Client) callOnce(ctx context.Context, id ResultID, tool string, args json.RawMessage, began time.Time, deadline *time.Time) (Result, error) {
	var session *mcp.ClientSession
	var err error
	if len(c.opts.Command) > 0 {
		// Replacing a stdio child uses its bounded startup time. The caller's own
		// deadline still applies to the whole operation.
		session, err = c.current(ctx)
		if err != nil {
			if callDeadlinePassed(ctx) {
				return Result{ID: id}, c.timedOut(ctx, tool, errors.New(c.redact.text(err.Error())))
			}
			if ctx.Err() != nil {
				return Result{ID: id}, ctx.Err()
			}
			return Result{ID: id}, &CallError{Tool: tool, Kind: ErrUnavailable, Cause: errors.New(c.redact.text(err.Error()))}
		}
	}
	if deadline.IsZero() {
		*deadline = time.Now().Add(c.opts.CallTimeout)
	}
	callCtx, cancel := context.WithDeadline(ctx, *deadline)
	defer cancel()
	callCtx, overflowed := withOverflowFlag(callCtx)
	params := &mcp.CallToolParams{Name: tool}
	if len(args) > 0 {
		params.Arguments = args
	}
	if session == nil {
		session, err = c.current(callCtx)
		if err != nil {
			// The caller leaving also fails a reconnect, and says nothing about the upstream.
			if ctx.Err() != nil && !callDeadlinePassed(ctx) {
				return Result{ID: id}, ctx.Err()
			}
			cause := errors.New(c.redact.text(err.Error()))
			// A handshake that was still waiting when the call ran out of time is a slow
			// upstream; one that failed by itself is an upstream that cannot be reached.
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) || callDeadlinePassed(ctx) {
				return Result{ID: id}, c.timedOut(ctx, tool, cause)
			}
			return Result{ID: id}, &CallError{Tool: tool, Kind: ErrUnavailable, Cause: cause}
		}
	}
	res, err := session.CallTool(callCtx, params)
	if errors.Is(err, mcp.ErrSessionMissing) {
		session, res, err = c.callOnNewSession(callCtx, session, params)
	}
	if err != nil {
		c.mu.Lock()
		stdioOverflow := c.session == session && c.stdio != nil && c.stdio.overflow.Load()
		c.mu.Unlock()
		err = c.classify(callCtx, ctx, tool, err, overflowed.Load() || stdioOverflow)
		if brokenBy(err) {
			c.markBroken(session)
		}
		c.logger.Debug("tool call failed", "result_id", id.String(), "duration_ms", time.Since(began).Milliseconds(), "error", errorKind(err))
		return Result{ID: id}, err
	}
	value, kind, err := shape(tool, res, c.opts.MaxResponseBytes)
	c.logger.Debug("tool call finished", "result_id", id.String(), "duration_ms", time.Since(began).Milliseconds(),
		"kind", string(kind), "bytes", len(value), "error", errorKind(err))
	if err != nil {
		return Result{ID: id}, err
	}
	return Result{ID: id, Value: value, Kind: kind}, nil
}

// callOnNewSession repeats a call on a new session after the upstream said it no longer knows the
// old one, which happens when it restarts. Repeating is safe because the upstream refused the
// request before running it. A failure to open the new session comes back as the error.
func (c *Client) callOnNewSession(ctx context.Context, lost *mcp.ClientSession, params *mcp.CallToolParams) (*mcp.ClientSession, *mcp.CallToolResult, error) {
	c.markBroken(lost)
	c.logger.Info("the upstream no longer knows the session; opening a new one", "operation", "call_tool")
	session, err := c.current(ctx)
	if err != nil {
		return lost, nil, err
	}
	res, err := session.CallTool(ctx, params)
	return session, res, err
}

// callDeadlinePassed reports whether ctx ended because the time allowed for the call ran out.
func callDeadlinePassed(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), guidance.ErrCallDeadline)
}

// timedOut is the error of a call that got no answer in its time. A limit set on ctx can be
// shorter than the client's own and its length is not known here, so no number is given for it.
func (c *Client) timedOut(ctx context.Context, tool string, cause error) *CallError {
	detail := fmt.Sprintf("no answer within %s", c.opts.CallTimeout)
	if callDeadlinePassed(ctx) {
		detail = "no answer within the call's time limit"
	}
	return &CallError{Tool: tool, Kind: ErrTimeout, Detail: detail, Cause: cause}
}

// classify turns a transport failure into a CallError, or returns the caller's own
// cancellation unchanged.
func (c *Client) classify(callCtx, parent context.Context, tool string, err error, overflowed bool) error {
	cause := errors.New(c.redact.text(err.Error()))
	var rpcErr *jsonrpc.Error
	switch {
	case parent.Err() != nil && !callDeadlinePassed(parent):
		return parent.Err()
	case callDeadlinePassed(parent) || errors.Is(callCtx.Err(), context.DeadlineExceeded):
		return c.timedOut(parent, tool, cause)
	case overflowed || errors.Is(err, errResponseTooLarge):
		return &CallError{Tool: tool, Kind: ErrTooLarge, Detail: fmt.Sprintf("the response exceeded %d bytes", c.opts.MaxResponseBytes), Cause: cause}
	case errors.Is(err, ErrUnauthorized):
		return &CallError{Tool: tool, Kind: ErrUnauthorized, Detail: "HTTP 401; retrying will not help until the operator renews it", Cause: cause}
	case errors.Is(err, errRequestNotSent):
		// A transport can exhaust its own dial budget while the call still has time to retry.
		return &CallError{Tool: tool, Kind: ErrUnavailable, Cause: cause}
	case errors.Is(err, context.DeadlineExceeded):
		return c.timedOut(parent, tool, cause)
	case errors.As(err, &rpcErr):
		detail := truncateErrorMessage(flattenLabel(rpcErr.Message), maxLabelBytes)
		return &CallError{Tool: tool, Kind: ErrRejected, Detail: detail, Cause: cause, UnknownTool: namesNoSuchTool(rpcErr)}
	}
	return &CallError{Tool: tool, Kind: ErrUnavailable, Cause: cause}
}

// JSON-RPC codes under which a server says it has no such tool: invalid params, which the MCP Go
// SDK uses, and method not found, which some servers use.
const (
	rpcInvalidParams  = -32602
	rpcMethodNotFound = -32601
)

// noSuchToolMarkers are the phrases, in lower case, of the messages that say a tool is not there.
var noSuchToolMarkers = []string{"unknown tool", "tool not found", "no such tool"}

// namesNoSuchTool reports whether a JSON-RPC error says the upstream has no tool of the name asked
// for. Errors with other wording are treated as plain rejections.
func namesNoSuchTool(err *jsonrpc.Error) bool {
	if err.Code != rpcInvalidParams && err.Code != rpcMethodNotFound {
		return false
	}
	message := strings.ToLower(err.Message)
	return slices.ContainsFunc(noSuchToolMarkers, func(marker string) bool { return strings.Contains(message, marker) })
}

// reportCall tells the health record how one attempt at a call ended. The caller's own
// cancellation, and a deadline that came from the caller, say nothing about the upstream and are
// not reported. A deadline marked guidance.ErrCallDeadline is the call's own and is reported.
func (c *Client) reportCall(err error) {
	if err == nil {
		c.opts.Health.CallSucceeded(c.opts.Name)
		return
	}
	if kind := callKind(err); kind != "" {
		c.opts.Health.CallFailed(c.opts.Name, kind)
	}
}

// callKind says how a failed call failed, in the guidance vocabulary, or returns "" for an error
// that is none of the kinds, which is the caller's own cancellation.
func callKind(err error) guidance.Kind {
	var toolErr *ToolError
	switch {
	case errors.As(err, &toolErr):
		return guidance.KindToolError
	case errors.Is(err, ErrUnavailable):
		return guidance.KindUnavailable
	case errors.Is(err, ErrTimeout):
		return guidance.KindTimeout
	case errors.Is(err, ErrUnauthorized):
		return guidance.KindUnauthorized
	case errors.Is(err, ErrTooLarge):
		return guidance.KindTooLarge
	case errors.Is(err, ErrRejected):
		return guidance.KindRejected
	}
	return ""
}

// brokenBy reports whether err means the session can no longer be used.
func brokenBy(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTooLarge)
}

// errorKind names an error for a log line without the message text.
func errorKind(err error) string {
	var (
		toolErr *ToolError
		callErr *CallError
	)
	switch {
	case err == nil:
		return ""
	case errors.As(err, &toolErr):
		return "tool_error"
	case errors.As(err, &callErr):
		return callErr.Kind.Error()
	}
	return "error"
}
