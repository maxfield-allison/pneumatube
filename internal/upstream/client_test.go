package upstream_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const testSecret = "tok-9f8e7d6c5b4a-not-for-output"

// connect starts the fake server and returns a client for it. Handler wraps the fake when set.
func connect(t *testing.T, wrap func(http.Handler) http.Handler, mutate func(*upstream.Options)) *upstream.Client {
	t.Helper()
	h := fakemcp.Handler(fakemcp.Options{})
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	// A slow tool can still be running when the test ends; drop its connection instead of
	// waiting for it.
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	opts := upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 5 * time.Second, CallTimeout: 5 * time.Second,
		Headers: []upstream.Header{{Name: "X-Test-Token", Value: secret.New(testSecret)}},
	}
	if mutate != nil {
		mutate(&opts)
	}
	c, err := upstream.Connect(context.Background(), opts)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() }) // best effort: the test server may already be gone
	return c
}

func call(t *testing.T, c *upstream.Client, tool, args string) (upstream.Result, error) {
	t.Helper()
	return c.CallTool(context.Background(), tool, json.RawMessage(args))
}

func TestListToolsFollowsEveryPageOfTheUpstream(t *testing.T) {
	c := connect(t, nil, nil)

	tools, skipped, err := c.ListTools(context.Background())

	if err != nil || len(skipped) != 0 {
		t.Fatalf("err = %v, skipped = %v, want neither", err, skipped)
	}
	// The fake lists 20 tools five at a time, so this crosses four pages.
	if len(tools) != 20 {
		t.Fatalf("got %d tools, want 20", len(tools))
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		seen[tool.Name] = true
	}
	for _, want := range []string{"list_items", "slow_tool", "filler_tool_12", "legacy-Search.Docs"} {
		if !seen[want] {
			t.Errorf("tool %q missing from the list", want)
		}
	}
}

func TestListToolsCarriesSchemasAndAnnotations(t *testing.T) {
	c := connect(t, nil, nil)

	tools, _, err := c.ListTools(context.Background())

	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]upstream.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	list, create := byName["list_items"], byName["create_item"]
	if !list.HasAnnotations || !list.Annotations.ReadOnly || list.OutputSchema == nil || list.InputSchema == nil {
		t.Errorf("list_items = %+v, want read-only annotations and both schemas", list)
	}
	if create.HasAnnotations || create.OutputSchema != nil {
		t.Errorf("create_item = %+v, want no annotations and no output schema", create)
	}
}

func TestCallToolReturnsStructuredContentWhenTheUpstreamSuppliesIt(t *testing.T) {
	c := connect(t, nil, nil)

	res, err := call(t, c, "list_items", `{"status":"open"}`)

	if err != nil {
		t.Fatal(err)
	}
	// The upstream's JSON object arrives decoded, so keys come back in name order.
	want := `{"items":[{"id":1,"owner_id":7,"status":"open","title":"Fix login redirect"},{"id":3,"owner_id":7,"status":"open","title":"Update the guide"}],"total":2}`
	if res.Kind != upstream.KindStructured || string(res.Value) != want {
		t.Fatalf("kind = %q value = %s, want structured %s", res.Kind, res.Value, want)
	}
}

func TestCallToolParsesTextAsJSONWhenItParses(t *testing.T) {
	c := connect(t, nil, nil)

	res, err := call(t, c, "get_user", `{"id":7}`)

	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != upstream.KindJSON || string(res.Value) != `{"id":7,"name":"Ann"}` {
		t.Fatalf("kind = %q value = %s, want JSON {\"id\":7,\"name\":\"Ann\"}", res.Kind, res.Value)
	}
}

func TestCallToolReturnsPlainTextAsAString(t *testing.T) {
	c := connect(t, nil, nil)

	res, err := call(t, c, "echo", `{"text":"hello <b>"}`)

	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal(res.Value, &got); err != nil || got != "echo: hello <b>" || res.Kind != upstream.KindText {
		t.Fatalf("kind = %q value = %s, want the text %q", res.Kind, res.Value, "echo: hello <b>")
	}
}

func TestCallToolGivesEachResultAnIdThatNamesItsOrigin(t *testing.T) {
	c := connect(t, nil, nil)

	first, _ := call(t, c, "echo", `{"text":"a"}`)
	second, _ := call(t, c, "get_user", `{"id":8}`)

	if first.ID.String() != "fake/echo#1" || second.ID.String() != "fake/get_user#2" {
		t.Fatalf("ids = %q and %q, want fake/echo#1 and fake/get_user#2", first.ID, second.ID)
	}
	if bytes.Contains(second.Value, []byte("get_user#")) {
		t.Fatalf("the id leaked into the value the script sees: %s", second.Value)
	}
}

