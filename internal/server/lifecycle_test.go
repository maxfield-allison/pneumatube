package server_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// scriptedLister answers each ListTools call with the next scripted outcome, and repeats the last.
type scriptedLister struct {
	mu       sync.Mutex
	outcomes []listOutcome
	calls    int
}

type listOutcome struct {
	tools []upstream.Tool
	skips []upstream.Skip
	err   error
}

func (l *scriptedLister) ListTools(context.Context) ([]upstream.Tool, []upstream.Skip, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := min(l.calls, len(l.outcomes)-1)
	l.calls++
	return l.outcomes[i].tools, l.outcomes[i].skips, l.outcomes[i].err
}

const catalogueOmissionWarning = "catalogue omitted upstream tools. Run pneumatube check with the same configuration for details"

// searchNames returns the names search lists for query, one per line.
func searchNames(t *testing.T, session *mcp.ClientSession, query string) string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(text(t, call(t, session, "search", map[string]any{"query": query, "limit": 25})), "\n") {
		if name, _, ok := strings.Cut(line, "("); ok {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

func TestRefreshKeepsTheLastGoodCatalogueAndLogsOneLinePerFailure(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")
	lister := &scriptedLister{outcomes: []listOutcome{{
		skips: []upstream.Skip{{Reason: "the tool has no name"}},
		err:   errors.New("the upstream is unavailable"),
	}}}

	err := h.srv.Refresh(context.Background(), lister)

	if err == nil {
		t.Fatal("Refresh succeeded, want the failure returned")
	}
	failures := h.logs.linesWithMsg(t, "catalogue refresh failed; keeping the last good catalogue")
	if len(failures) != 1 || failures[0]["level"] != "WARN" {
		t.Fatalf("failure lines = %v, want exactly one WARN line", failures)
	}
	if got := h.logs.linesWithMsg(t, catalogueOmissionWarning); len(got) != 0 {
		t.Errorf("omission lines = %v, want none after a failed refresh", got)
	}
	if got := searchNames(t, session, "get_user"); got != "get_user" {
		t.Fatalf("search after the failed refresh = %q, want the old catalogue to answer", got)
	}
}

func TestRefreshWarnsOnceWithSafeCountsWhenItOmitsTools(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")
	lister := &scriptedLister{outcomes: []listOutcome{{
		tools: []upstream.Tool{{Name: "list_projects", HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}}},
		skips: []upstream.Skip{
			{Reason: "an empty entry in the tool list"},
			{Reason: "the tool has no name"},
			{Tool: "private_duplicate", Reason: "the upstream listed this name more than once; the first entry is used"},
			{Tool: "private_excess", Reason: "more than 5000 tools; the rest are ignored"},
			{Tool: "private_omission", Reason: "private_reason " + strings.Repeat("x", 4096)},
		},
	}}}

	if err := h.srv.Refresh(t.Context(), lister); err != nil {
		t.Fatal(err)
	}

	warnings := h.logs.linesWithMsg(t, catalogueOmissionWarning)
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["omitted"] != float64(5) {
		t.Fatalf("omission lines = %v, want one warning with 5 omissions", warnings)
	}
	counts, _ := warnings[0]["reasons"].(map[string]any)
	want := map[string]any{"invalid_entry": float64(2), "duplicate_name": float64(1), "tool_limit": float64(1), "other": float64(1)}
	if !maps.Equal(counts, want) {
		t.Errorf("omission reasons = %v, want %v", counts, want)
	}
	if strings.Contains(h.logs.String(), "private_") {
		t.Error("logs exposed upstream skip details")
	}
	if got := searchNames(t, session, ""); got != "list_projects" {
		t.Errorf("search after refresh = %q, want the accepted tool", got)
	}
}

func TestRefreshKeepsEveryFunctionNameAndAddsNewTools(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")
	before := searchNames(t, session, "")
	reordered := append([]upstream.Tool(nil), h.tools...)
	for i, j := 0, len(reordered)-1; i < j; i, j = i+1, j-1 {
		reordered[i], reordered[j] = reordered[j], reordered[i]
	}
	added := upstream.Tool{
		Name: "list_projects", Description: "List projects.", HasAnnotations: true,
		Annotations: upstream.Annotations{ReadOnly: true}, InputSchema: map[string]any{"type": "object"},
	}
	lister := &scriptedLister{outcomes: []listOutcome{{tools: reordered}, {tools: append(reordered, added)}}}

	if err := h.srv.Refresh(context.Background(), lister); err != nil {
		t.Fatal(err)
	}
	afterReorder := searchNames(t, session, "")
	if err := h.srv.Refresh(context.Background(), lister); err != nil {
		t.Fatal(err)
	}
	afterAdd := searchNames(t, session, "")

	if afterReorder != before {
		t.Errorf("names after a reordered list = %q, want %q", afterReorder, before)
	}
	if !strings.Contains(afterAdd, "list_projects") || strings.Replace(afterAdd, "list_projects,", "", 1) != before {
		t.Errorf("names after adding a tool = %q, want %q plus list_projects", afterAdd, before)
	}
	changed := h.logs.linesWithMsg(t, "catalogue changed")
	if len(changed) != 1 || changed[0]["functions_added"] != float64(1) || changed[0]["functions_removed"] != float64(0) {
		t.Errorf("change lines = %v, want one line for the one added function and none for the unchanged refresh", changed)
	}
	if got := h.logs.linesWithMsg(t, catalogueOmissionWarning); len(got) != 0 {
		t.Errorf("omission lines = %v, want none after clean refreshes", got)
	}
}

func TestRefreshWarnsOnlyWhenOmissionsChangeOrRecur(t *testing.T) {
	h := start(t, setup{})
	missing := upstream.Skip{Reason: "the tool has no name"}
	unknown := upstream.Skip{Reason: "unknown reason"}
	h.srv.ReportInitialToolOmissions([]upstream.Skip{missing})
	tests := []struct {
		name         string
		outcome      listOutcome
		wantWarnings int
	}{
		{"same as startup", listOutcome{skips: []upstream.Skip{missing}}, 1},
		{"new category", listOutcome{skips: []upstream.Skip{unknown}}, 2},
		{"new count", listOutcome{skips: []upstream.Skip{unknown, unknown}}, 3},
		{"read failure", listOutcome{err: errors.New("read failed")}, 3},
		{"same as last success", listOutcome{skips: []upstream.Skip{unknown, unknown}}, 3},
		{"clean read", listOutcome{}, 3},
		{"recurrence", listOutcome{skips: []upstream.Skip{unknown, unknown}}, 4},
	}
	for _, tt := range tests {
		lister := &scriptedLister{outcomes: []listOutcome{tt.outcome}}
		if err := h.srv.Refresh(t.Context(), lister); !errors.Is(err, tt.outcome.err) {
			t.Fatalf("%s: refresh error = %v, want %v", tt.name, err, tt.outcome.err)
		}
		if got := len(h.logs.linesWithMsg(t, catalogueOmissionWarning)); got != tt.wantWarnings {
			t.Errorf("%s: got %d omission warnings, want %d", tt.name, got, tt.wantWarnings)
		}
	}
}

func TestRunRefreshPicksUpAChangeOnItsInterval(t *testing.T) {
	h := start(t, setup{})
	session := h.connect(t, "")
	added := upstream.Tool{Name: "list_projects", Description: "List projects.", InputSchema: map[string]any{"type": "object"},
		HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true}}
	lister := &scriptedLister{outcomes: []listOutcome{{err: errors.New("down")}, {tools: append(append([]upstream.Tool(nil), h.tools...), added)}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.srv.RunRefresh(ctx, lister, 20*time.Millisecond, nil); close(done) }()

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(searchNames(t, session, "projects"), "list_projects") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	within(t, waitTimeout, "RunRefresh to return", done)

	if got := searchNames(t, session, "projects"); got != "list_projects" {
		t.Fatalf("search projects = %q, want list_projects after the second refresh", got)
	}
	if n := len(h.logs.linesWithMsg(t, "catalogue refresh failed; keeping the last good catalogue")); n != 1 {
		t.Fatalf("%d failure lines, want 1 for the one failed refresh", n)
	}
}

// listen opens a loopback listener on a free port.
func listen(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // best effort; Serve closes it on shutdown
	return ln
}

// serveHTTP runs ServeHTTP on a fresh listener, and returns the URL and a channel of its result.
func serveHTTP(ctx context.Context, t *testing.T, h *harness, grace time.Duration) (string, <-chan error) {
	t.Helper()
	ln := listen(t)
	done := make(chan error, 1)
	go func() { done <- h.srv.ServeHTTP(ctx, ln, grace) }()
	return "http://" + ln.Addr().String() + server.EndpointPath, done
}

func TestShutdownLetsARunningScriptFinishWithinTheGracePeriod(t *testing.T) {
	started := make(chan struct{}, 2)
	h := start(t, setup{withDeno: true, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	url, done := serveHTTP(ctx, t, h, 30*time.Second)
	session := connectTransport(t, &mcp.StreamableClientTransport{Endpoint: url, DisableStandaloneSSE: true})
	finished := executeInBackground(session, `await slow_tool({ms: 1500}); return "finished";`)
	within(t, waitTimeout, "the script to start", started)

	stop()
	out := within(t, waitTimeout, "the running script's reply", finished)
	err := within(t, waitTimeout, "ServeHTTP to return", done)
	got := out.reply
	if out.err != nil {
		t.Fatalf("the running script's call failed: %v", out.err)
	}

	if !got.OK || string(got.Result) != `"finished"` {
		t.Fatalf("running script ended with %+v error=%+v, want it to finish", got, got.Error)
	}
	if err != nil {
		t.Fatalf("ServeHTTP = %v, want nil after a clean shutdown", err)
	}
	var d net.Dialer
	if conn, err := d.DialContext(context.Background(), "tcp", strings.TrimSuffix(strings.TrimPrefix(url, "http://"), server.EndpointPath)); err == nil {
		_ = conn.Close()
		t.Fatal("the server still accepts connections after shutdown")
	}
}

func TestShutdownKillsAScriptThatOutlivesTheGracePeriod(t *testing.T) {
	started := make(chan struct{}, 2)
	h := start(t, setup{withDeno: true, limits: runner.Limits{WallTime: time.Minute}, callTimeout: 60 * time.Second, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	url, done := serveHTTP(ctx, t, h, 300*time.Millisecond)
	session := connectTransport(t, &mcp.StreamableClientTransport{Endpoint: url, DisableStandaloneSSE: true})
	finished := executeInBackground(session, `await slow_tool({ms: 30000}); return "never";`)
	within(t, waitTimeout, "the script to start", started)
	began := time.Now()

	stop()
	err := within(t, waitTimeout, "ServeHTTP to return", done)
	out := within(t, waitTimeout, "the killed script's reply", finished)
	got := out.reply
	if out.err != nil {
		t.Fatalf("the killed script's call failed instead of getting a reply: %v", out.err)
	}

	if err != nil || time.Since(began) > 10*time.Second {
		t.Fatalf("ServeHTTP = %v after %s, want a prompt clean return", err, time.Since(began))
	}
	if got.OK || got.Error == nil || got.Error.Type != "canceled" {
		t.Fatalf("killed script reply = %+v error=%+v, want a canceled error", got, got.Error)
	}
}

// endsWhenCanceled is an executor whose script runs until its context ends, as a script stuck in
// a slow upstream call does. It reports each start and each end.
type endsWhenCanceled struct {
	started chan struct{}
	ended   chan error
	// release ends a script whose context was never canceled, so that a test that fails does not hang.
	release chan struct{}
}

func (e endsWhenCanceled) Execute(ctx context.Context, _ runner.Request) (runner.Result, error) {
	e.started <- struct{}{}
	select {
	case <-ctx.Done():
		e.ended <- ctx.Err()
	case <-e.release:
		e.ended <- nil
	}
	return runner.Result{Error: &runner.ErrorInfo{Type: runner.ErrTypeCanceled, Message: "canceled"}}, nil
}

func TestAScriptIsCanceledWhenItsClientDropsTheConnectionAndItsSlotIsFreed(t *testing.T) {
	exec := endsWhenCanceled{started: make(chan struct{}, 2), ended: make(chan error, 2), release: make(chan struct{})}
	h := start(t, setup{maxConcurrent: 1, wrapExecutor: func(server.Executor) server.Executor { return exec }})
	t.Cleanup(func() { close(exec.release) }) // runs before the server's cleanups, which wait for scripts
	session := h.connect(t, "")
	callCtx, cancelCall := context.WithCancel(context.Background())
	defer cancelCall()
	go func() {
		_, _ = session.CallTool(callCtx, &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": "return 1;"}})
	}()
	within(t, waitTimeout, "the script to start", exec.started)

	cancelCall() // the client gives up, which closes its HTTP connection
	err := within(t, waitTimeout, "the script's context to end", exec.ended)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the script's context ended with %v, want context canceled", err)
	}
	next := h.connect(t, "")
	nextCtx, cancelNext := context.WithCancel(context.Background())
	defer cancelNext()
	go func() {
		_, _ = next.CallTool(nextCtx, &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": "return 2;"}})
	}()
	within(t, waitTimeout, "a second script to get the one slot the first held", exec.started)
	cancelNext()
	within(t, waitTimeout, "the second script to end", exec.ended)
}

func TestNewScriptsAreRefusedWhileTheServerIsShuttingDown(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	h.srv.Drain(canceled())
	got := execute(t, session, `return 1;`)

	if got.OK || got.Error == nil || got.Error.Type != "shutting_down" {
		t.Fatalf("reply = %+v error=%+v, want shutting_down", got, got.Error)
	}
}

func TestStdioTransportAnswersAToolList(t *testing.T) {
	h := start(t, setup{})
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.srv.ServeStdio(ctx, serverIn, serverOut, time.Second) }()
	session := connectTransport(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})

	listed, err := session.ListTools(context.Background(), nil)
	stop()
	serveErr := within(t, waitTimeout, "ServeStdio to return", done)

	if err != nil || len(listed.Tools) != 3 {
		t.Fatalf("tools=%d err=%v, want 3 tools over stdio", len(listed.Tools), err)
	}
	if serveErr != nil {
		t.Fatalf("ServeStdio = %v, want nil after the stop signal", serveErr)
	}
}

func TestStdioShutdownDeliversTheCanceledReplyOfAScriptItKills(t *testing.T) {
	started := make(chan struct{}, 2)
	h := start(t, setup{withDeno: true, limits: runner.Limits{WallTime: time.Minute}, callTimeout: 60 * time.Second, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.srv.ServeStdio(ctx, serverIn, serverOut, 300*time.Millisecond) }()
	session := connectTransport(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})
	finished := executeInBackground(session, `await slow_tool({ms: 30000}); return "never";`)
	within(t, waitTimeout, "the script to start", started)

	stop()
	serveErr := within(t, waitTimeout, "ServeStdio to return", done)
	out := within(t, waitTimeout, "the killed script's reply", finished)

	if serveErr != nil {
		t.Fatalf("ServeStdio = %v, want nil after the stop signal", serveErr)
	}
	if out.err != nil {
		t.Fatalf("the killed script's call failed instead of getting a reply: %v", out.err)
	}
	if got := out.reply; got.OK || got.Error == nil || got.Error.Type != "canceled" {
		t.Fatalf("killed script reply = %+v error=%+v, want a canceled error", got, got.Error)
	}
}

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestTheCatalogueRefreshesWhenTheUpstreamAnnouncesANewToolAndKeepsEveryName(t *testing.T) {
	h := start(t, setup{watchChanges: true})
	session := h.connect(t, "")
	before := searchNames(t, session, "")

	h.fake.AddTextTool("list_projects", "List projects.")
	deadline := time.Now().Add(waitTimeout)
	for !strings.Contains(searchNames(t, session, "projects"), "list_projects") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	after := searchNames(t, session, "")

	if got := searchNames(t, session, "projects"); got != "list_projects" {
		t.Fatalf("search projects = %q, want list_projects after the upstream's announcement", got)
	}
	if strings.Replace(after, "list_projects,", "", 1) != before {
		t.Errorf("names after the refresh = %q, want %q plus list_projects", after, before)
	}
}

func TestABurstOfChangeSignalsCostsOneRefresh(t *testing.T) {
	h := start(t, setup{})
	lister := &scriptedLister{outcomes: []listOutcome{{tools: h.tools}}}
	changed := make(chan struct{}, 8)
	for range 8 {
		changed <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.srv.RunRefresh(ctx, lister, time.Hour, changed); close(done) }()

	time.Sleep(300 * time.Millisecond) // well past the 20 ms debounce the harness sets
	cancel()
	within(t, waitTimeout, "RunRefresh to return", done)

	lister.mu.Lock()
	defer lister.mu.Unlock()
	if lister.calls != 1 {
		t.Fatalf("the upstream was listed %d times for 8 signals in one burst, want 1", lister.calls)
	}
}
