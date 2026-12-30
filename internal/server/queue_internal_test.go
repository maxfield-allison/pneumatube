package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// holdExecutor starts a script, reports its code, and keeps it running until the test lets it go
// or its context ends. It stands in for a long script, so that a test controls who holds a slot.
type holdExecutor struct {
	started chan string
	proceed chan struct{}
}

func newHoldExecutor() *holdExecutor {
	return &holdExecutor{started: make(chan string, 32), proceed: make(chan struct{}, 32)}
}

func (e *holdExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	e.started <- req.Code
	select {
	case <-e.proceed:
		return runner.Result{OK: true, Value: json.RawMessage(`1`)}, nil
	case <-ctx.Done():
		return runner.Result{Error: &runner.ErrorInfo{Type: runner.ErrTypeCanceled, Message: "canceled"}}, nil
	}
}

// startedWithin returns the code of the next script the executor started.
func (e *holdExecutor) startedWithin(t *testing.T) string {
	t.Helper()
	select {
	case code := <-e.started:
		return code
	case <-time.After(queueTimeout):
		t.Fatal("timed out waiting for a script to start")
		return ""
	}
}

// startedNow lists the scripts started and not yet reported.
func (e *holdExecutor) startedNow() []string {
	var codes []string
	for {
		select {
		case code := <-e.started:
			codes = append(codes, code)
		default:
			return codes
		}
	}
}

// logSink collects JSON log lines from several goroutines.
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// scriptRows returns the "script" log lines, in the order they were written.
func (l *logSink) scriptRows(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var rows []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		if row["msg"] == "script" {
			rows = append(rows, row)
		}
	}
	return rows
}

// rowFor returns the script log line of the request that returned reply, found by its code hash.
func rowFor(t *testing.T, rows []map[string]any, code string) map[string]any {
	t.Helper()
	for _, row := range rows {
		if row["code_sha256"] == hashCode(code) {
			return row
		}
	}
	t.Fatalf("no script log line for code %q in %v", code, rows)
	return nil
}

// queueRig is a one-slot server over a holdExecutor.
type queueRig struct {
	srv  *Server
	exec *holdExecutor
	logs *logSink
}

