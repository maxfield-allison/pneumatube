package upstream_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	oldToken    = "tok-old-3c1f9a-not-for-output"
	newToken    = "tok-new-7b2e4d-not-for-output"
	tokenHeader = "X-Test-Token"
)

// tokenSource is a credential that a test rewrites, as an operator rewrites a token file.
type tokenSource struct {
	mu      sync.Mutex
	value   string
	err     error
	reloads int
}

func (s *tokenSource) set(value string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value, s.err = value, err
}

// reload is the Options.ReloadHeaders function.
func (s *tokenSource) reload() ([]upstream.Header, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloads++
	if s.err != nil {
		return nil, s.err
	}
	return []upstream.Header{{Name: tokenHeader, Value: secret.New(s.value)}}, nil
}

func (s *tokenSource) reloadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloads
}

// gatedUpstream is the fake behind a token gate, on an address that survives restarts.
type gatedUpstream struct {
	fake    *fakemcp.Fake
	gate    *fakemcp.Gate
	gateway *fakemcp.Gateway
	token   *tokenSource
	logs    *syncBuffer
	// changed receives a signal for each tool-list-changed notification, when the client watches.
	changed chan struct{}
	client  *upstream.Client
}

// startGated connects a client that holds oldToken to a gateway that requires oldToken.
func startGated(t *testing.T, mutate func(*upstream.Options)) *gatedUpstream {
	t.Helper()
	g := &gatedUpstream{
		fake:    fakemcp.New(fakemcp.Options{}),
		gate:    fakemcp.NewGate(tokenHeader, oldToken),
		token:   &tokenSource{value: oldToken},
		logs:    &syncBuffer{},
		changed: make(chan struct{}, 1024),
	}
	var err error
	g.gateway, err = fakemcp.NewGateway(func() http.Handler { return g.gate.Wrap(g.fake.Handler()) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.gateway.Stop)
	opts := upstream.Options{
		Name: "fake", URL: g.gateway.URL(), ConnectTimeout: 5 * time.Second, CallTimeout: 5 * time.Second,
		Headers:       []upstream.Header{{Name: tokenHeader, Value: secret.New(oldToken)}},
		ReloadHeaders: g.token.reload,
		Logger:        slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mutate != nil {
		mutate(&opts)
	}
	if opts.OnToolsChanged != nil {
		opts.OnToolsChanged = func() {
			select {
			case g.changed <- struct{}{}:
			default:
			}
		}
	}
	g.client, err = upstream.Connect(context.Background(), opts)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = g.client.Close() }) // best effort: the gateway may be stopped by then
	return g
}

// watching makes startGated ask for the tool-change watch.
func watching(o *upstream.Options) { o.OnToolsChanged = func() {} }

// echoOK calls echo and fails the test unless the call works.
func echoOK(t *testing.T, c *upstream.Client) {
	t.Helper()
	res, err := call(t, c, "echo", `{"text":"ping"}`)
	if err != nil || string(res.Value) != `"echo: ping"` {
		t.Fatalf("echo = %s, %v, want the call to work", res.Value, err)
	}
}

// assertNoToken fails when text holds either token.
func assertNoToken(t *testing.T, what, text string) {
	t.Helper()
	for _, token := range []string{oldToken, newToken} {
		if strings.Contains(text, token) {
			t.Errorf("%s holds a token value: %q", what, text)
		}
	}
}

