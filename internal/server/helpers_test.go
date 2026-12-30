package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	// upstreamSecret is a header value sent to the fake upstream. It must never be logged.
	upstreamSecret = "upstream-header-secret-5c1e"
	// upstreamTokenHeader is the header that carries upstreamSecret to the fake upstream.
	upstreamTokenHeader = "X-Token"
	// inboundToken is the bearer token the server under test requires, when a test sets one.
	inboundToken = "inbound-bearer-token-83fa"
	testTimeout  = 30 * time.Second
	// waitTimeout bounds how long a test waits on another goroutine.
	waitTimeout = 30 * time.Second
)

// syncBuffer is a log sink that several goroutines may write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines decodes each JSON log line, in order.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		out = append(out, line)
	}
	return out
}

// linesWithMsg returns the log lines whose msg is msg.
func (b *syncBuffer) linesWithMsg(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range b.lines(t) {
		if line["msg"] == msg {
			out = append(out, line)
		}
	}
	return out
}

// setup describes the server a test wants.
type setup struct {
	policy        policy.Config
	limits        runner.Limits
	maxConcurrent int
	// queueWait and maxQueued size the default profile's queue for a script slot; zero means none.
	queueWait     time.Duration
	maxQueued     int
	token         string
	debug         bool
	resultHandles bool
	// handlePeers is Options.HandlePeers: a host:port naming the other copies.
	handlePeers string
	// samples, when set, makes the server keep samples of successful read-only scripts.
	samples *server.Samples
	// withDeno runs TypeScript and JavaScript on the real Deno runner, and withPython runs Python on
	// the real Monty runner. With neither, every language is offered and execute fails as
	// unavailable; with one or both, only the languages that run are offered.
	withDeno   bool
	withPython bool
	// languages, when set, replaces the languages the server offers, whatever the executor runs.
	languages []catalogue.Language
	// callTimeout bounds each upstream call; zero means 5 seconds.
	callTimeout time.Duration
	// wrapExecutor, when set, wraps the script executor, so that a test can watch scripts start.
	wrapExecutor func(server.Executor) server.Executor
	// hints and stubs configure the return-shape hints and the default describe format.
	hints *catalogue.Hints
	stubs catalogue.StubFormat
	// watchChanges makes the server refresh its catalogue when the upstream says its tools changed.
	watchChanges bool
	inventory    bool
	chain        bool
	scripts      []scriptlibrary.Entry
	// profiles are named views served beside the default one, which the fields above describe.
	profiles []profileSetup
	// gated serves the fake through a fakemcp.Gateway that requires the header the client sends,
	// so that a test can stop and restart the upstream and change the token it accepts.
	gated bool
	// reloadHeaders is the client's ReloadHeaders function.
	reloadHeaders func() ([]upstream.Header, error)
	// wrapCaller, when set, wraps the client the server makes its upstream calls through.
	wrapCaller func(dispatch.Caller) dispatch.Caller
	// dropToolCalls makes the upstream lose the connection of its first this-many tools/call
	// requests before it answers them.
	dropToolCalls int64
	// wrapUpstream, when set, wraps the upstream's HTTP handler, so that a test can see what
	// reaches it.
	wrapUpstream func(http.Handler) http.Handler
	// readRetries and retryBackoff are the client's settings for repeating a read.
	readRetries  int
	retryBackoff time.Duration
	// observer, when set, collects the server's metrics.
	observer *observability.Observer
	// unknownRefresh is the least time between catalogue refreshes that a call to a tool the
	// upstream no longer has sets off. Zero leaves them off, so that a test asks for them.
	unknownRefresh time.Duration
	// statusTool offers the optional status tool.
	statusTool bool
	// retryAfter is the wait an error carries when a pause cures its cause; zero leaves it out.
	retryAfter time.Duration
	// withoutStatus turns off the status block of an error reply, which the harness otherwise
	// leaves on, as the setting's default does.
	withoutStatus bool
	// instructions, when set, replaces the text sent to a connecting client.
	instructions *string
	// directTools are the upstream functions offered as tools of their own.
	directTools   []string
	scriptTools   []string
	hideCoreTools bool
}

