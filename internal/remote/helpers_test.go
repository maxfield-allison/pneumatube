package remote_test

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// waitLimit bounds every wait in these tests, so a bug fails them instead of hanging.
const waitLimit = 30 * time.Second

// newSupervisor returns a local Supervisor on the located Deno, or skips the test when there is none.
func newSupervisor(t *testing.T) *runner.Supervisor {
	t.Helper()
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: denotest.Require(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := sup.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return sup
}

// startService serves exec on a loopback port until the test ends and returns the address.
func startService(t *testing.T, exec runner.Executor, cfg remote.ServiceConfig) string {
	t.Helper()
	svc, err := remote.NewService(exec, cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(waitLimit):
			t.Error("Serve did not stop")
		}
	})
	return ln.Addr().String()
}

func newClient(t *testing.T, addr string) *remote.Client {
	t.Helper()
	c, err := remote.NewClient(remote.ClientConfig{Addr: addr})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

// fixture answers each listed function with a canned JSON result and records the names called.
type fixture struct {
	mu      sync.Mutex
	results map[string]string
	called  []string
}

func newFixture(results map[string]string) *fixture { return &fixture{results: results} }

func (f *fixture) names() []string {
	names := make([]string, 0, len(f.results))
	for name := range f.results {
		names = append(names, name)
	}
	return names
}

func (f *fixture) handle(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	f.called = append(f.called, name)
	f.mu.Unlock()
	return json.RawMessage(f.results[name]), nil
}

func (f *fixture) calledCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.called)
}

// request builds a TypeScript request for the fixture's functions.
func request(fx *fixture, code string, limits runner.Limits) runner.Request {
	req := runner.Request{Language: runner.TypeScript, Code: code, Limits: limits}
	if fx != nil {
		req.Functions = fx.names()
		req.Handler = fx.handle
	}
	return req
}
