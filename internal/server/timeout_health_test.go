package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	healthCallTimeout = 500 * time.Millisecond
	hangingCall       = `return await slow_tool({ms: 20000});`
)

// upstreamState reads the state the server holds for the fake upstream.
func upstreamState(t *testing.T, h *harness) health.State {
	t.Helper()
	u, ok := h.health.Upstream("fake")
	if !ok {
		t.Fatal("the upstream is not in the health record")
	}
	return u.State
}

// finishSignal closes done when the first script has ended, every call of it included.
type finishSignal struct {
	server.Executor
	done chan struct{}
}

func (f finishSignal) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	defer close(f.done)
	return f.Executor.Execute(ctx, req)
}

// signalToolCall closes started when the first call of the named tool reaches the upstream.
func signalToolCall(tool string, started chan<- struct{}) func(http.Handler) http.Handler {
	var once sync.Once
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "unreadable request", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"method":"tools/call"`)) && bytes.Contains(body, []byte(`"name":"`+tool+`"`)) {
				once.Do(func() { close(started) })
			}
			next.ServeHTTP(w, r)
		})
	}
}

func TestACallThatTimesOutInAScriptLeavesTheUpstreamDegraded(t *testing.T) {
	h := start(t, setup{withDeno: true, callTimeout: healthCallTimeout, limits: runner.Limits{CallTimeout: healthCallTimeout}, retryAfter: 5 * time.Second})
	session := h.connect(t, "")

	got := execute(t, session, hangingCall)

	if got.Error == nil || got.Error.Kind != "timeout" || got.Error.Retry != "later" || got.Error.RetryAfterMS != 5000 {
		t.Fatalf("error = %+v, want kind timeout, retry later, after 5000 ms", got.Error)
	}
	if state := upstreamState(t, h); state != health.StateDegraded {
		t.Errorf("state = %s, want degraded", state)
	}
	if state := got.Error.Status["state"]; state != string(health.StateDegraded) {
		t.Errorf("status of the reply = %v, want degraded", got.Error.Status)
	}
}

// The end of a script, by the client or by its wall_time, cuts a call short before the call has
// used the time it is allowed, so it says nothing about the upstream.
func TestAScriptThatEndsBeforeItsCallTimesOutLeavesTheUpstreamOk(t *testing.T) {
	tests := []struct {
		name         string
		wall         time.Duration
		clientLeaves bool
	}{
		{"the client cancels the request", 30 * time.Second, true},
		{"the script reaches its wall_time", 2 * time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done, started := make(chan struct{}), make(chan struct{})
			h := start(t, setup{
				withDeno: true, limits: runner.Limits{WallTime: tt.wall, CallTimeout: 5 * time.Second},
				wrapExecutor: func(e server.Executor) server.Executor { return finishSignal{Executor: e, done: done} },
				wrapUpstream: signalToolCall("slow_tool", started),
			})
			session := h.connect(t, "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			replied := make(chan struct{})
			go func() {
				defer close(replied)
				// The reply is not the subject, and a canceled request has none.
				_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": hangingCall}})
			}()

			within(t, testTimeout, "slow_tool to be called", started)
			if tt.clientLeaves {
				cancel()
			}
			within(t, testTimeout, "the script to end", done)
			within(t, testTimeout, "the request to return", replied)

			if state := upstreamState(t, h); state != health.StateOK {
				t.Errorf("state = %s, want ok", state)
			}
		})
	}
}

// returnSignal closes done when the first upstream call has returned, its outcome recorded.
type returnSignal struct {
	dispatch.Caller
	once *sync.Once
	done chan struct{}
}

func (r returnSignal) CallTool(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error) {
	defer r.once.Do(func() { close(r.done) })
	return r.Caller.CallTool(ctx, tool, args)
}

func TestADirectCallWhoseClientLeavesFreesItsSlotAndLeavesTheUpstreamOk(t *testing.T) {
	done, started := make(chan struct{}), make(chan struct{})
	h := start(t, setup{
		directTools: []string{"slow_tool"}, maxConcurrent: 1, callTimeout: 30 * time.Second,
		limits:       runner.Limits{WallTime: 30 * time.Second, CallTimeout: 30 * time.Second},
		wrapUpstream: signalToolCall("slow_tool", started),
		wrapCaller: func(c dispatch.Caller) dispatch.Caller {
			return returnSignal{Caller: c, once: new(sync.Once), done: done}
		},
	})
	session := h.connect(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		// The reply is not the subject, and a canceled request has none.
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: "direct_slow_tool", Arguments: map[string]any{"ms": 20000}})
	}()
	within(t, testTimeout, "slow_tool to be called", started)

	cancel()

	// Well inside the call's own time limit, so the call ends because its client left.
	within(t, 5*time.Second, "the upstream call to end", done)
	within(t, testTimeout, "the request to return", replied)
	if state := upstreamState(t, h); state != health.StateOK {
		t.Errorf("state = %s, want ok", state)
	}
	// The slot is released just after the call returns.
	deadline := time.Now().Add(5 * time.Second)
	for {
		res := call(t, session, "direct_slow_tool", map[string]any{"ms": 1})
		if !res.IsError {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slot was not freed: %s", text(t, res))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestADirectCallThatTimesOutLeavesTheUpstreamDegraded(t *testing.T) {
	h := start(t, setup{directTools: []string{"slow_tool"}, callTimeout: healthCallTimeout, limits: runner.Limits{CallTimeout: healthCallTimeout}})
	session := h.connect(t, "")

	res := call(t, session, "direct_slow_tool", map[string]any{"ms": 20000})

	if state := upstreamState(t, h); !res.IsError || state != health.StateDegraded {
		t.Errorf("reply = %s, state = %s, want an error and degraded", text(t, res), state)
	}
}