func TestCallToolSaysThatTheUpstreamRefusedTheCredential(t *testing.T) {
	g := startGated(t, nil)
	g.token.set(oldToken, nil) // the file still holds the refused value
	g.gate.Require(newToken)
	began := time.Now()

	_, err := call(t, g.client, "echo", `{"text":"ping"}`)

	var callErr *upstream.CallError
	if !errors.As(err, &callErr) || !errors.Is(err, upstream.ErrUnauthorized) {
		t.Fatalf("err = %v, want a CallError that is ErrUnauthorized", err)
	}
	if !strings.Contains(err.Error(), "the upstream refused the credential") {
		t.Errorf("error text = %q, want it to say plainly that the credential was refused", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the call took %s, want a prompt refusal rather than a wait for the timeout", took)
	}
	assertNoToken(t, "the error text", err.Error())
	assertNoToken(t, "the log", g.logs.String())
}

func TestCallToolUsesARewrittenTokenAfterOneRefusalWithoutReconnecting(t *testing.T) {
	g := startGated(t, nil)
	echoOK(t, g.client)
	g.gate.Require(newToken)
	g.token.set(newToken, nil)
	refusedBefore := g.gate.Refused()

	echoOK(t, g.client)

	if got := g.gate.Refused() - refusedBefore; got != 1 {
		t.Errorf("the upstream refused %d requests, want exactly the one that found the old token", got)
	}
	logs := g.logs.String()
	if !strings.Contains(logs, "using the value read again") || strings.Contains(logs, "reconnected") {
		t.Errorf("log = %q, want the reload logged and no new session", logs)
	}
	assertNoToken(t, "the log", logs)
	echoOK(t, g.client) // the new value is kept: no further refusal
	if got := g.gate.Refused() - refusedBefore; got != 1 {
		t.Errorf("the upstream refused %d requests after a third call, want still 1", got)
	}
}

func TestCallToolRepeatsARefusedRequestAtMostOnce(t *testing.T) {
	g := startGated(t, nil)
	g.gate.Require(newToken)
	g.token.set("tok-another-wrong-value", nil)
	refusedBefore := g.gate.Refused()

	_, err := call(t, g.client, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	if got := g.gate.Refused() - refusedBefore; got != 2 {
		t.Errorf("the upstream saw %d refused requests, want 2: the first try and one repeat", got)
	}
}

func TestCallToolDoesNotRepeatARequestWhenTheTokenFileHoldsTheRefusedValue(t *testing.T) {
	g := startGated(t, nil)
	g.gate.Require(newToken)
	refusedBefore := g.gate.Refused()

	_, err := call(t, g.client, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	if got := g.gate.Refused() - refusedBefore; got != 1 {
		t.Errorf("the upstream saw %d refused requests, want 1: a repeat with the same value cannot succeed", got)
	}
}

func TestCallToolRecoversWithoutRestartWhenTheTokenIsRenewedAfterRefusals(t *testing.T) {
	g := startGated(t, nil)
	g.gate.Require(newToken)
	_, firstErr := call(t, g.client, "echo", `{"text":"ping"}`)
	_, secondErr := call(t, g.client, "echo", `{"text":"ping"}`)

	g.token.set(newToken, nil)
	echoOK(t, g.client)

	if !errors.Is(firstErr, upstream.ErrUnauthorized) || !errors.Is(secondErr, upstream.ErrUnauthorized) {
		t.Fatalf("errors before the renewal = %v and %v, want both refused", firstErr, secondErr)
	}
}

func TestCallToolKeepsTheOldTokenAndSaysSoWhenTheTokenFileCannotBeRead(t *testing.T) {
	for name, readErr := range map[string]error{
		"missing":    errors.New("reading the secret file: open /run/secrets/upstream: no such file or directory"),
		"empty":      errors.New("the secret file /run/secrets/upstream is empty"),
		"unreadable": errors.New("reading the secret file: open /run/secrets/upstream: permission denied"),
	} {
		t.Run(name, func(t *testing.T) {
			g := startGated(t, nil)
			g.gate.Require(newToken)
			g.token.set("", readErr)

			_, err := call(t, g.client, "echo", `{"text":"ping"}`)

			if !errors.Is(err, upstream.ErrUnauthorized) {
				t.Fatalf("err = %v, want ErrUnauthorized and no crash", err)
			}
			logs := g.logs.String()
			if !strings.Contains(logs, "could not be read again") || !strings.Contains(logs, "/run/secrets/upstream") {
				t.Errorf("log = %q, want a warning that names the file", logs)
			}
			assertNoToken(t, "the log", logs)
			g.token.set(newToken, nil)
			echoOK(t, g.client) // the next refusal reads the repaired file
		})
	}
}

func TestListToolsSaysThatTheUpstreamRefusedTheCredentialAndRecoversOnceItIsRenewed(t *testing.T) {
	g := startGated(t, nil)
	g.gate.Require(newToken)

	_, _, err := g.client.ListTools(context.Background())

	if !errors.Is(err, upstream.ErrUnauthorized) && !strings.Contains(fmt.Sprint(err), "the upstream refused the credential") {
		t.Fatalf("err = %v, want the refusal named", err)
	}
	assertNoToken(t, "the error text", fmt.Sprint(err))
	g.token.set(newToken, nil)
	tools, _, err := g.client.ListTools(context.Background())
	if err != nil || len(tools) != 20 {
		t.Fatalf("ListTools after the renewal = %d tools, %v, want all 20", len(tools), err)
	}
}

func TestConcurrentCallsShareOneReloadWhenTheTokenIsRenewed(t *testing.T) {
	g := startGated(t, nil)
	echoOK(t, g.client)
	g.gate.Require(newToken)
	g.token.set(newToken, nil)
	const callers = 8
	errs := make(chan error, callers)

	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := call(t, g.client, "echo", `{"text":"ping"}`)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("a concurrent call failed: %v", err)
		}
	}
	if got := g.token.reloadCount(); got != 1 {
		t.Errorf("the token was read %d times, want once for all %d callers", got, callers)
	}
}

func TestConnectWithARefusedCredentialSaysSoAndReadsTheTokenAgainFirst(t *testing.T) {
	g := startGated(t, nil)
	g.gate.Require(newToken)

	_, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: g.gateway.URL(), ConnectTimeout: 2 * time.Second, CallTimeout: time.Second,
		Headers: []upstream.Header{{Name: tokenHeader, Value: secret.New(oldToken)}}, ReloadHeaders: g.token.reload,
	})

	if err == nil || !strings.Contains(err.Error(), "the upstream refused the credential") {
		t.Fatalf("Connect error = %v, want the refusal named", err)
	}
	assertNoToken(t, "the Connect error", err.Error())
	g.token.set(newToken, nil)
	c, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: g.gateway.URL(), ConnectTimeout: 2 * time.Second, CallTimeout: time.Second,
		Headers: []upstream.Header{{Name: tokenHeader, Value: secret.New(oldToken)}}, ReloadHeaders: g.token.reload,
	})
	if err != nil {
		t.Fatalf("Connect with a stale token and a renewed file: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() }) // best effort at the end of the test
}

// startedCall runs a slow call and returns once the upstream has begun serving it.
func startedCall(t *testing.T, g *gatedUpstream) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := call(t, g.client, "slow_tool", `{"ms":20000}`)
		done <- err
	}()
	deadline := time.Now().Add(changeWait)
	for g.fake.PeakToolCalls() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("the upstream never began serving the slow call")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return done
}

