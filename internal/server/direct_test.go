package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

type directCaller struct {
	calls int
	args  json.RawMessage
	value json.RawMessage
	err   error
	wait  bool
	// cause is why the context of a waiting call ended.
	cause error
}

func (c *directCaller) CallTool(ctx context.Context, _ string, args json.RawMessage) (upstream.Result, error) {
	c.calls++
	c.args = args
	if c.wait {
		<-ctx.Done()
		c.cause = context.Cause(ctx)
		return upstream.Result{}, ctx.Err()
	}
	return upstream.Result{Value: c.value}, c.err
}

func directFixture(t *testing.T, caller *directCaller) (*Server, *profile, upstream.Tool) {
	t.Helper()
	filter, err := policy.New(policy.Config{AllowWrites: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	tool := upstream.Tool{HasAnnotations: true, Name: "read", InputSchema: map[string]any{"type": "object"}, Annotations: upstream.Annotations{ReadOnly: true}}
	s, err := New(Options{Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: "typescript", Filter: filter, MaxConcurrent: 1, Caller: caller, Executor: neverExecutor{}}, []upstream.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.kill)
	return s, s.profiles[0], tool
}

func directRequest(args string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(args)}}
}

func TestValidateDirectTools(t *testing.T) {
	for _, names := range [][]string{{"*"}, {"read", "read"}, {strings.Repeat("a", 122)}, make([]string, 33), {"READ"}, {"direct_*"}} {
		if ValidateDirectTools(names) == nil {
			t.Fatalf("accepted %q", names)
		}
	}
	if err := ValidateDirectTools([]string{"read", "write_2"}); err != nil {
		t.Fatal(err)
	}
}

func TestDirectRetainedHandlerRefusesRevocationAndChangedSchemas(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`{"answer":42}`)}
	s, p, tool := directFixture(t, c)
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, nil)
	result, err := handler(context.Background(), directRequest(`{"n":9007199254740993}`))
	if err != nil || result.IsError || c.calls != 1 || string(c.args) != `{"n":9007199254740993}` {
		t.Fatalf("first call: %+v %v calls=%d", result, err, c.calls)
	}
	if got, ok := result.StructuredContent.(json.RawMessage); !ok || string(got) != string(c.value) {
		t.Fatalf("shape=%#v", result.StructuredContent)
	}
	tool.InputSchema = map[string]any{"type": "object", "required": []string{"new"}}
	s.SetTools([]upstream.Tool{tool})
	result, _ = handler(context.Background(), directRequest(`{}`))
	if !result.IsError || c.calls != 1 {
		t.Fatal("stale schema handler reached caller")
	}
	deny, err := policy.New(policy.Config{Deny: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}
	p.cfg.Filter = deny
	s.SetTools([]upstream.Tool{tool})
	result, _ = handler(context.Background(), directRequest(`{}`))
	if !result.IsError || c.calls != 1 {
		t.Fatal("policy denied handler reached caller")
	}
	s.SetTools(nil)
	result, _ = handler(context.Background(), directRequest(`{}`))
	if !result.IsError || c.calls != 1 {
		t.Fatal("revoked handler reached caller")
	}
}

func TestDirectWriteRequiresExactPredicateAtExposureAndCall(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`true`)}
	s, p, tool := directFixture(t, c)
	tool.Annotations.ReadOnly = false
	s.SetTools([]upstream.Tool{tool})
	fn, _ := p.view.Load().visible.Lookup("read")
	if def, _ := p.directTool(fn, nil); def != nil {
		t.Fatal("write exposed without explicit permission")
	}
	allowed := true
	def, handler := p.directTool(fn, func(name string) bool { return allowed && name == "read" })
	if def == nil {
		t.Fatal("explicit write not exposed")
	}
	allowed = false
	res, _ := handler(context.Background(), directRequest(`{}`))
	if !res.IsError || c.calls != 0 {
		t.Fatal("revoked write dispatched")
	}
}

func TestDirectRefusesContradictoryAnnotationsAcrossRefresh(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`true`)}
	s, p, tool := directFixture(t, c)
	allowed := func(name string) bool { return name == "read" }
	read, _ := p.view.Load().visible.Lookup("read")
	_, oldHandler := p.directTool(read, allowed)
	destructive := true
	tool.Annotations.Destructive = &destructive
	s.SetTools([]upstream.Tool{tool})

	contradictory, ok := p.view.Load().visible.Lookup("read")
	if !ok || contradictory.Class != catalogue.ClassWrite {
		t.Fatalf("expected write classification, got %+v", contradictory)
	}
	if def, _ := p.directTool(contradictory, allowed); def != nil {
		t.Fatal("contradictory annotations were published")
	}
	res, _ := oldHandler(context.Background(), directRequest(`{}`))
	if !res.IsError || c.calls != 0 {
		t.Fatal("stale read handler dispatched the contradictory definition")
	}
}

