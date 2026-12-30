package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	// rotatedSecret is the token the upstream accepts after a rotation.
	rotatedSecret = "upstream-rotated-secret-8d4a"
	// restartWait bounds how long a test waits for a restarted upstream to be noticed.
	restartWait = 30 * time.Second
)

// tokenFile stands in for the file a token is read from: a test rewrites it, and the client reads
// it again when the upstream refuses the token it holds.
type tokenFile struct {
	mu    sync.Mutex
	value string
	err   error
}

func newTokenFile(value string) *tokenFile { return &tokenFile{value: value} }

func (f *tokenFile) write(value string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.value, f.err = value, err
}

func (f *tokenFile) read() ([]upstream.Header, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return []upstream.Header{{Name: upstreamTokenHeader, Value: secret.New(f.value)}}, nil
}

// assertNoSecrets fails when text carries a token value.
func assertNoSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, secretText := range []string{upstreamSecret, rotatedSecret} {
		if strings.Contains(text, secretText) {
			t.Errorf("%s carries a token value", what)
		}
	}
}

// failureMessage returns the text a model reads from a failed reply, every field of it.
func failureMessage(t *testing.T, got reply) string {
	t.Helper()
	if got.OK || got.Error == nil {
		t.Fatalf("ok=%v error=%+v, want a failed script", got.OK, got.Error)
	}
	whole, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	return string(whole)
}

func TestExecuteSaysPlainlyThatTheUpstreamRefusedTheCredentialAndSearchStillAnswers(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: newTokenFile(upstreamSecret).read})
	session := h.connect(t, "")
	h.gate.Require(rotatedSecret)

	got := execute(t, session, `return await echo({text: "x"});`)
	found := call(t, session, "search", map[string]any{"query": "items owner"})
	described := call(t, session, "describe", map[string]any{"names": []string{"echo"}})

	whole := failureMessage(t, got)
	if !strings.Contains(got.Error.Message, "the upstream refused the credential") || got.Error.Function != "echo" {
		t.Errorf("error = %+v, want a message that says the credential was refused, for echo", got.Error)
	}
	if len(got.Calls) != 1 || got.Calls[0].Outcome != "error" {
		t.Errorf("calls = %+v, want one failed call and not a timeout", got.Calls)
	}
	assertNoSecrets(t, "the reply", whole)
	if !strings.HasPrefix(text(t, found), "list_items(") || !strings.Contains(text(t, described), "declare function echo(") {
		t.Errorf("search = %q, describe = %q, want both to answer from the catalogue", text(t, found), text(t, described))
	}
	failed := h.logs.linesWithMsg(t, "upstream call failed")
	if len(failed) != 1 || failed[0]["kind"] != "the upstream refused the credential" || failed[0]["function"] != "echo" {
		t.Errorf("failure log lines = %v, want one that names the refusal and the function", failed)
	}
	assertNoSecrets(t, "the log", h.logs.String())
}

func TestExecuteWorksAgainAfterTheTokenFileIsRewrittenWithoutARestart(t *testing.T) {
	file := newTokenFile(upstreamSecret)
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: file.read})
	session := h.connect(t, "")
	before := execute(t, session, `return await echo({text: "before"});`)
	h.gate.Require(rotatedSecret)
	refused := execute(t, session, `return await echo({text: "refused"});`)

	file.write(rotatedSecret, nil)
	after := execute(t, session, `return await echo({text: "after"});`)

	if !before.OK || string(before.Result) != `"echo: before"` {
		t.Fatalf("before the rotation: ok=%v result=%s", before.OK, before.Result)
	}
	failureMessage(t, refused)
	if !after.OK || string(after.Result) != `"echo: after"` {
		t.Fatalf("after the file was rewritten: ok=%v result=%s error=%+v, want the call to work with no restart", after.OK, after.Result, after.Error)
	}
	assertNoSecrets(t, "the log", h.logs.String())
}

