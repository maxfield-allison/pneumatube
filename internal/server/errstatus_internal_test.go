package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// The status block of an error reply: present when the script failed for a reason outside the
// script, absent otherwise.

// fixedExecutor answers every script with one result, or one error.
type fixedExecutor struct {
	res runner.Result
	err error
}

func (e fixedExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	return e.res, e.err
}

// stoppedClock is a clock a test moves.
type stoppedClock struct{ seconds atomic.Int64 }

func (c *stoppedClock) now() time.Time { return time.Unix(1_700_000_000+c.seconds.Load(), 0) }

// statusServer is a server over one upstream named "fake" with a tool called read_thing, an
// executor of the test's choosing, and a health record on a clock the test moves.
type statusServer struct {
	srv    *Server
	record *health.Record
	clock  *stoppedClock
}

func newStatusServer(t *testing.T, exec Executor, tweak func(*Options)) statusServer {
	t.Helper()
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	clock := &stoppedClock{}
	record := health.New(health.Options{Now: clock.now})
	record.CatalogueRefreshed("fake", 1)
	opts := Options{
		Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: catalogue.TypeScript, Filter: filter,
		MaxConcurrent: 1, UpstreamName: "fake", Caller: neverCaller{}, Executor: exec, Logger: slog.New(slog.DiscardHandler),
		Health: record, StatusOnErrors: true,
	}
	if tweak != nil {
		tweak(&opts)
	}
	tool := upstream.Tool{Name: "read_thing", HasAnnotations: true, InputSchema: map[string]any{"type": "object"}, Annotations: upstream.Annotations{ReadOnly: true}}
	srv, err := New(opts, []upstream.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.kill)
	return statusServer{srv: srv, record: record, clock: clock}
}

// failedCallResult is the runner's result for a script that failed through a call of the given kind.
func failedCallResult(kind guidance.Kind) runner.Result {
	return runner.Result{
		Error: &runner.ErrorInfo{Type: "Error", Message: "read_thing: the call failed"},
		Calls: []runner.CallSummary{{Name: "read_thing", Seq: 1, Outcome: runner.OutcomeError, Error: "the call failed", Info: guidance.OfKind(kind)}},
	}
}

