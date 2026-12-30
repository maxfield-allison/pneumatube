package upstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const shortLimit = 100 * time.Millisecond

func TestOnlyACallsOwnDeadlineMarksTheUpstreamAsTimedOut(t *testing.T) {
	tests := []struct {
		name    string
		ctx     func() (context.Context, context.CancelFunc)
		wantErr error
		want    health.State
	}{
		{"the call's time limit", func() (context.Context, context.CancelFunc) {
			return context.WithTimeoutCause(context.Background(), shortLimit, guidance.ErrCallDeadline)
		}, upstream.ErrTimeout, health.StateDegraded},
		{"the caller's deadline", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), shortLimit)
		}, context.DeadlineExceeded, health.StateOK},
		{"the caller's cancellation", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(shortLimit, cancel)
			return ctx, cancel
		}, context.Canceled, health.StateOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record, _, withRecord := recording()
			c := connect(t, nil, withRecord)
			ctx, cancel := tt.ctx()
			defer cancel()

			_, err := c.CallTool(ctx, "slow_tool", json.RawMessage(`{"ms":1000}`))

			if got := fakeHealth(t, record); !errors.Is(err, tt.wantErr) || got.State != tt.want {
				t.Errorf("err = %v, state = %s, want %v and %s", err, got.State, tt.wantErr, tt.want)
			}
		})
	}
}

func TestAnUpstreamThatTimedOutRecoversAfterASuccessAndTheWindow(t *testing.T) {
	record, clock, withRecord := recording()
	c := connect(t, nil, withRecord)
	ctx, cancel := context.WithTimeoutCause(context.Background(), shortLimit, guidance.ErrCallDeadline)
	defer cancel()
	if _, err := c.CallTool(ctx, "slow_tool", json.RawMessage(`{"ms":1000}`)); !errors.Is(err, upstream.ErrTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}

	echoOK(t, c)
	clock.advance(2 * time.Minute)

	if got := fakeHealth(t, record); got.State != health.StateOK || got.LastSuccess == nil {
		t.Errorf("upstream = %+v, want ok with a last success", got)
	}
}

func TestACallerThatCancelsDuringAReconnectSaysNothingAboutTheUpstream(t *testing.T) {
	record, _, withRecord := recording()
	hang, release := hanging(t)
	c := brokenSession(t, hang, withRecord)
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(shortLimit, cancel)

	_, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`))

	if got := fakeHealth(t, record); !errors.Is(err, context.Canceled) || got.State != health.StateOK {
		t.Errorf("err = %v, state = %s, want the cancellation and ok", err, got.State)
	}
}

// brokenSession returns a client whose session has ended, so that the next call has to reconnect,
// and an upstream that from now on treats every request as reconnect says.
func brokenSession(t *testing.T, reconnect http.HandlerFunc, mutate func(*upstream.Options)) *upstream.Client {
	t.Helper()
	var broken atomic.Bool
	c := connect(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if broken.Load() {
				reconnect(w, r)
				return
			}
			h.ServeHTTP(w, r)
		})
	}, func(o *upstream.Options) { mutate(o); o.MaxResponseBytes = 8192 })
	// An oversized response ends the session.
	if _, err := call(t, c, "echo", `{"text":"`+strings.Repeat("x", 16384)+`"}`); !errors.Is(err, upstream.ErrTooLarge) {
		t.Fatalf("err = %v, want a response that is too large", err)
	}
	broken.Store(true)
	return c
}

// hanging returns a handler that answers nothing until the test ends.
func hanging(t *testing.T) (http.HandlerFunc, func()) {
	t.Helper()
	release := make(chan struct{})
	return func(http.ResponseWriter, *http.Request) { <-release }, func() { close(release) }
}

func TestAReconnectOverHTTPThatOutlastsTheCallLimitIsATimeout(t *testing.T) {
	tests := []struct {
		name        string
		callTimeout time.Duration // the client's own limit
		limit       time.Duration // the limit the caller sets on the call; zero sets none
	}{
		{"a shorter limit set on the call", 5 * time.Second, shortLimit},
		// The client's own limit also bounds the call that breaks the session, which a busy
		// machine can stretch, and stays under the 5 s allowed for connecting.
		{"the client's own limit", 2 * time.Second, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record, _, withRecord := recording()
			hang, release := hanging(t)
			c := brokenSession(t, hang, func(o *upstream.Options) { withRecord(o); o.CallTimeout = tt.callTimeout })
			t.Cleanup(release) // runs before the server closes, which waits for its handlers
			ctx, cancel := context.Background(), context.CancelFunc(func() {})
			if tt.limit > 0 {
				ctx, cancel = context.WithTimeoutCause(ctx, tt.limit, guidance.ErrCallDeadline)
			}
			defer cancel()

			_, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`))

			if got := fakeHealth(t, record); !errors.Is(err, upstream.ErrTimeout) || got.State != health.StateDegraded {
				t.Errorf("err = %v, state = %s, want a timeout and degraded", err, got.State)
			}
		})
	}
}