func TestCallInFlightFailsAtOnceWhenTheUpstreamStopsAndNamesIt(t *testing.T) {
	g := startGated(t, func(o *upstream.Options) { o.CallTimeout = 10 * time.Second })
	done := startedCall(t, g)

	g.gateway.Stop()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the call in flight did not end within 5s of the upstream stopping, want it to fail long before its 10s timeout")
	}

	if !errors.Is(err, upstream.ErrUnavailable) || errors.Is(err, upstream.ErrTimeout) {
		t.Fatalf("err = %v, want ErrUnavailable and not a timeout", err)
	}
	if !strings.Contains(err.Error(), "the upstream is unavailable") {
		t.Errorf("error text = %q, want it to say the upstream is unavailable", err)
	}
}

func TestCallsFailWhileTheUpstreamIsDownAndWorkAgainOnTheSameClientWhenItReturns(t *testing.T) {
	g := startGated(t, nil)
	echoOK(t, g.client)
	g.gateway.Stop()

	_, downErr := call(t, g.client, "echo", `{"text":"ping"}`)
	if err := g.gateway.Start(); err != nil {
		t.Fatal(err)
	}

	if !errors.Is(downErr, upstream.ErrUnavailable) {
		t.Errorf("a call while the upstream was down = %v, want ErrUnavailable", downErr)
	}
	echoOK(t, g.client)
	echoOK(t, g.client)
}

func TestFirstCallAfterTheUpstreamForgotItsSessionsSucceedsOnANewSession(t *testing.T) {
	g := startGated(t, nil)
	echoOK(t, g.client)
	g.gateway.ForgetSessions() // the connection stays open, and the old session id is now unknown

	echoOK(t, g.client)

	if logs := g.logs.String(); !strings.Contains(logs, "no longer knows the session") {
		t.Errorf("log = %q, want the lost session noted", logs)
	}
}

func TestListToolsAfterTheUpstreamForgotItsSessionsSucceedsOnANewSession(t *testing.T) {
	g := startGated(t, nil)
	g.gateway.ForgetSessions()

	tools, _, err := g.client.ListTools(context.Background())

	if err != nil || len(tools) != 20 {
		t.Fatalf("ListTools after the sessions were forgotten = %d tools, %v, want all 20 without waiting for a call", len(tools), err)
	}
}

func TestTheWatchReconnectsAfterARestartAndKeepsReportingChanges(t *testing.T) {
	g := startGated(t, watching)
	g.gateway.Stop()
	if err := g.gateway.Start(); err != nil {
		t.Fatal(err)
	}

	waitForChange(t, g.changed) // a reconnected watch reports once, since a change may have been missed
	g.fake.AddTextTool("after_restart", "Added after the upstream restarted.")
	waitForChange(t, g.changed)

	tools, _, err := g.client.ListTools(context.Background())
	if err != nil || !strings.Contains(toolNamesOf(tools), "after_restart") {
		t.Fatalf("tools = %q, err = %v, want the tool added after the restart", toolNamesOf(tools), err)
	}
}

func TestRestartsLeaveNoGoroutineOfTheClientBehind(t *testing.T) {
	baseline := clientGoroutines()
	g := startGated(t, watching)
	for range 2 {
		g.gateway.Stop()
		if err := g.gateway.Start(); err != nil {
			t.Fatal(err)
		}
		waitForChange(t, g.changed)
		echoOK(t, g.client)
	}

	if err := g.client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	g.gateway.Stop()

	deadline := time.Now().Add(changeWait)
	for clientGoroutines() > baseline && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := clientGoroutines(); got > baseline {
		t.Fatalf("%d goroutines of the upstream client remain after Close, want %d:\n%s", got, baseline, clientStacks())
	}
}

// toolNamesOf joins the tool names, for a message.
func toolNamesOf(tools []upstream.Tool) string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return strings.Join(names, ",")
}

// clientStacks returns the stacks of the goroutines that are running code of the upstream package.
func clientStacks() string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var mine []string
	for _, stack := range strings.Split(string(buf), "\n\n") {
		// The test package is "upstream_test", so only the package under test matches this.
		if strings.Contains(stack, "github.com/maxfield-allison/pneumatube/internal/upstream.") {
			mine = append(mine, stack)
		}
	}
	return strings.Join(mine, "\n\n")
}

func clientGoroutines() int {
	stacks := clientStacks()
	if stacks == "" {
		return 0
	}
	return strings.Count(stacks, "\n\n") + 1
}