// statusJSON is the status block of a reply as compact JSON, or "" when the error has none.
func statusJSON(t *testing.T, got ExecuteReply) string {
	t.Helper()
	if got.OK || got.Error == nil {
		t.Fatalf("reply = %+v, want a failed script", got)
	}
	if got.Error.Status == nil {
		return ""
	}
	out, err := json.Marshal(got.Error.Status)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestAnErrorFromAnUpstreamCallThatFailedCarriesThatUpstreamsState(t *testing.T) {
	tests := []struct {
		name string
		kind guidance.Kind
		prep func(*health.Record)
		want string
	}{
		{"unavailable", guidance.KindUnavailable, func(r *health.Record) { r.CallFailed("fake", guidance.KindUnavailable) },
			`{"upstream":"fake","state":"unreachable","for_s":0}`},
		{"timeout", guidance.KindTimeout, func(r *health.Record) { r.CallFailed("fake", guidance.KindTimeout) },
			`{"upstream":"fake","state":"degraded","for_s":0}`},
		{"unauthorized", guidance.KindUnauthorized, func(r *health.Record) { r.CallFailed("fake", guidance.KindUnauthorized) },
			`{"upstream":"fake","state":"credential_refused","for_s":0}`},
		{"a stale catalogue", guidance.KindUnavailable, func(r *health.Record) { r.CatalogueFailed("fake", guidance.KindUnavailable) },
			`{"upstream":"fake","state":"unreachable","for_s":0,"catalogue_stale":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusServer(t, fixedExecutor{res: failedCallResult(tt.kind)}, nil)
			tt.prep(s.record)

			got := s.srv.RunScript(context.Background(), "", "x")

			if status := statusJSON(t, got); status != tt.want {
				t.Errorf("status = %s, want %s", status, tt.want)
			}
		})
	}
}

func TestTheStatusBlockSaysHowLongTheUpstreamHasBeenInItsState(t *testing.T) {
	s := newStatusServer(t, fixedExecutor{res: failedCallResult(guidance.KindUnavailable)}, nil)
	s.record.CallFailed("fake", guidance.KindUnavailable)
	s.clock.seconds.Store(95)

	got := s.srv.RunScript(context.Background(), "", "x")

	if status, want := statusJSON(t, got), `{"upstream":"fake","state":"unreachable","for_s":95}`; status != want {
		t.Errorf("status = %s, want %s", status, want)
	}
}

func TestTheStatusBlockIsAbsentWhenTheCauseIsInTheScript(t *testing.T) {
	tests := []struct {
		name string
		res  runner.Result
	}{
		{"a script that threw", runner.Result{Error: &runner.ErrorInfo{Type: "Error", Message: "my own mistake", Line: 1}}},
		{"a tool that reported an error", failedCallResult(guidance.KindToolError)},
		{"a request the upstream rejected", failedCallResult(guidance.KindRejected)},
		{"a response over the limit", failedCallResult(guidance.KindTooLarge)},
		{"a call the sandbox refused", failedCallResult(guidance.KindRefused)},
		{"a script that ran too long", runner.Result{Error: &runner.ErrorInfo{Type: runner.ErrTypeTimeout, Message: "too long"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusServer(t, fixedExecutor{res: tt.res}, nil)
			s.record.CallFailed("fake", guidance.KindUnavailable) // a bad state must not leak into an unrelated error

			got := s.srv.RunScript(context.Background(), "", "x")

			if status := statusJSON(t, got); status != "" {
				t.Errorf("status = %s, want none", status)
			}
		})
	}
}

func TestTheStatusBlockIsAbsentOnSuccess(t *testing.T) {
	s := newStatusServer(t, fixedExecutor{res: runner.Result{OK: true, Value: json.RawMessage(`1`)}}, nil)
	s.record.CallFailed("fake", guidance.KindUnavailable)

	got := s.srv.RunScript(context.Background(), "", "x")

	if !got.OK || got.Error != nil || strings.Contains(compactJSON(got), "status") {
		t.Errorf("reply = %s, want a success with no status", compactJSON(got))
	}
}

func TestARunnerThatDiedOrCouldNotStartCarriesTheWorstUpstreamsState(t *testing.T) {
	tests := []struct {
		name string
		exec fixedExecutor
	}{
		{"the runner died", fixedExecutor{res: runner.Result{Error: &runner.ErrorInfo{Type: runner.ErrTypeRunnerDied, Message: "the runner exited"}}}},
		{"the runner could not be started", fixedExecutor{err: context.DeadlineExceeded}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusServer(t, tt.exec, nil)
			s.record.Register("other")
			s.record.CallFailed("other", guidance.KindUnavailable)

			got := s.srv.RunScript(context.Background(), "", "x")

			if status, want := statusJSON(t, got), `{"upstream":"other","state":"unreachable","for_s":0}`; status != want {
				t.Errorf("status = %s, want %s", status, want)
			}
		})
	}
}

func TestAShutdownErrorSaysTheServerIsDrainingAndNamesTheWorstUpstream(t *testing.T) {
	s := newStatusServer(t, fixedExecutor{}, nil)
	s.record.CallFailed("fake", guidance.KindTimeout)
	s.srv.stopStartingScripts()

	got := s.srv.RunScript(context.Background(), "", "x")

	if status, want := statusJSON(t, got), `{"upstream":"fake","state":"degraded","for_s":0,"draining":true}`; status != want {
		t.Errorf("status = %s, want %s", status, want)
	}
}

func TestABusyErrorSaysHowFullTheSlotsAre(t *testing.T) {
	tests := []struct {
		name      string
		maxQueued int
		want      string
	}{
		{"with no queue", 0, `{"slots_in_use":1,"slots":1,"waiting":0}`},
		{"with a full queue", 1, `{"slots_in_use":1,"slots":1,"waiting":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newQueueRig(t, longWait, tt.maxQueued, func(o *Options) { o.StatusOnErrors = true })
			holder := rig.hold(t, "holder")
			var queued <-chan ExecuteReply
			if tt.maxQueued > 0 {
				queued = rig.run(context.Background(), "queued")
				rig.waitQueued(t, 1)
			}

			got := rig.srv.RunScript(context.Background(), "", "refused")

			if got.Error == nil || got.Error.Type != ErrTypeBusy {
				t.Fatalf("reply = %+v, want a busy error", got)
			}
			if status := statusJSON(t, got); status != tt.want {
				t.Errorf("status = %s, want %s", status, tt.want)
			}
			rig.exec.proceed <- struct{}{}
			replyWithin(t, holder)
			if queued != nil {
				rig.exec.proceed <- struct{}{}
				replyWithin(t, queued)
			}
		})
	}
}

func TestABusyErrorOfAProfileWithItsOwnCapReportsThatCap(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rig := newQueueRig(t, 0, 0, func(o *Options) {
		o.StatusOnErrors = true
		o.MaxConcurrent = 3
		o.Profiles = []Profile{{Name: "small", DefaultLanguage: catalogue.TypeScript, Filter: filter, MaxConcurrent: 1}}
	})
	small := rig.srv.byName["small"]
	code := "small holder"
	held := make(chan ExecuteReply, 1)
	go func() { held <- small.runScript(context.Background(), executeInput{Code: &code}) }()
	rig.exec.startedWithin(t)

	refusedCode := "small refused"
	got := small.runScript(context.Background(), executeInput{Code: &refusedCode})

	if status, want := statusJSON(t, got), `{"slots_in_use":1,"slots":1,"waiting":0}`; status != want {
		t.Errorf("status = %s, want %s: the profile's own cap, not the pool's 3", status, want)
	}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, held)
}