func TestDirectBoundsFailuresAndNoRetry(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`"hello"`)}
	_, p, _ := directFixture(t, c)
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, nil)
	for _, args := range []string{`[]`, `null`, `{`, `{"x":"` + strings.Repeat("x", runner.MaxCallArgsBytes) + `"}`} {
		res, _ := handler(context.Background(), directRequest(args))
		if !res.IsError || c.calls != 0 {
			t.Fatal("invalid args dispatched")
		}
	}
	res, _ := handler(context.Background(), directRequest(`{}`))
	if res.IsError || res.Content[0].(*mcp.TextContent).Text != "hello" {
		t.Fatalf("string shape=%+v", res)
	}
	c.err = errors.New("secret hostname credential")
	res, _ = handler(context.Background(), directRequest(`{}`))
	if !res.IsError || c.calls != 2 || strings.Contains(res.Content[0].(*mcp.TextContent).Text, "secret") {
		t.Fatal("failure leaked detail or retried")
	}
	c.err = nil
	c.value = json.RawMessage(`"` + strings.Repeat("x", 33000) + `"`)
	res, _ = handler(context.Background(), directRequest(`{}`))
	if !res.IsError {
		t.Fatal("oversize result accepted")
	}
	c.wait = true
	p.cfg.Limits.CallTimeout = 10 * time.Millisecond
	res, _ = handler(context.Background(), directRequest(`{}`))
	if !res.IsError || c.calls != 4 {
		t.Fatal("timeout not bounded or retried")
	}
	held := p.srv.admit.tryAcquire(&p.slots)
	if held == nil {
		t.Fatal("no slot was free to hold")
	}
	res, _ = handler(context.Background(), directRequest(`{}`))
	held()
	if !res.IsError || c.calls != 4 {
		t.Fatal("busy call dispatched")
	}
}

func TestDirectMCPRefreshReplacesDefinitionsAndRemovesRevokedTools(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`{"answer":42}`)}
	s, p, tool := directFixture(t, c)
	p.syncDirectTools([]string{"read", "missing"}, nil)
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL + EndpointPath, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, def := range list.Tools {
		if strings.HasPrefix(def.Name, "direct_") {
			names = append(names, def.Name)
		}
	}
	if !reflect.DeepEqual(names, []string{"direct_read"}) {
		t.Fatalf("tools=%v", names)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "direct_read", Arguments: map[string]any{}})
	if err != nil || res.IsError || c.calls != 1 {
		t.Fatalf("MCP call=%+v %v", res, err)
	}
	tool.InputSchema = map[string]any{"type": "object", "required": []string{"new"}}
	s.SetTools([]upstream.Tool{tool})
	p.syncDirectTools([]string{"read"}, nil)
	list, err = session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, def := range list.Tools {
		if def.Name == "direct_read" {
			raw, _ := json.Marshal(def.InputSchema)
			found = strings.Contains(string(raw), `"new"`)
		}
	}
	if !found {
		t.Fatal("new input schema not advertised")
	}
	s.SetTools(nil)
	p.syncDirectTools([]string{"read"}, nil)
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "direct_read", Arguments: map[string]any{}})
	if err == nil || c.calls != 1 {
		t.Fatal("removed direct tool callable")
	}
}

func TestDirectPreservesNonStringJSONShapes(t *testing.T) {
	c := &directCaller{}
	_, p, _ := directFixture(t, c)
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, nil)
	for _, value := range []string{"null", "false", "42", "[1,2]", "{}"} {
		c.value = json.RawMessage(value)
		res, err := handler(context.Background(), directRequest(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", value, err, res)
		}
		raw, ok := res.StructuredContent.(json.RawMessage)
		if !ok || string(raw) != value {
			t.Fatalf("%s shape=%#v", value, res.StructuredContent)
		}
	}
}

