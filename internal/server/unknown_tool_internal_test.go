package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// blockingLister counts the listings it is asked for, and holds each until the test releases it.
type blockingLister struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	err     error
}

func newBlockingLister(err error) *blockingLister {
	return &blockingLister{started: make(chan struct{}, 8), release: make(chan struct{}), err: err}
}

func (l *blockingLister) ListTools(ctx context.Context) ([]upstream.Tool, []upstream.Skip, error) {
	l.calls.Add(1)
	l.started <- struct{}{}
	select {
	case <-l.release:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return []upstream.Tool{{Name: "read_thing", HasAnnotations: true, InputSchema: map[string]any{"type": "object"}, Annotations: upstream.Annotations{ReadOnly: true}}}, nil, l.err
}

// unknownToolCallError is what the client returns for a call the upstream has no tool for.
func unknownToolCallError() error {
	return &guidance.Error{
		Err:  &upstream.CallError{Tool: "gone", Kind: upstream.ErrRejected, Detail: `unknown tool "gone"`, UnknownTool: true},
		Info: guidance.OfKind(guidance.KindRejected),
	}
}

func failWith(err error) runner.CallHandler {
	return func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) { return nil, err }
}

type refreshRig struct {
	statusServer
	lister   *blockingLister
	observer *observability.Observer
	now      atomic.Int64
}

// newRefreshRig builds a server whose catalogue the lister refreshes after an unknown tool.
func newRefreshRig(t *testing.T, interval time.Duration, lister *blockingLister, tweak func(*Options)) *refreshRig {
	t.Helper()
	observer, err := observability.New(context.Background(), observability.Config{})
	if err != nil {
		t.Fatal(err)
	}
	r := &refreshRig{lister: lister, observer: observer}
	r.statusServer = newStatusServer(t, fixedExecutor{}, func(o *Options) {
		o.Lister, o.UnknownToolRefreshInterval, o.Observer = lister, interval, observer
		if tweak != nil {
			tweak(o)
		}
	})
	r.srv.now = func() time.Time { return time.Unix(1_700_000_000+r.now.Load(), 0) }
	return r
}

func (r *refreshRig) metrics(t *testing.T) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

func (r *refreshRig) counted(t *testing.T, result string, want int) bool {
	t.Helper()
	line := `pneumatube_unknown_tool_refresh_total{result="` + result + `"} `
	for _, l := range strings.Split(r.metrics(t), "\n") {
		if rest, ok := strings.CutPrefix(l, line); ok {
			return rest == string(rune('0'+want))
		}
	}
	return want == 0
}

func TestAnUnknownToolRefreshesOnceForABurstOfCallsAndEachSaysSo(t *testing.T) {
	const callers = 6
	lister := newBlockingLister(nil)
	rig := newRefreshRig(t, time.Hour, lister, nil)
	handler := rig.srv.profiles[0].refreshOnUnknownTool(failWith(unknownToolCallError()))
	errs := make(chan error, callers)
	for range callers {
		go func() {
			_, err := handler(context.Background(), 1, "gone", json.RawMessage(`{}`))
			errs <- err
		}()
	}
	<-lister.started
	waitUntil(t, "the other callers to join the refresh", func() bool { return rig.counted(t, "joined", callers-1) })

	close(lister.release)

	for range callers {
		select {
		case err := <-errs:
			if err == nil || !strings.HasPrefix(err.Error(), catalogueRefreshedText+": ") {
				t.Errorf("error = %v, want one that says the catalogue was refreshed", err)
			}
		case <-time.After(queueTimeout):
			t.Fatal("a caller was not answered")
		}
	}
	if got := lister.calls.Load(); got != 1 {
		t.Errorf("the upstream was listed %d times for %d calls, want 1", got, callers)
	}
	waitUntil(t, "the refresh to be counted", func() bool { return rig.counted(t, "refreshed", 1) })
}

func TestTheErrorOfARefreshedCallKeepsItsKindAndAnswerAndItsCause(t *testing.T) {
	lister := newBlockingLister(nil)
	close(lister.release)
	rig := newRefreshRig(t, time.Hour, lister, nil)
	handler := rig.srv.profiles[0].refreshOnUnknownTool(failWith(unknownToolCallError()))

	_, err := handler(context.Background(), 1, "gone", json.RawMessage(`{}`))

	info, ok := guidance.Of(err)
	if !ok || info.Kind != guidance.KindRejected || info.Retry != guidance.RetryNo {
		t.Errorf("guidance = %+v (found %v), want kind rejected and retry no", info, ok)
	}
	if !errors.Is(err, upstream.ErrRejected) || !upstream.IsUnknownTool(err) {
		t.Errorf("error = %v, want it to stay a rejection that is still known as an unknown tool", err)
	}
	if !strings.HasSuffix(err.Error(), `unknown tool "gone"`) {
		t.Errorf("error = %q, want the upstream's own words after the refresh note", err)
	}
}