func TestTheSettingTurnsTheStatusBlockOff(t *testing.T) {
	off := func(o *Options) { o.StatusOnErrors = false }
	s := newStatusServer(t, fixedExecutor{res: failedCallResult(guidance.KindUnavailable)}, off)
	s.record.CallFailed("fake", guidance.KindUnavailable)

	upstreamError := s.srv.RunScript(context.Background(), "", "x")
	s.srv.stopStartingScripts()
	shuttingDown := s.srv.RunScript(context.Background(), "", "x")

	if upstreamError.Error == nil || upstreamError.Error.Status != nil || strings.Contains(compactJSON(upstreamError), "status") {
		t.Errorf("reply = %s, want an upstream error without a status", compactJSON(upstreamError))
	}
	if shuttingDown.Error == nil || shuttingDown.Error.Type != ErrTypeShuttingDown || strings.Contains(compactJSON(shuttingDown), "status") {
		t.Errorf("reply = %s, want a shutdown error without a status", compactJSON(shuttingDown))
	}
}

func TestTheStatusBlockHoldsNoUpstreamTextAndIsSmall(t *testing.T) {
	res := failedCallResult(guidance.KindUnavailable)
	res.Calls[0].Error = "https://secret.example/path?token=abc123 refused"
	res.Error.Message = "read_thing: " + res.Calls[0].Error
	s := newStatusServer(t, fixedExecutor{res: res}, nil)
	s.record.CallFailed("fake", guidance.KindUnavailable)

	got := s.srv.RunScript(context.Background(), "", "x")

	status := statusJSON(t, got)
	if status == "" || strings.Contains(status, "secret.example") || strings.Contains(status, "abc123") || len(status) > 160 {
		t.Errorf("status = %q, want a short block with no upstream text", status)
	}
}

func TestADirectCallThatFailedCarriesTheStatusBeforeTheRetryWord(t *testing.T) {
	tests := []struct {
		name string
		err  error
		prep func(*health.Record)
		want string
	}{
		{"the upstream is unavailable", upstream.ErrUnavailable, func(r *health.Record) { r.CallFailed("fake", guidance.KindUnavailable) },
			`direct tool call failed or timed out; status: {"upstream":"fake","state":"unreachable","for_s":0}; retry: later`},
		{"the upstream timed out", upstream.ErrTimeout, func(r *health.Record) { r.CallFailed("fake", guidance.KindTimeout) },
			`direct tool call failed or timed out; status: {"upstream":"fake","state":"degraded","for_s":0}; retry: later`},
		{"the upstream refused the credential", upstream.ErrUnauthorized, func(r *health.Record) { r.CallFailed("fake", guidance.KindUnauthorized) },
			`direct tool call failed or timed out; status: {"upstream":"fake","state":"credential_refused","for_s":0}; retry: no`},
		{"the tool reported an error", &upstream.ToolError{Tool: "read_thing", Message: "boom"}, func(*health.Record) {},
			`direct tool call failed or timed out; retry: no`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusServer(t, fixedExecutor{}, func(o *Options) {
				o.Caller = &directCaller{err: tt.err}
				o.DirectTools = []string{"read_thing"}
			})
			tt.prep(s.record)

			if text := directText(t, s.srv.profiles[0], `{}`); text != tt.want {
				t.Errorf("text = %q, want %q", text, tt.want)
			}
		})
	}
}

func TestADirectCallRefusedAsBusyOrDrainingCarriesTheStatus(t *testing.T) {
	s := newStatusServer(t, fixedExecutor{}, func(o *Options) {
		o.Caller = &directCaller{}
		o.DirectTools = []string{"read_thing"}
	})
	p := s.srv.profiles[0]
	held := s.srv.admit.tryAcquire(&p.slots)
	if held == nil {
		t.Fatal("no slot was free to hold")
	}

	busy := directText(t, p, `{}`)
	held()
	s.srv.stopStartingScripts()
	draining := directText(t, p, `{}`)

	if want := `direct tool is busy; status: {"slots_in_use":1,"slots":1,"waiting":0}; retry: later`; busy != want {
		t.Errorf("busy = %q, want %q", busy, want)
	}
	if want := `the server is shutting down; status: {"upstream":"fake","state":"ok","for_s":0,"draining":true}; retry: no`; draining != want {
		t.Errorf("draining = %q, want %q", draining, want)
	}
}

func TestADirectCallWithTheSettingOffHasNoStatus(t *testing.T) {
	s := newStatusServer(t, fixedExecutor{}, func(o *Options) {
		o.Caller = &directCaller{err: upstream.ErrUnavailable}
		o.DirectTools = []string{"read_thing"}
		o.StatusOnErrors = false
	})

	text := directText(t, s.srv.profiles[0], `{}`)

	if want := "direct tool call failed or timed out; retry: later"; text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
}

// directText calls the first profile's direct tool read_thing and returns the text of its answer.
func directText(t *testing.T, p *profile, args string) string {
	t.Helper()
	fn, ok := p.view.Load().visible.Lookup("read_thing")
	if !ok {
		t.Fatal("read_thing is not visible")
	}
	_, handler := p.directTool(fn, nil)
	res, err := handler(context.Background(), directRequest(args))
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}
