package upstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// droppingClient connects to a fake whose first n tools/call requests lose their connection before
// any answer, as a request that meets an upstream at the moment it dies does. It returns the client
// and the count of requests dropped so far.
func droppingClient(t *testing.T, n int64, mutate func(*upstream.Options)) (*upstream.Client, *atomic.Int64) {
	t.Helper()
	var dropped *atomic.Int64
	c := connect(t, func(h http.Handler) http.Handler {
		var wrapped http.Handler
		wrapped, dropped = fakemcp.DropToolCalls(h, n)
		return wrapped
	}, func(o *upstream.Options) {
		o.RetryBackoff = 10 * time.Millisecond
		if mutate != nil {
			mutate(o)
		}
	})
	return c, dropped
}

func withRetries(n int) func(*upstream.Options) {
	return func(o *upstream.Options) { o.ReadRetries = n }
}

func markedCall(ctx context.Context, c *upstream.Client, tool, args string) (upstream.Result, error) {
	return c.CallTool(upstream.WithRepeatable(ctx), tool, json.RawMessage(args))
}

func TestReadOnlyCallThatLostItsConnectionIsRepeatedOnceOnANewSession(t *testing.T) {
	c, dropped := droppingClient(t, 1, withRetries(1))

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`) // echo is annotated read-only by the fake

	if err != nil || string(res.Value) != `"echo: ping"` {
		t.Fatalf("echo = %s, %v, want the repeat to answer", res.Value, err)
	}
	if res.Attempts != 2 || dropped.Load() != 1 {
		t.Errorf("attempts = %d, dropped = %d, want the call sent twice after one drop", res.Attempts, dropped.Load())
	}
}

func TestCallThatIsNotMarkedRepeatableIsNeverRepeated(t *testing.T) {
	c, dropped := droppingClient(t, 1, withRetries(1))

	res, err := call(t, c, "create_item", `{"title":"x"}`)
	next, nextErr := call(t, c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 1 || dropped.Load() != 1 {
		t.Fatalf("err = %v, attempts = %d, dropped = %d, want one failed attempt and no repeat", err, res.Attempts, dropped.Load())
	}
	if nextErr != nil || next.Attempts != 1 {
		t.Errorf("the next call = %v, attempts %d, want it to work on a new session", nextErr, next.Attempts)
	}
}

func TestZeroReadRetriesKeepsTodaysBehaviourEvenForAMarkedCall(t *testing.T) {
	c, dropped := droppingClient(t, 1, withRetries(0))

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 1 || dropped.Load() != 1 {
		t.Fatalf("err = %v, attempts = %d, dropped = %d, want one failed attempt and no repeat", err, res.Attempts, dropped.Load())
	}
}

func TestMarkedCallThatFailsAgainReturnsTheErrorAfterTwoAttempts(t *testing.T) {
	c, dropped := droppingClient(t, 2, withRetries(1))

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	var callErr *upstream.CallError
	if !errors.As(err, &callErr) || !errors.Is(err, upstream.ErrUnavailable) {
		t.Fatalf("err = %v, want a CallError that is ErrUnavailable", err)
	}
	if res.Attempts != 2 || dropped.Load() != 2 {
		t.Errorf("attempts = %d, dropped = %d, want two of each: the first call and one repeat", res.Attempts, dropped.Load())
	}
}

func TestRepeatsStopAtTheConfiguredCount(t *testing.T) {
	c, dropped := droppingClient(t, 100, withRetries(3))

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 4 || dropped.Load() != 4 {
		t.Fatalf("err = %v, attempts = %d, dropped = %d, want the call and three repeats", err, res.Attempts, dropped.Load())
	}
}

func TestOnlyALostConnectionIsRepeated(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args string
		want error
	}{
		{"a tool error", "always_fails", `{}`, nil},
		{"a call that outlasts its deadline", "slow_tool", `{"ms":1000}`, upstream.ErrTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, dropped := droppingClient(t, 0, func(o *upstream.Options) {
				o.ReadRetries = 3
				o.CallTimeout = 200 * time.Millisecond
			})

			res, err := markedCall(context.Background(), c, tt.tool, tt.args)

			var toolErr *upstream.ToolError
			if tt.want == nil && !errors.As(err, &toolErr) || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if res.Attempts != 1 || dropped.Load() != 0 {
				t.Errorf("attempts = %d, want the call sent once", res.Attempts)
			}
		})
	}
}

func TestARefusedCredentialIsNotRepeated(t *testing.T) {
	g := startGated(t, func(o *upstream.Options) { o.ReadRetries = 3; o.RetryBackoff = 10 * time.Millisecond })
	g.token.set(oldToken, nil) // the file still holds the refused value
	g.gate.Require(newToken)

	res, err := markedCall(context.Background(), g.client, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnauthorized) || res.Attempts != 1 {
		t.Fatalf("err = %v, attempts = %d, want one refused attempt", err, res.Attempts)
	}
}

func TestTheCallAndItsRepeatsStayInsideTheCallDeadline(t *testing.T) {
	// The first pause (750ms plus up to a quarter) fits in the 2s deadline; the second (1.5s plus)
	// cannot, so the call gives up after two attempts. It ends about a second before the deadline,
	// which leaves room for a busy machine.
	c, _ := droppingClient(t, 100, func(o *upstream.Options) {
		o.ReadRetries = 5
		o.RetryBackoff = 750 * time.Millisecond
		o.CallTimeout = 2 * time.Second
	})
	began := time.Now()

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	took := time.Since(began)
	if !errors.Is(err, upstream.ErrUnavailable) || errors.Is(err, upstream.ErrTimeout) {
		t.Fatalf("err = %v, want the lost connection and not a timeout", err)
	}
	if res.Attempts != 2 {
		t.Errorf("attempts = %d, want 2: the second pause does not fit before the deadline", res.Attempts)
	}
	if took >= 2*time.Second {
		t.Errorf("took %s, want the call to end before its 2s deadline", took)
	}
}

func TestAPauseLongerThanTheCallDeadlineIsNotStarted(t *testing.T) {
	c, dropped := droppingClient(t, 100, func(o *upstream.Options) {
		o.ReadRetries = 5
		o.RetryBackoff = time.Minute
		o.CallTimeout = 5 * time.Second
	})
	began := time.Now()

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 1 || dropped.Load() != 1 {
		t.Fatalf("err = %v, attempts = %d, dropped = %d, want the first failure returned at once", err, res.Attempts, dropped.Load())
	}
	if took := time.Since(began); took > 2500*time.Millisecond {
		t.Errorf("took %s, want no wait at all", took)
	}
}

func TestACallersDeadlineShorterThanTheCallTimeoutAlsoLimitsTheRepeats(t *testing.T) {
	c, _ := droppingClient(t, 100, func(o *upstream.Options) {
		o.ReadRetries = 5
		o.RetryBackoff = 20 * time.Second
		o.CallTimeout = time.Minute
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	began := time.Now()

	res, err := markedCall(ctx, c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 1 {
		t.Fatalf("err = %v, attempts = %d, want one attempt, because the 20s pause passes the caller's 5s", err, res.Attempts)
	}
	if took := time.Since(began); took > 2500*time.Millisecond {
		t.Errorf("took %s, want no wait", took)
	}
}

func TestCancelingTheCallStopsTheWaitBeforeARepeat(t *testing.T) {
	c, dropped := droppingClient(t, 100, func(o *upstream.Options) {
		o.ReadRetries = 3
		o.RetryBackoff = 10 * time.Second
		o.CallTimeout = time.Minute
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := markedCall(ctx, c, "echo", `{"text":"ping"}`)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for dropped.Load() < 1 { // the first attempt failed, so the call is now in its pause
		if time.Now().After(deadline) {
			t.Fatal("the first attempt never reached the upstream")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the caller's cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the call kept waiting for its 10s pause after it was canceled")
	}
	if dropped.Load() != 1 {
		t.Errorf("dropped = %d, want no second attempt after canceling", dropped.Load())
	}
}

func TestAReadWaitsOutARestartOfTheUpstream(t *testing.T) {
	g := startGated(t, func(o *upstream.Options) { o.ReadRetries = 1; o.RetryBackoff = 600 * time.Millisecond })
	echoOK(t, g.client)
	g.gateway.Stop()
	restarted := make(chan error, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		restarted <- g.gateway.Start()
	}()

	res, err := markedCall(context.Background(), g.client, "echo", `{"text":"ping"}`)

	if startErr := <-restarted; startErr != nil {
		t.Fatal(startErr)
	}
	if err != nil || string(res.Value) != `"echo: ping"` || res.Attempts != 2 {
		t.Fatalf("echo = %s, %v, attempts %d, want the repeat to reach the restarted upstream", res.Value, err, res.Attempts)
	}
}

func TestAnUnmarkedCallIsNotRepeatedWhileTheUpstreamIsDown(t *testing.T) {
	g := startGated(t, func(o *upstream.Options) { o.ReadRetries = 3; o.RetryBackoff = time.Minute })
	g.gateway.Stop()
	began := time.Now()

	res, err := call(t, g.client, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrUnavailable) || res.Attempts != 1 {
		t.Fatalf("err = %v, attempts = %d, want one attempt", err, res.Attempts)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("took %s, want a prompt failure", took)
	}
}

func TestReadRetriesWhenTheDialerTimesOutBeforeTheCall(t *testing.T) {
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	var failNextDial atomic.Bool
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		dialer := &net.Dialer{}
		if failNextDial.Swap(false) {
			// Model the dialer's shorter budget expiring while the request is still live.
			return nil, &net.OpError{Op: "dial", Net: network, Err: context.DeadlineExceeded}
		}
		return dialer.DialContext(ctx, network, address)
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
	c := connect(t, nil, func(o *upstream.Options) {
		o.CallTimeout = time.Minute
		o.ReadRetries = 1
		o.RetryBackoff = time.Millisecond
	})
	failNextDial.Store(true)

	res, err := markedCall(t.Context(), c, "echo", `{"text":"ping"}`)

	if err != nil || res.Attempts != 2 || string(res.Value) != `"echo: ping"` {
		t.Fatalf("echo = %s, attempts = %d, err = %v, want a successful retry", res.Value, res.Attempts, err)
	}
}
