package server_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// reorderHandlers makes the handler of the call that echoes "A" wait until the handler of the call
// that echoes "B" has finished, whatever order the goroutines were scheduled in. It stands in for
// the scheduling the server cannot control: the runner starts the two calls in script order, and
// their handlers may reach the dispatcher in the other order.
type reorderHandlers struct {
	inner  server.Executor
	bDone  chan struct{}
	finish sync.Once
}

func (r *reorderHandlers) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	handler := req.Handler
	req.Handler = func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(args, &in) // a call that is not an echo has no text and waits for nothing
		if in.Text == "A" {
			<-r.bDone
		}
		value, err := handler(ctx, seq, name, args)
		if in.Text == "B" {
			r.finish.Do(func() { close(r.bDone) })
		}
		return value, err
	}
	return r.inner.Execute(ctx, req)
}

func TestTwoSimultaneousCallsToOneFunctionKeepTheirOwnOrigins(t *testing.T) {
	h := start(t, setup{withDeno: true, wrapExecutor: func(inner server.Executor) server.Executor {
		return &reorderHandlers{inner: inner, bDone: make(chan struct{})}
	}})
	session := h.connect(t, "")

	got := execute(t, session, `const [a, b] = await Promise.all([echo({text: "A"}), echo({text: "B"})]); return [a, b];`)

	if !got.OK || string(got.Result) != `["echo: A","echo: B"]` {
		t.Fatalf("ok=%v result=%s error=%+v, want both echoes in script order", got.OK, got.Result, got.Error)
	}
	if len(got.Calls) != 2 {
		t.Fatalf("calls = %+v, want two", got.Calls)
	}
	// The upstream answered B first, so B's result is fake/echo#1 and A's is fake/echo#2.
	if got.Calls[0].Name != "echo" || got.Calls[0].Origin != "fake/echo#2" ||
		got.Calls[1].Name != "echo" || got.Calls[1].Origin != "fake/echo#1" {
		t.Fatalf("calls = %+v, want the call that echoed A to carry fake/echo#2 and the one that echoed B fake/echo#1", got.Calls)
	}
}