// newQueueRig builds a server with one slot and the queue the options give it.
func newQueueRig(t *testing.T, queueWait time.Duration, maxQueued int, tweak func(*Options)) *queueRig {
	t.Helper()
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rig := &queueRig{exec: newHoldExecutor(), logs: &logSink{}}
	opts := Options{
		Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: catalogue.TypeScript, Filter: filter,
		MaxConcurrent: 1, QueueWait: queueWait, MaxQueued: maxQueued,
		Caller: neverCaller{}, Executor: rig.exec, Logger: slog.New(slog.NewJSONHandler(rig.logs, nil)),
	}
	if tweak != nil {
		tweak(&opts)
	}
	rig.srv, err = New(opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rig
}

// run starts a script in a goroutine and returns its reply channel.
func (r *queueRig) run(ctx context.Context, code string) <-chan ExecuteReply {
	out := make(chan ExecuteReply, 1)
	go func() { out <- r.srv.RunScript(ctx, "", code) }()
	return out
}

// waitQueued waits until n scripts of the first profile are in the queue.
func (r *queueRig) waitQueued(t *testing.T, n int) {
	t.Helper()
	st := &r.srv.profiles[0].slots
	waitUntil(t, "scripts to join the queue", func() bool { return r.srv.admit.queueLen(st) == n })
}

// hold starts a script that keeps the one slot until the test lets it go.
func (r *queueRig) hold(t *testing.T, code string) <-chan ExecuteReply {
	t.Helper()
	out := r.run(context.Background(), code)
	if got := r.exec.startedWithin(t); got != code {
		t.Fatalf("started %q, want %q", got, code)
	}
	return out
}

func replyWithin(t *testing.T, ch <-chan ExecuteReply) ExecuteReply {
	t.Helper()
	select {
	case reply := <-ch:
		return reply
	case <-time.After(queueTimeout):
		t.Fatal("timed out waiting for a reply")
		return ExecuteReply{}
	}
}

func TestExecuteQueuesScriptsAndStartsThemInArrivalOrderWhenSlotsFree(t *testing.T) {
	rig := newQueueRig(t, longWait, 8, nil)
	holder := rig.hold(t, "holder")
	replies := map[string]<-chan ExecuteReply{}
	order := []string{"first", "second", "third"}
	for i, code := range order {
		replies[code] = rig.run(context.Background(), code)
		rig.waitQueued(t, i+1)
	}

	rig.exec.proceed <- struct{}{} // the holder finishes
	var started []string
	for range order {
		started = append(started, rig.exec.startedWithin(t))
		rig.exec.proceed <- struct{}{}
	}

	if want := "first,second,third"; strings.Join(started, ",") != want {
		t.Fatalf("scripts started in order %v, want %s", started, want)
	}
	if got := replyWithin(t, holder); !got.OK {
		t.Errorf("holder reply = %+v, want ok", got)
	}
	for _, code := range order {
		if got := replyWithin(t, replies[code]); !got.OK {
			t.Errorf("%s reply = %+v error = %+v, want ok after its wait", code, got, got.Error)
		}
	}
	rows := rig.logs.scriptRows(t)
	if got := rowFor(t, rows, "holder")["queued_ms"]; got != float64(0) {
		t.Errorf("holder queued_ms = %v, want 0 for a script that did not wait", got)
	}
	for _, code := range order {
		if got, _ := rowFor(t, rows, code)["queued_ms"].(float64); got <= 0 {
			t.Errorf("%s queued_ms = %v, want the time it waited", code, got)
		}
	}
}

func TestExecuteAnswersBusyAfterQueueWaitAndSaysWhatToDo(t *testing.T) {
	rig := newQueueRig(t, 40*time.Millisecond, 4, nil)
	holder := rig.hold(t, "holder")

	got := replyWithin(t, rig.run(context.Background(), "late"))

	if got.OK || got.Error == nil || got.Error.Type != ErrTypeBusy {
		t.Fatalf("reply = %+v error = %+v, want a busy refusal", got, got.Error)
	}
	if want := "busy: all 1 script slots stayed busy for 40ms, so the script did not start; retry in a few seconds"; got.Error.Message != want {
		t.Errorf("message = %q, want %q", got.Error.Message, want)
	}
	if started := rig.exec.startedNow(); len(started) != 0 {
		t.Errorf("scripts %v started, want none after the refusal", started)
	}
	row := rowFor(t, rig.logs.scriptRows(t), "late")
	if queued, _ := row["queued_ms"].(float64); queued < 40 || row["outcome"] != ErrTypeBusy {
		t.Errorf("log row = %v, want outcome busy with queued_ms of at least 40", row)
	}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
}

func TestExecuteAnswersBusyAtOnceWhenTheQueueIsFull(t *testing.T) {
	rig := newQueueRig(t, longWait, 1, nil)
	holder := rig.hold(t, "holder")
	waiting := rig.run(context.Background(), "waiting")
	rig.waitQueued(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), queueTimeout)
	defer cancel()

	began := time.Now()
	got := rig.srv.RunScript(ctx, "", "overflow")

	if got.OK || got.Error == nil || got.Error.Type != ErrTypeBusy || ctx.Err() != nil {
		t.Fatalf("reply = %+v error = %+v, want an immediate busy refusal", got, got.Error)
	}
	if want := "busy: all 1 script slots are in use and 1 scripts are already waiting for one, which is the queue limit; retry in a few seconds"; got.Error.Message != want {
		t.Errorf("message = %q, want %q", got.Error.Message, want)
	}
	if took := time.Since(began); took > queueTimeout/2 {
		t.Errorf("the refusal took %s, want it at once", took)
	}
	if queued, _ := rowFor(t, rig.logs.scriptRows(t), "overflow")["queued_ms"].(float64); queued != 0 {
		t.Errorf("queued_ms = %v, want 0: it never waited", queued)
	}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
	rig.exec.startedWithin(t)
	rig.exec.proceed <- struct{}{}
	replyWithin(t, waiting)
}