func TestDirectWriteAliasCannotInheritCanonicalAuthority(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`true`)}
	s, p, tool := directFixture(t, c)
	tool.Annotations.ReadOnly = false
	s.SetTools([]upstream.Tool{tool})
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, func(string) bool { return true })
	tool.Name = "read!"
	s.SetTools([]upstream.Tool{tool})
	names := p.view.Load().visible.Names()
	if len(names) != 1 {
		t.Fatalf("alias catalogue=%v", names)
	}
	alias, ok := p.view.Load().visible.Lookup(names[0])
	if !ok || alias.Name == alias.Tool {
		t.Fatalf("expected noncanonical write: %+v", alias)
	}
	if def, _ := p.directTool(alias, func(string) bool { return true }); def != nil {
		t.Fatal("write alias exposed")
	}
	res, _ := handler(context.Background(), directRequest(`{}`))
	if !res.IsError || c.calls != 0 {
		t.Fatal("canonical write drift reached caller")
	}
}

func TestDirectConcurrentCataloguePublicationHasOneFinalDefinition(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`true`)}
	s, p, tool := directFixture(t, c)
	p.cfg.DirectTools = []string{"read"}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Go(func() {
			for j := 0; j < 10; j++ {
				s.SetTools([]upstream.Tool{tool})
			}
		})
	}
	group.Wait()
	s.SetTools(nil)
	if _, ok := p.view.Load().visible.Lookup("read"); ok {
		t.Fatal("removed function visible after final publication")
	}
}

func TestServerRejectsInvalidDirectOptions(t *testing.T) {
	c := &directCaller{}
	s, _, _ := directFixture(t, c)
	opts := s.opts
	opts.DirectTools = []string{"*"}
	if _, err := New(opts, nil); err == nil {
		t.Fatal("server accepted invalid default direct options")
	}
	opts.DirectTools = nil
	opts.Profiles = []Profile{{Name: "bad", Filter: opts.Filter, DefaultLanguage: opts.DefaultLanguage, DirectTools: []string{"read", "read"}}}
	if _, err := New(opts, nil); err == nil {
		t.Fatal("server accepted invalid named direct options")
	}
}

func TestDirectFailureTextEndsWithAParseableRetryWord(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"the upstream is unavailable", upstream.ErrUnavailable, "; retry: later"},
		{"the upstream timed out", upstream.ErrTimeout, "; retry: later"},
		{"the upstream rejected the request", upstream.ErrRejected, "; retry: no"},
		{"the upstream refused the credential", upstream.ErrUnauthorized, "; retry: no"},
		{"the response was too large", upstream.ErrTooLarge, "; retry: no"},
		{"the tool reported an error", &upstream.ToolError{Tool: "read", Message: "boom"}, "; retry: no"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &directCaller{err: tt.err}
			_, p, _ := directFixture(t, c)
			fn, _ := p.view.Load().visible.Lookup("read")
			_, handler := p.directTool(fn, nil)

			res, _ := handler(context.Background(), directRequest(`{}`))

			got := res.Content[0].(*mcp.TextContent).Text
			if !res.IsError || !strings.HasSuffix(got, tt.want) {
				t.Fatalf("result = %q error=%v, want a failure that ends %q", got, res.IsError, tt.want)
			}
		})
	}
}

func TestDirectCallTimeLimitEndsTheCallAsItsOwnDeadline(t *testing.T) {
	c := &directCaller{wait: true}
	_, p, _ := directFixture(t, c)
	p.cfg.Limits.CallTimeout = 10 * time.Millisecond
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, nil)

	res, _ := handler(context.Background(), directRequest(`{}`))

	if !res.IsError || !errors.Is(c.cause, guidance.ErrCallDeadline) {
		t.Errorf("error = %v, cause = %v, want a failure caused by the call's time limit", res.IsError, c.cause)
	}
}

func TestDirectRefusalsSayWhetherToRetry(t *testing.T) {
	c := &directCaller{value: json.RawMessage(`1`)}
	_, p, _ := directFixture(t, c)
	fn, _ := p.view.Load().visible.Lookup("read")
	_, handler := p.directTool(fn, nil)

	invalid, _ := handler(context.Background(), directRequest(`[]`))
	held := p.srv.admit.tryAcquire(&p.slots)
	if held == nil {
		t.Fatal("no slot was free to hold")
	}
	busy, _ := handler(context.Background(), directRequest(`{}`))
	held()

	if got := invalid.Content[0].(*mcp.TextContent).Text; !strings.HasSuffix(got, "; retry: no") {
		t.Errorf("invalid arguments = %q, want retry: no", got)
	}
	if got := busy.Content[0].(*mcp.TextContent).Text; !strings.HasSuffix(got, "; retry: later") {
		t.Errorf("busy = %q, want retry: later", got)
	}
}