// profileSetup describes one named profile. A zero field takes the default profile's setting, apart
// from policy, which is the empty (read-only) policy, and token, where empty means the default
// profile's token, which is how the command line resolves one.
type profileSetup struct {
	name                 string
	policy               policy.Config
	defaultLanguage      catalogue.Language
	stubs                catalogue.StubFormat
	disableSearchRoutes  bool
	disableNextStepHints bool
	hints                *catalogue.Hints
	maxConcurrent        int
	token                string
	scripts              []scriptlibrary.Entry
}

// harness is a running server under test, with the logs it wrote.
type harness struct {
	srv *server.Server
	url string
	// base is the address of the HTTP front end, without a path.
	base  string
	logs  *syncBuffer
	tools []upstream.Tool
	// upstreamClient is the connection the server uses to reach the fake upstream.
	upstreamClient *upstream.Client
	// fake is the upstream, whose tool list a test can change.
	fake *fakemcp.Fake
	// gate and gateway are set when the setup asked for a gated upstream.
	gate    *fakemcp.Gate
	gateway *fakemcp.Gateway
	// health is the record the upstream client reports into and the server reads.
	health *health.Record
}

// unavailable is the executor used when a test does not need to run scripts.
type unavailable struct{}

func (unavailable) Execute(context.Context, runner.Request) (runner.Result, error) {
	return runner.Result{}, errors.New("no runner in this test")
}