func TestCallToolReportsAToolErrorWithTheUpstreamsMessage(t *testing.T) {
	c := connect(t, nil, nil)

	res, err := call(t, c, "always_fails", `{}`)

	var toolErr *upstream.ToolError
	if !errors.As(err, &toolErr) || toolErr.Message != "backend exploded: code 42" || toolErr.Tool != "always_fails" {
		t.Fatalf("err = %v, want a ToolError carrying the upstream's message", err)
	}
	if res.ID.String() != "fake/always_fails#1" {
		t.Fatalf("id = %q, want it recorded even for an error", res.ID)
	}
}

func TestCallToolStopsASlowToolAtTheCallTimeout(t *testing.T) {
	c := connect(t, nil, func(o *upstream.Options) { o.CallTimeout = 300 * time.Millisecond })
	began := time.Now()

	_, err := call(t, c, "slow_tool", `{"ms":1500}`)

	var callErr *upstream.CallError
	if !errors.As(err, &callErr) || !errors.Is(err, upstream.ErrTimeout) {
		t.Fatalf("err = %v, want a timeout CallError", err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("the call took %s, want it stopped near the 300ms timeout", took)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error %q names the upstream address", err)
	}
}

func TestCallToolStaysUsableAfterATimeout(t *testing.T) {
	c := connect(t, nil, func(o *upstream.Options) { o.CallTimeout = 300 * time.Millisecond })
	_, _ = call(t, c, "slow_tool", `{"ms":1500}`) // the timeout is the point; its error is checked elsewhere

	res, err := call(t, c, "echo", `{"text":"still here"}`)

	if err != nil || string(res.Value) != `"echo: still here"` {
		t.Fatalf("res = %s err = %v, want the session to keep working", res.Value, err)
	}
}

func TestCallToolRefusesAResultLargerThanTheLimit(t *testing.T) {
	c := connect(t, nil, func(o *upstream.Options) { o.MaxResponseBytes = 2048 })

	_, err := call(t, c, "echo", `{"text":"`+strings.Repeat("x", 4000)+`"}`)

	var callErr *upstream.CallError
	if !errors.As(err, &callErr) || !errors.Is(err, upstream.ErrTooLarge) {
		t.Fatalf("err = %v, want a too-large CallError", err)
	}
}

func TestCallToolReconnectsAfterAnOversizedResponseBrokeTheSession(t *testing.T) {
	c := connect(t, nil, func(o *upstream.Options) { o.MaxResponseBytes = 2048 })
	_, _ = call(t, c, "echo", `{"text":"`+strings.Repeat("x", 4000)+`"}`) // the failure is checked in the test above

	res, err := call(t, c, "echo", `{"text":"small"}`)

	if err != nil || string(res.Value) != `"echo: small"` {
		t.Fatalf("res = %s err = %v, want the next call to work on a fresh session", res.Value, err)
	}
}

func TestCallToolReportsAnUnknownToolAsAProtocolRejection(t *testing.T) {
	c := connect(t, nil, nil)

	_, err := call(t, c, "no_such_tool", `{}`)

	if !errors.Is(err, upstream.ErrRejected) {
		t.Fatalf("err = %v, want a rejection", err)
	}
}

func TestConnectNeverPutsAHeaderValueInAnErrorOrALog(t *testing.T) {
	var logs bytes.Buffer
	srv := httptest.NewServer(fakemcp.RequireHeader("X-Test-Token", "the-right-value", fakemcp.Handler(fakemcp.Options{})))
	t.Cleanup(srv.Close)

	_, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 3 * time.Second, CallTimeout: time.Second,
		Headers: []upstream.Header{{Name: "X-Test-Token", Value: secret.New(testSecret)}},
		Logger:  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})

	if err == nil {
		t.Fatal("Connect succeeded with a wrong token, want a failure")
	}
	if strings.Contains(err.Error(), testSecret) || strings.Contains(logs.String(), testSecret) {
		t.Fatalf("the header value leaked: error %q, logs %q", err, logs.String())
	}
}

func TestConnectSendsTheConfiguredHeaderOnEveryRequest(t *testing.T) {
	var got []string
	record := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.Header.Get("X-Test-Token"))
			h.ServeHTTP(w, r)
		})
	}
	c := connect(t, record, nil)
	_, _ = call(t, c, "echo", `{"text":"x"}`) // only the headers matter here

	if len(got) < 2 {
		t.Fatalf("saw %d requests, want the handshake and the call", len(got))
	}
	for i, v := range got {
		if v != testSecret {
			t.Errorf("request %d carried header %q, want the configured value", i, v)
		}
	}
}

func TestConnectDoesNotFollowRedirectsWithItsHeaders(t *testing.T) {
	var leaked bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("X-Test-Token") != ""
	}))
	t.Cleanup(elsewhere.Close)
	redirector := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	t.Cleanup(redirector.Close)

	_, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: redirector.URL, ConnectTimeout: 2 * time.Second, CallTimeout: time.Second,
		Headers: []upstream.Header{{Name: "X-Test-Token", Value: secret.New(testSecret)}},
	})

	if err == nil || leaked {
		t.Fatalf("err = %v, leaked = %v, want a refusal that sent nothing to the other host", err, leaked)
	}
}