func TestAReconnectThatFailsByItselfLeavesTheUpstreamUnreachable(t *testing.T) {
	record, _, withRecord := recording()
	c := brokenSession(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, withRecord)
	ctx, cancel := context.WithTimeoutCause(context.Background(), 5*time.Second, guidance.ErrCallDeadline)
	defer cancel()

	_, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`))

	if got := fakeHealth(t, record); !errors.Is(err, upstream.ErrUnavailable) || got.State != health.StateUnreachable {
		t.Errorf("err = %v, state = %s, want unavailable and unreachable", err, got.State)
	}
}

// The limit set on a call can be shorter than the client's own, which then did not apply.
func TestATimeoutNamesOnlyTheLimitThatApplied(t *testing.T) {
	tests := []struct {
		name        string
		callTimeout time.Duration
		limit       time.Duration
		want        string
	}{
		{"a shorter limit set on the call", 5 * time.Second, shortLimit, "slow_tool: the upstream call timed out: no answer within the call's time limit"},
		{"the client's own limit", shortLimit, 0, "slow_tool: the upstream call timed out: no answer within 100ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := connect(t, nil, func(o *upstream.Options) { o.CallTimeout = tt.callTimeout })
			ctx, cancel := context.Background(), context.CancelFunc(func() {})
			if tt.limit > 0 {
				ctx, cancel = context.WithTimeoutCause(ctx, tt.limit, guidance.ErrCallDeadline)
			}
			defer cancel()

			_, err := c.CallTool(ctx, "slow_tool", json.RawMessage(`{"ms":1000}`))

			if err == nil || err.Error() != tt.want {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestACallDeadlineThatPassesWhileAStdioChildRestartsIsATimeout(t *testing.T) {
	record, clock, withRecord := recording()
	options, _ := stdioOptions(t, "slow-reconnect") // a restarted child takes 200 ms to start
	withRecord(&options)
	c := openStdio(t, options)
	if _, err := c.CallTool(t.Context(), "exit_process", json.RawMessage(`{}`)); err == nil {
		t.Fatal("the child did not exit")
	}
	// The exit left the upstream unreachable; a new record shows what the next call reports.
	before, ok := record.Upstream(options.Name)
	if !ok || before.State != health.StateUnreachable {
		t.Fatalf("after the exit: %+v, want unreachable", before)
	}
	record.Reached(options.Name)
	clock.advance(2 * time.Minute)
	ctx, cancel := context.WithTimeoutCause(context.Background(), 50*time.Millisecond, guidance.ErrCallDeadline)
	defer cancel()

	_, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"x"}`))

	if got, _ := record.Upstream(options.Name); !errors.Is(err, upstream.ErrTimeout) || got.State != health.StateDegraded {
		t.Errorf("err = %v, state = %s, want a timeout and degraded", err, got.State)
	}
}

func TestRemoteCallDeadlineAfterFailedAttemptReturnsTimeout(t *testing.T) {
	// A remote runner sends the deadline as a cancellation cause over the wire.
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	var expire atomic.Bool
	record := health.New(health.Options{Now: func() time.Time {
		if expire.Swap(false) {
			cancel(guidance.ErrCallDeadline)
		}
		return time.Now()
	}})
	c, _ := droppingClient(t, 1, func(o *upstream.Options) {
		o.Health = record
		o.ReadRetries = 1
	})
	// The failed attempt's health report occurs before the retry wait.
	expire.Store(true)

	res, err := markedCall(ctx, c, "echo", `{"text":"ping"}`)

	if !errors.Is(err, upstream.ErrTimeout) || res.Attempts != 1 {
		t.Fatalf("attempts = %d, error = %v, want timeout after one attempt", res.Attempts, err)
	}
}