func start(t *testing.T, s setup) *harness {
	t.Helper()
	fake := fakemcp.New(fakemcp.Options{ProxmoxInventory: s.inventory, Chain: s.chain})
	// fakeHandler makes a fresh handler each time it is called, so that a restarted gateway forgets
	// the sessions it had, as a restarted upstream does.
	fakeHandler := func() http.Handler {
		h := fake.Handler()
		if s.dropToolCalls > 0 {
			h, _ = fakemcp.DropToolCalls(h, s.dropToolCalls)
		}
		if s.wrapUpstream != nil {
			h = s.wrapUpstream(h)
		}
		return h
	}
	var (
		upstreamURL string
		gate        *fakemcp.Gate
		gateway     *fakemcp.Gateway
	)
	if s.gated {
		var err error
		gate = fakemcp.NewGate(upstreamTokenHeader, upstreamSecret)
		if gateway, err = fakemcp.NewGateway(func() http.Handler { return gate.Wrap(fakeHandler()) }); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(gateway.Stop)
		upstreamURL = gateway.URL()
	} else {
		srv := httptest.NewServer(fakeHandler())
		t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
		upstreamURL = srv.URL
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	callTimeout := s.callTimeout
	if callTimeout == 0 {
		callTimeout = 5 * time.Second
	}
	changed := make(chan struct{}, 1)
	record := health.New(health.Options{})
	upstreamOpts := upstream.Options{
		Name: "fake", URL: upstreamURL, ConnectTimeout: 5 * time.Second, CallTimeout: callTimeout, Logger: logger,
		Headers:       []upstream.Header{{Name: upstreamTokenHeader, Value: secret.New(upstreamSecret)}},
		ReloadHeaders: s.reloadHeaders, ReadRetries: s.readRetries, RetryBackoff: s.retryBackoff, Health: record,
	}
	if s.watchChanges {
		upstreamOpts.OnToolsChanged = func() {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}
	client, err := upstream.Connect(context.Background(), upstreamOpts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() }) // best effort at the end of a test
	tools, _, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var caller dispatch.Caller = client
	if s.wrapCaller != nil {
		caller = s.wrapCaller(client)
	}
	var exec server.Executor = unavailable{}
	languages := []catalogue.Language{catalogue.TypeScript, catalogue.JavaScript, catalogue.Python}
	if s.withDeno || s.withPython {
		exec, languages = realExecutor(t, s)
	}
	if s.languages != nil {
		languages = s.languages
	}
	if s.wrapExecutor != nil {
		exec = s.wrapExecutor(exec)
	}
	filter, err := policy.New(s.policy)
	if err != nil {
		t.Fatal(err)
	}
	if s.maxConcurrent == 0 {
		s.maxConcurrent = 4
	}
	srvOpts := server.Options{
		Version: "test", UpstreamName: "fake", Languages: languages, DefaultLanguage: languages[0], Filter: filter, Limits: s.limits,
		MaxConcurrent: s.maxConcurrent, QueueWait: s.queueWait, MaxQueued: s.maxQueued, Caller: caller, Executor: exec, Logger: logger, DebugPayloads: s.debug,
		Token: secret.New(s.token), ChangeDebounce: 20 * time.Millisecond, Hints: s.hints, Stubs: s.stubs, Scripts: s.scripts,
		ResultHandles: s.resultHandles, Samples: s.samples, Observer: s.observer, Health: record, StatusOnErrors: !s.withoutStatus,
		Lister: client, UnknownToolRefreshInterval: s.unknownRefresh, StatusTool: s.statusTool, Instructions: s.instructions,
		RetryAfter: s.retryAfter, HandlePeers: s.handlePeers,
		DirectTools: s.directTools, ScriptTools: s.scriptTools, HideCoreTools: s.hideCoreTools,
	}
	for _, ps := range s.profiles {
		profileFilter, err := policy.New(ps.policy)
		if err != nil {
			t.Fatal(err)
		}
		lang := ps.defaultLanguage
		if lang == "" {
			lang = languages[0]
		}
		token := ps.token
		if token == "" {
			token = s.token // a profile with no token of its own uses the default's, as the command line does
		}
		srvOpts.Profiles = append(srvOpts.Profiles, server.Profile{
			Name: ps.name, DefaultLanguage: lang, Filter: profileFilter, Hints: ps.hints, Stubs: ps.stubs,
			DisableSearchRoutes: ps.disableSearchRoutes, DisableNextStepHints: ps.disableNextStepHints,
			Limits: s.limits, MaxConcurrent: ps.maxConcurrent, Token: secret.New(token), Scripts: ps.scripts,
		})
	}
	pt, err := server.New(srvOpts, tools)
	if err != nil {
		t.Fatal(err)
	}
	if s.watchChanges {
		refreshCtx, stopRefresh := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { pt.RunRefresh(refreshCtx, client, time.Hour, changed); close(done) }()
		t.Cleanup(func() { stopRefresh(); <-done })
	}
	front := httptest.NewServer(pt.Handler())
	t.Cleanup(func() { front.CloseClientConnections(); front.Close() })
	return &harness{srv: pt, url: front.URL + server.EndpointPath, base: front.URL, logs: logs, tools: tools, upstreamClient: client, fake: fake, gate: gate, gateway: gateway, health: record}
}

// realExecutor runs scripts on the real runners the setup asks for, and lists the languages they run.
func realExecutor(t *testing.T, s setup) (server.Executor, []catalogue.Language) {
	t.Helper()
	routes := map[runner.Language]runner.Executor{}
	var languages []catalogue.Language
	var only server.Executor
	if s.withDeno {
		sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: denotest.Require(t)})
		if err != nil {
			t.Fatalf("runner.New: %v", err)
		}
		t.Cleanup(func() { _ = sup.Close() }) // best effort at the end of a test
		routes[runner.TypeScript], routes[runner.JavaScript] = sup, sup
		languages = append(languages, catalogue.TypeScript, catalogue.JavaScript)
		only = sup
	}
	if s.withPython {
		sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EnginePython}, PythonPath: pythontest.Require(t)})
		if err != nil {
			t.Fatalf("runner.New: %v", err)
		}
		t.Cleanup(func() { _ = sup.Close() }) // best effort at the end of a test
		routes[runner.Python] = sup
		languages = append(languages, catalogue.Python)
		only = sup
	}
	if len(routes) == 1 {
		return only, languages
	}
	return runner.NewRouter(routes), languages
}

// bearerTransport adds an Authorization header to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// connect opens an MCP client session to the server, with the token when one is given.
func (h *harness) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	return h.connectTo(t, h.url, token)
}

// connectProfile opens a session to a named profile's endpoint.
func (h *harness) connectProfile(t *testing.T, name, token string) *mcp.ClientSession {
	t.Helper()
	return h.connectTo(t, h.base+server.ProfilePath(name), token)
}

func (h *harness) connectTo(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	httpClient := &http.Client{}
	if token != "" {
		httpClient.Transport = bearerTransport{token: token}
	}
	return connectTransport(t, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true})
}

func connectTransport(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connecting the test client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() }) // best effort at the end of a test
	return session
}