func TestExecuteWithQueueWaitZeroAnswersBusyAsBeforeQueueing(t *testing.T) {
	rig := newQueueRig(t, 0, 16, nil)
	holder := rig.hold(t, "holder")

	got := rig.srv.RunScript(context.Background(), "", "second")

	if got.OK || got.Error == nil || got.Error.Type != ErrTypeBusy {
		t.Fatalf("reply = %+v error = %+v, want busy", got, got.Error)
	}
	if want := "busy: 1 scripts are already running, which is the limit; retry in a few seconds"; got.Error.Message != want {
		t.Errorf("message = %q, want %q", got.Error.Message, want)
	}
	if n := rig.srv.admit.queueLen(&rig.srv.profiles[0].slots); n != 0 {
		t.Errorf("%d scripts queued, want none", n)
	}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
}

func TestExecuteLeavesTheQueueWhenTheCallerCancelsOrDisconnectsAndNeverRuns(t *testing.T) {
	tests := []struct {
		name string
		// wire returns the context to run the script with, and the function that ends it.
		wire func() (context.Context, context.CancelFunc)
	}{
		{"the call is canceled", func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.Background())
		}},
		{"the HTTP client disconnects", func() (context.Context, context.CancelFunc) {
			request, cancel := context.WithCancel(context.Background())
			return context.WithValue(context.Background(), requestContextKey{}, request), cancel
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newQueueRig(t, longWait, 1, nil)
			holder := rig.hold(t, "holder")
			ctx, end := tt.wire()
			defer end()
			abandoned := rig.run(ctx, "abandoned")
			rig.waitQueued(t, 1)

			end()
			got := replyWithin(t, abandoned)

			if got.OK || got.Error == nil || got.Error.Type != runner.ErrTypeCanceled {
				t.Fatalf("reply = %+v error = %+v, want canceled", got, got.Error)
			}
			rig.waitQueued(t, 0)
			rig.exec.proceed <- struct{}{}
			replyWithin(t, holder)
			after := rig.run(context.Background(), "after")
			if code := rig.exec.startedWithin(t); code != "after" {
				t.Fatalf("started %q after the holder, want \"after\": the abandoned script must never run", code)
			}
			rig.exec.proceed <- struct{}{}
			replyWithin(t, after)
			row := rowFor(t, rig.logs.scriptRows(t), "abandoned")
			if row["outcome"] != runner.ErrTypeCanceled {
				t.Errorf("log row = %v, want outcome canceled", row)
			}
		})
	}
}

func TestDrainReleasesQueuedScriptsAsShuttingDownWhileARunningOneFinishes(t *testing.T) {
	rig := newQueueRig(t, longWait, 4, nil)
	holder := rig.hold(t, "holder")
	waiting := rig.run(context.Background(), "waiting")
	rig.waitQueued(t, 1)
	drainCtx, stopWaiting := context.WithCancel(context.Background())
	defer stopWaiting()
	drained := make(chan struct{})

	go func() { rig.srv.Drain(drainCtx); close(drained) }()
	got := replyWithin(t, waiting)

	if got.OK || got.Error == nil || got.Error.Type != ErrTypeShuttingDown {
		t.Fatalf("queued reply = %+v error = %+v, want shutting_down", got, got.Error)
	}
	select {
	case <-drained:
		t.Fatal("Drain returned while a script was still running")
	default:
	}
	rig.exec.proceed <- struct{}{}
	if reply := replyWithin(t, holder); !reply.OK {
		t.Errorf("running script = %+v, want it to finish normally", reply)
	}
	select {
	case <-drained:
	case <-time.After(queueTimeout):
		t.Fatal("Drain did not return after the running script finished")
	}
	if started := rig.exec.startedNow(); len(started) != 0 {
		t.Errorf("scripts %v started, want none: the queued one was released", started)
	}
}