func TestExecuteReadsTheRewrittenTokenOnTheFirstRefusalSoNoScriptFails(t *testing.T) {
	file := newTokenFile(upstreamSecret)
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: file.read})
	session := h.connect(t, "")
	h.gate.Require(rotatedSecret)
	file.write(rotatedSecret, nil)

	got := execute(t, session, `return await echo({text: "x"});`)

	if !got.OK || string(got.Result) != `"echo: x"` {
		t.Fatalf("ok=%v result=%s error=%+v, want the script to succeed on the new token", got.OK, got.Result, got.Error)
	}
	if lines := h.logs.linesWithMsg(t, "the upstream refused the credential; using the value read again from its source"); len(lines) != 1 {
		t.Errorf("reload log lines = %d, want 1", len(lines))
	}
}

func TestExecuteStaysUsableWhenTheTokenFileIsGoneAndWorksOnceItIsBack(t *testing.T) {
	file := newTokenFile(upstreamSecret)
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: file.read})
	session := h.connect(t, "")
	h.gate.Require(rotatedSecret)
	file.write("", errors.New("reading the secret file: open /run/secrets/upstream: no such file or directory"))

	missing := execute(t, session, `return await echo({text: "x"});`)
	file.write(rotatedSecret, nil)
	back := execute(t, session, `return await echo({text: "x"});`)

	failureMessage(t, missing)
	if !strings.Contains(missing.Error.Message, "the upstream refused the credential") {
		t.Errorf("message = %q, want the refusal named", missing.Error.Message)
	}
	if !back.OK {
		t.Fatalf("after the file came back: error=%+v, want success", back.Error)
	}
	if warned := h.logs.linesWithMsg(t, "the upstream refused the credential and it could not be read again"); len(warned) != 1 {
		t.Errorf("warnings = %v, want one that the token could not be read again", warned)
	}
}

// restartingCaller stops the upstream just before its nth call and starts it again once that call
// has failed, so a script sees one call fail while the upstream is down and the next find it back.
type restartingCaller struct {
	inner   dispatch.Caller
	gateway *atomic.Pointer[fakemcp.Gateway]
	downAt  int32
	calls   atomic.Int32
	started atomic.Bool
}

func (c *restartingCaller) CallTool(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error) {
	n := c.calls.Add(1)
	gateway := c.gateway.Load()
	if n == c.downAt {
		gateway.Stop()
	}
	res, err := c.inner.CallTool(ctx, tool, args)
	if n == c.downAt {
		c.started.Store(true)
		if startErr := gateway.Start(); startErr != nil {
			return res, startErr
		}
	}
	return res, err
}

func TestAScriptSeesOneFailedCallWhileTheUpstreamIsDownAndTheNextOneWorks(t *testing.T) {
	var gateway atomic.Pointer[fakemcp.Gateway]
	caller := &restartingCaller{gateway: &gateway, downAt: 2}
	h := start(t, setup{withDeno: true, gated: true, wrapCaller: func(inner dispatch.Caller) dispatch.Caller {
		caller.inner = inner
		return caller
	}})
	gateway.Store(h.gateway)
	session := h.connect(t, "")

	got := execute(t, session, `const a = await echo({text: "one"});
let b;
try { b = await echo({text: "two"}); } catch (e) { b = "failed: " + e.message; }
const c = await echo({text: "three"});
return [a, b, c];`)

	want := `["echo: one","failed: echo: the upstream is unavailable","echo: three"]`
	if !got.OK || string(got.Result) != want {
		t.Fatalf("ok=%v result=%s error=%+v, want %s", got.OK, got.Result, got.Error, want)
	}
	if !caller.started.Load() {
		t.Fatal("the upstream was never started again")
	}
}