func TestAnUnknownToolInsideTheIntervalIsNotRefreshedAndOneAfterItIs(t *testing.T) {
	lister := newBlockingLister(nil)
	close(lister.release)
	rig := newRefreshRig(t, 30*time.Second, lister, nil)
	handler := rig.srv.profiles[0].refreshOnUnknownTool(failWith(unknownToolCallError()))
	call := func() error {
		_, err := handler(context.Background(), 1, "gone", json.RawMessage(`{}`))
		return err
	}
	says := func(err error) bool { return strings.Contains(err.Error(), catalogueRefreshedMarker) }

	first := call()
	rig.now.Store(29)
	inside := call()
	rig.now.Store(30)
	after := call()

	if !says(first) || says(inside) || !says(after) {
		t.Errorf("refreshed first=%v inside=%v after=%v, want true, false, true", says(first), says(inside), says(after))
	}
	if got := lister.calls.Load(); got != 2 {
		t.Errorf("the upstream was listed %d times, want 2: the first call and the one after the interval", got)
	}
	waitUntil(t, "the limit to be counted", func() bool { return rig.counted(t, "limited", 1) && rig.counted(t, "refreshed", 2) })
}

func TestARefreshThatFailsLeavesTheErrorPlainCountsAsAnAttemptAndIsCounted(t *testing.T) {
	lister := newBlockingLister(errors.New("the upstream is down"))
	close(lister.release)
	rig := newRefreshRig(t, time.Minute, lister, nil)
	handler := rig.srv.profiles[0].refreshOnUnknownTool(failWith(unknownToolCallError()))

	_, first := handler(context.Background(), 1, "gone", json.RawMessage(`{}`))
	_, second := handler(context.Background(), 1, "gone", json.RawMessage(`{}`))

	for _, err := range []error{first, second} {
		if strings.Contains(err.Error(), catalogueRefreshedMarker) || !upstream.IsUnknownTool(err) {
			t.Errorf("error = %v, want the plain rejection, since the catalogue was not refreshed", err)
		}
	}
	if got := lister.calls.Load(); got != 1 {
		t.Errorf("the upstream was listed %d times, want 1: a failed attempt still starts the interval", got)
	}
	waitUntil(t, "the failure to be counted", func() bool { return rig.counted(t, "failed", 1) && rig.counted(t, "limited", 1) })
}

func TestACallerThatGivesUpWhileTheRefreshRunsIsNotHeldAndTheRefreshStillFinishes(t *testing.T) {
	lister := newBlockingLister(nil)
	rig := newRefreshRig(t, time.Hour, lister, nil)
	handler := rig.srv.profiles[0].refreshOnUnknownTool(failWith(unknownToolCallError()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := handler(ctx, 1, "gone", json.RawMessage(`{}`))
		done <- err
	}()
	<-lister.started

	cancel()

	select {
	case err := <-done:
		if strings.Contains(err.Error(), catalogueRefreshedMarker) {
			t.Errorf("error = %v, want the plain rejection: the caller left before the refresh ended", err)
		}
	case <-time.After(queueTimeout):
		t.Fatal("the caller was held by the refresh")
	}
	close(lister.release)
	waitUntil(t, "the refresh to finish", func() bool { return rig.counted(t, "refreshed", 1) })
}

func TestOtherErrorsAndSuccessPassThroughUnchangedAndNothingIsListed(t *testing.T) {
	lister := newBlockingLister(nil)
	rig := newRefreshRig(t, time.Hour, lister, nil)
	p := rig.srv.profiles[0]
	plain := &guidance.Error{Err: &upstream.CallError{Tool: "t", Kind: upstream.ErrRejected, Detail: "invalid argument"}, Info: guidance.OfKind(guidance.KindRejected)}

	_, rejected := p.refreshOnUnknownTool(failWith(plain))(context.Background(), 1, "t", nil)
	value, err := p.refreshOnUnknownTool(func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`1`), nil
	})(context.Background(), 1, "t", nil)

	if rejected == nil || rejected.Error() != plain.Error() || err != nil || string(value) != "1" {
		t.Errorf("rejected = %v, value = %s, err = %v, want both untouched", rejected, value, err)
	}
	if got := lister.calls.Load(); got != 0 {
		t.Errorf("the upstream was listed %d times, want 0", got)
	}
}

func TestWithNoListerOrAnIntervalOfZeroTheHandlerIsLeftAlone(t *testing.T) {
	tests := []struct {
		name     string
		interval time.Duration
		lister   ToolLister
	}{
		{"an interval of zero", 0, newBlockingLister(nil)},
		{"no lister", time.Hour, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusServer(t, fixedExecutor{}, func(o *Options) { o.Lister, o.UnknownToolRefreshInterval = tt.lister, tt.interval })
			unknown := unknownToolCallError()

			_, err := s.srv.profiles[0].refreshOnUnknownTool(failWith(unknown))(context.Background(), 1, "gone", nil)

			if err == nil || err.Error() != unknown.Error() {
				t.Errorf("error = %v, want the call's own error back", err)
			}
		})
	}
}

func TestADirectCallToAToolTheUpstreamRemovedSaysTheCatalogueWasRefreshed(t *testing.T) {
	lister := newBlockingLister(nil)
	close(lister.release)
	rig := newRefreshRig(t, time.Hour, lister, func(o *Options) {
		o.Caller = &directCaller{err: &upstream.CallError{Tool: "read_thing", Kind: upstream.ErrRejected, Detail: `unknown tool "read_thing"`, UnknownTool: true}}
		o.DirectTools = []string{"read_thing"}
	})

	first := directText(t, rig.srv.profiles[0], `{}`)

	if want := directRefreshedText + "; retry: no"; first != want {
		t.Errorf("text = %q, want %q", first, want)
	}
	if got := lister.calls.Load(); got != 1 {
		t.Errorf("the upstream was listed %d times, want 1", got)
	}
}