func TestKillReleasesQueuedScriptsAsShuttingDownAndCancelsTheRunningOne(t *testing.T) {
	rig := newQueueRig(t, longWait, 4, nil)
	holder := rig.hold(t, "holder")
	waiting := rig.run(context.Background(), "waiting")
	rig.waitQueued(t, 1)

	go rig.srv.Kill()
	queued := replyWithin(t, waiting)
	running := replyWithin(t, holder)

	if queued.Error == nil || queued.Error.Type != ErrTypeShuttingDown {
		t.Errorf("queued reply error = %+v, want shutting_down", queued.Error)
	}
	if running.Error == nil || running.Error.Type != runner.ErrTypeCanceled {
		t.Errorf("running reply error = %+v, want canceled", running.Error)
	}
}

func TestQueueMetricsCountWaitsByResultAndBusyRefusalsByReason(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"default", "plain"}})
	if err != nil {
		t.Fatal(err)
	}
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rig := newQueueRig(t, 300*time.Millisecond, 1, func(o *Options) {
		o.Observer = observer
		o.Profiles = []Profile{{Name: "plain", DefaultLanguage: catalogue.TypeScript, Filter: filter}}
	})
	plain := rig.srv.byName["plain"]
	holder := rig.hold(t, "holder")
	code := "plain"
	if got := plain.runScript(context.Background(), executeInput{Code: &code}); got.Error == nil || got.Error.Type != ErrTypeBusy {
		t.Fatalf("plain profile reply = %+v, want busy", got)
	}
	timedOut := rig.run(context.Background(), "times out")
	rig.waitQueued(t, 1)
	if got := rig.srv.RunScript(context.Background(), "", "overflow"); got.Error == nil || got.Error.Type != ErrTypeBusy {
		t.Fatalf("overflow reply = %+v, want busy", got)
	}
	if got := replyWithin(t, timedOut); got.Error == nil || got.Error.Type != ErrTypeBusy {
		t.Fatalf("timed-out reply = %+v, want busy", got)
	}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
	holder = rig.hold(t, "second holder")
	granted := rig.run(context.Background(), "granted")
	rig.waitQueued(t, 1)
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
	rig.exec.startedWithin(t)
	rig.exec.proceed <- struct{}{}
	replyWithin(t, granted)

	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()

	for _, want := range []string{
		`pneumatube_script_queue_wait_seconds_count{profile="default",result="granted"} 1`,
		`pneumatube_script_queue_wait_seconds_count{profile="default",result="timeout"} 1`,
		`pneumatube_script_busy_total{profile="plain",reason="no_queue"} 1`,
		`pneumatube_script_busy_total{profile="default",reason="queue_full"} 1`,
		`pneumatube_script_busy_total{profile="default",reason="queue_timeout"} 1`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("metrics lack the line %q:\n%s", want, body)
		}
	}
}

func TestNewRefusesANegativeQueueSetting(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name      string
		queueWait time.Duration
		maxQueued int
	}{
		{"negative wait", -time.Second, 1},
		{"negative size", time.Second, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(Options{
				Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: catalogue.TypeScript, Filter: filter,
				MaxConcurrent: 1, QueueWait: tt.queueWait, MaxQueued: tt.maxQueued, Caller: neverCaller{}, Executor: neverExecutor{},
			}, nil)
			if err == nil || !strings.Contains(err.Error(), "QueueWait and MaxQueued must not be negative") {
				t.Errorf("New returned %v, want a refusal of the negative setting", err)
			}
		})
	}
}