// call invokes one tool and returns the result.
func call(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("calling %s: %v", tool, err)
	}
	return res
}

// text returns the text of the result's first content item.
func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("result has %d content items, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}

// reply is an execute reply decoded from its structured content.
type reply struct {
	OK     bool            `json:"ok"`
	ReadAt string          `json:"read_at"`
	Result json.RawMessage `json:"result"`
	Logs   []string        `json:"logs"`
	Error  *struct {
		Type     string `json:"type"`
		Message  string `json:"message"`
		Line     int    `json:"line"`
		Function string `json:"function"`
		Stub     string `json:"stub"`
		Source   string `json:"source"`
		Hint     string `json:"hint"`
		// Retry is on every error; RetryAfterMS and Kind only where they apply.
		Retry        string `json:"retry"`
		RetryAfterMS int64  `json:"retry_after_ms"`
		Kind         string `json:"kind"`
		// Status is the block of an error with a cause outside the script.
		Status map[string]any `json:"status"`
	} `json:"error"`
	Calls []struct {
		Name       string  `json:"name"`
		DurationMS float64 `json:"duration_ms"`
		Bytes      int     `json:"bytes"`
		Outcome    string  `json:"outcome"`
		Origin     string  `json:"origin"`
		Attempts   int     `json:"attempts"`
	} `json:"calls"`
	ResultTruncated bool     `json:"result_truncated"`
	LogsTruncated   bool     `json:"logs_truncated"`
	CallsOmitted    int      `json:"calls_omitted"`
	Warnings        []string `json:"warnings"`
}

// tryExecute runs a script and decodes the structured reply, after checking that the text content
// carries the same object. It reports a failure as an error and never calls t.Fatal, so a goroutine
// can use it and always deliver its outcome.
func tryExecute(session *mcp.ClientSession, code string) (reply, error) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": code}})
	if err != nil {
		return reply{}, fmt.Errorf("calling execute: %w", err)
	}
	if len(res.Content) != 1 {
		return reply{}, fmt.Errorf("result has %d content items, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return reply{}, fmt.Errorf("content is %T, want text", res.Content[0])
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return reply{}, err
	}
	var fromText, fromStructured map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &fromText); err != nil {
		return reply{}, fmt.Errorf("the text content is not a JSON object: %w", err)
	}
	if err := json.Unmarshal(structured, &fromStructured); err != nil {
		return reply{}, fmt.Errorf("the structured content is not a JSON object: %w", err)
	}
	if !jsonEqual(fromText, fromStructured) {
		return reply{}, fmt.Errorf("text content %v differs from structured content %v", fromText, fromStructured)
	}
	var r reply
	if err := json.Unmarshal(structured, &r); err != nil {
		return reply{}, err
	}
	if res.IsError == r.OK {
		return reply{}, fmt.Errorf("isError=%v with ok=%v, want them to be opposites", res.IsError, r.OK)
	}
	return r, nil
}

// execute is tryExecute for the test's own goroutine: a failure ends the test.
func execute(t *testing.T, session *mcp.ClientSession, code string) reply {
	t.Helper()
	r, err := tryExecute(session, code)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// outcome is what a background execute call ended with.
type outcome struct {
	reply reply
	err   error
}

// executeInBackground runs a script in a goroutine that always delivers its outcome, so a failed
// call is reported by the test instead of leaving it waiting.
func executeInBackground(session *mcp.ClientSession, code string) <-chan outcome {
	done := make(chan outcome, 1)
	go func() {
		r, err := tryExecute(session, code)
		done <- outcome{reply: r, err: err}
	}()
	return done
}

// within waits for a value from ch, and fails the test if none arrives in time, so that a hang
// shows up in seconds with the name of what was awaited.
func within[T any](t *testing.T, d time.Duration, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatalf("timed out after %s waiting for %s", d, what)
		panic("unreachable")
	}
}

func jsonEqual(a, b any) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(x, y)
}

// startSignal reports each script the executor begins to run. The server takes a script slot
// before it calls the executor, so a signal means the slot is held.
type startSignal struct {
	inner   server.Executor
	started chan struct{}
}

func (s startSignal) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	s.started <- struct{}{}
	return s.inner.Execute(ctx, req)
}