func TestAScriptCallsOnAfterTheUpstreamForgotItsSessionsBetweenTwoCalls(t *testing.T) {
	var gateway atomic.Pointer[fakemcp.Gateway]
	h := start(t, setup{withDeno: true, gated: true, wrapCaller: func(inner dispatch.Caller) dispatch.Caller {
		return callerFunc(func(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error) {
			res, err := inner.CallTool(ctx, tool, args)
			if string(args) == `{"text":"one"}` {
				gateway.Load().ForgetSessions()
			}
			return res, err
		})
	}})
	gateway.Store(h.gateway)
	session := h.connect(t, "")

	got := execute(t, session, `return [await echo({text: "one"}), await echo({text: "two"})];`)

	if !got.OK || string(got.Result) != `["echo: one","echo: two"]` {
		t.Fatalf("ok=%v result=%s error=%+v, want both calls to work across the restart", got.OK, got.Result, got.Error)
	}
}

// callerFunc adapts a function to dispatch.Caller.
type callerFunc func(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error)

func (f callerFunc) CallTool(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error) {
	return f(ctx, tool, args)
}

func TestACallInFlightEndsAtOnceWithAClearErrorWhenTheUpstreamStopsAndTheNextScriptWorks(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, callTimeout: restartWait})
	session := h.connect(t, "")
	done := executeInBackground(session, `return await slow_tool({ms: 60000});`)
	deadline := time.Now().Add(restartWait)
	for h.fake.PeakToolCalls() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("the upstream never began serving the slow call")
		}
		time.Sleep(5 * time.Millisecond)
	}

	h.gateway.Stop()
	out := within(t, 10*time.Second, "the call in flight to fail when the upstream stopped", done)
	if err := h.gateway.Start(); err != nil {
		t.Fatal(err)
	}
	next := execute(t, session, `return await echo({text: "back"});`)

	if out.err != nil {
		t.Fatal(out.err)
	}
	failureMessage(t, out.reply)
	if !strings.Contains(out.reply.Error.Message, "the upstream is unavailable") || out.reply.Error.Type == "timeout" {
		t.Errorf("error = %+v, want the upstream named as unavailable and not a timeout", out.reply.Error)
	}
	if !next.OK || string(next.Result) != `"echo: back"` {
		t.Fatalf("next script: ok=%v result=%s error=%+v, want success on the same server", next.OK, next.Result, next.Error)
	}
}

func TestAnIdleServerRefreshesItsCatalogueAfterTheUpstreamRestarts(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, watchChanges: true})
	session := h.connect(t, "")
	h.gateway.Stop()
	if err := h.gateway.Start(); err != nil {
		t.Fatal(err)
	}

	// No script runs. The only way the new tool shows up is a watch that reconnected to the
	// restarted upstream and a refresh that reached it on a new session.
	h.fake.AddTextTool("late_tool", "Added after the upstream restarted.")
	deadline := time.Now().Add(restartWait)
	for !strings.Contains(text(t, call(t, session, "search", map[string]any{"query": "late_tool"})), "late_tool(") {
		if time.Now().After(deadline) {
			t.Fatalf("late_tool never reached the catalogue; log:\n%s", h.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	got := execute(t, session, `return await late_tool({});`)
	if !got.OK || string(got.Result) != `"late_tool ok"` {
		t.Fatalf("ok=%v result=%s error=%+v, want the new tool to run", got.OK, got.Result, got.Error)
	}
}

func TestAnIdleServerRefreshesItsCatalogueWhenTheUpstreamForgetsItsSessions(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, watchChanges: true})
	session := h.connect(t, "")
	h.gateway.ForgetSessions()

	h.fake.AddTextTool("late_tool", "Added after the upstream forgot its sessions.")
	deadline := time.Now().Add(restartWait)
	for !strings.Contains(text(t, call(t, session, "search", map[string]any{"query": "late_tool"})), "late_tool(") {
		if time.Now().After(deadline) {
			t.Fatalf("late_tool never reached the catalogue; log:\n%s", h.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
