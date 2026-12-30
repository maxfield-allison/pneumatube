package dispatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const testSecret = "dispatch-test-secret-value"

type fixture struct {
	handler func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error)
	records *dispatch.Recorder
	logs    *bytes.Buffer
}

// newFixture connects to the fake and builds the catalogue the dispatcher serves.
func newFixture(t *testing.T, callTimeout time.Duration) fixture {
	t.Helper()
	srv := httptest.NewServer(fakemcp.Handler(fakemcp.Options{}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	client, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 5 * time.Second, CallTimeout: callTimeout,
		Headers: []upstream.Header{{Name: "X-Token", Value: secret.New(testSecret)}},
		Logger:  logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() }) // best effort at the end of a test
	tools, _, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := dispatch.New(catalogue.Build("fake", tools), client, logger)
	rec := &dispatch.Recorder{}
	return fixture{handler: d.Handler(rec), records: rec, logs: logs}
}

func TestHandlerCallsTheToolBehindAFunctionWhoseNameWasAdjusted(t *testing.T) {
	fx := newFixture(t, 5*time.Second)

	got, err := fx.handler(context.Background(), 1, "legacy_search_docs", json.RawMessage(`{}`))

	if err != nil || string(got) != `"docs: no results"` {
		t.Fatalf("got %s err %v, want the text of legacy-Search.Docs", got, err)
	}
}

func TestHandlerRecordsWhereEachResultCameFromOutsideTheValue(t *testing.T) {
	fx := newFixture(t, 5*time.Second)

	value, err := fx.handler(context.Background(), 1, "get_user", json.RawMessage(`{"id":7}`))
	if err != nil {
		t.Fatal(err)
	}

	want := []dispatch.CallRecord{{ResultID: "fake/get_user#1", Upstream: "fake", Tool: "get_user", Function: "get_user", Outcome: "ok", Attempts: 1}}
	if got := fx.records.Records(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("records = %+v, want %+v", got, want)
	}
	if strings.Contains(string(value), "fake/get_user") {
		t.Fatalf("value %s carries the result id", value)
	}
}

func TestHandlerPassesAToolErrorOnWithTheUpstreamsMessage(t *testing.T) {
	fx := newFixture(t, 5*time.Second)

	_, err := fx.handler(context.Background(), 1, "always_fails", json.RawMessage(`{}`))

	if err == nil || err.Error() != "backend exploded: code 42" {
		t.Fatalf("err = %v, want the upstream's message", err)
	}
	if got := fx.records.Records(); len(got) != 1 || got[0].Outcome != dispatch.OutcomeToolError {
		t.Fatalf("records = %+v, want one tool_error", got)
	}
}

func TestHandlerTellsTheScriptAboutATimeoutWithoutNamingTheUpstreamHost(t *testing.T) {
	fx := newFixture(t, 300*time.Millisecond)

	_, err := fx.handler(context.Background(), 1, "slow_tool", json.RawMessage(`{"ms":1500}`))

	if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("err = %v, want a timeout message with no address", err)
	}
	if got := fx.records.Records(); len(got) != 1 || got[0].Outcome != dispatch.OutcomeTimeout {
		t.Fatalf("records = %+v, want one timeout", got)
	}
}

func TestHandlerRefusesAFunctionThatIsNotInTheCatalogue(t *testing.T) {
	fx := newFixture(t, 5*time.Second)

	_, err := fx.handler(context.Background(), 1, "delete_everything", json.RawMessage(`{}`))

	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want a does-not-exist message", err)
	}
	if got := fx.records.Records(); len(got) != 0 {
		t.Fatalf("records = %+v, want none: nothing was called", got)
	}
}

func TestHandlerNeverLogsArgumentsResultsOrHeaderValues(t *testing.T) {
	fx := newFixture(t, 5*time.Second)

	_, _ = fx.handler(context.Background(), 1, "echo", json.RawMessage(`{"text":"private-argument-text"}`)) // the output is not under test

	if logs := fx.logs.String(); !strings.Contains(logs, "tool call finished") || strings.Contains(logs, "private-argument-text") || strings.Contains(logs, testSecret) {
		t.Fatalf("logs are missing the call event or leak call data: %s", logs)
	}
}

// failingCaller answers every call with err.
type failingCaller struct{ err error }

func (c failingCaller) CallTool(context.Context, string, json.RawMessage) (upstream.Result, error) {
	return upstream.Result{}, c.err
}

func TestHandlerGivesEachFailureItsKindAndRetryAnswer(t *testing.T) {
	cat := catalogue.Build("fake", []upstream.Tool{{Name: "echo"}})
	tests := []struct {
		name string
		err  error
		want guidance.Info
	}{
		{"an upstream that cannot be reached", &upstream.CallError{Tool: "echo", Kind: upstream.ErrUnavailable}, guidance.Info{Kind: "unavailable", Retry: "later"}},
		{"an upstream call that timed out", &upstream.CallError{Tool: "echo", Kind: upstream.ErrTimeout}, guidance.Info{Kind: "timeout", Retry: "later"}},
		{"a call whose context ran out", fmt.Errorf("slow: %w", context.DeadlineExceeded), guidance.Info{Kind: "timeout", Retry: "later"}},
		{"a response over the limit", &upstream.CallError{Tool: "echo", Kind: upstream.ErrTooLarge}, guidance.Info{Kind: "too_large", Retry: "no"}},
		{"a request the upstream rejected", &upstream.CallError{Tool: "echo", Kind: upstream.ErrRejected}, guidance.Info{Kind: "rejected", Retry: "no"}},
		{"a credential the upstream refused", &upstream.CallError{Tool: "echo", Kind: upstream.ErrUnauthorized}, guidance.Info{Kind: "unauthorized", Retry: "no"}},
		{"an error the tool reported", &upstream.ToolError{Tool: "echo", Message: "backend exploded"}, guidance.Info{Kind: "tool_error", Retry: "no"}},
		{"the caller's own cancellation", context.Canceled, guidance.Info{}},
		{"an error nothing recognizes", errors.New("odd"), guidance.Info{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := dispatch.New(cat, failingCaller{err: tt.err}, nil).Handler(nil)

			_, err := handler(context.Background(), 1, "echo", json.RawMessage(`{}`))

			got, _ := guidance.Of(err)
			if got != tt.want {
				t.Errorf("guidance = %+v, want %+v", got, tt.want)
			}
			if err == nil || err.Error() != tt.err.Error() {
				t.Errorf("error text = %v, want %q unchanged", err, tt.err)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("error %v no longer matches the original %v", err, tt.err)
			}
		})
	}
}

// droppingFixture is a fixture whose upstream loses the connection of its first tools/call
// requests, with a client set to repeat a read once.
func droppingFixture(t *testing.T, drops int64, readRetries int) (fixture, *atomic.Int64) {
	t.Helper()
	return droppingFixtureWithPolicy(t, drops, readRetries, nil)
}

// droppingFixtureWithPolicy is droppingFixture with the catalogue the dispatcher serves passed
// through the policy first, as the server does, so that a declared read is a read there. A nil
// cfg serves the catalogue whole.
func droppingFixtureWithPolicy(t *testing.T, drops int64, readRetries int, cfg *policy.Config) (fixture, *atomic.Int64) {
	t.Helper()
	wrapped, dropped := fakemcp.DropToolCalls(fakemcp.Handler(fakemcp.Options{}), drops)
	srv := httptest.NewServer(wrapped)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	client, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 5 * time.Second, CallTimeout: 5 * time.Second,
		ReadRetries: readRetries, RetryBackoff: 10 * time.Millisecond, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() }) // best effort at the end of a test
	tools, _, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	served := catalogue.Build("fake", tools)
	if cfg != nil {
		filter, err := policy.New(*cfg)
		if err != nil {
			t.Fatal(err)
		}
		served, _ = filter.Apply(served)
	}
	rec := &dispatch.Recorder{}
	return fixture{handler: dispatch.New(served, client, logger).Handler(rec), records: rec, logs: logs}, dropped
}

func TestHandlerRepeatsAReadWhoseConnectionDroppedAndRecordsTwoAttempts(t *testing.T) {
	fx, dropped := droppingFixture(t, 1, 1)

	got, err := fx.handler(context.Background(), 1, "echo", json.RawMessage(`{"text":"ping"}`))

	if err != nil || string(got) != `"echo: ping"` {
		t.Fatalf("got %s err %v, want the repeat to answer", got, err)
	}
	if records := fx.records.Records(); len(records) != 1 || records[0].Attempts != 2 || records[0].Outcome != dispatch.OutcomeOK || dropped.Load() != 1 {
		t.Fatalf("records = %+v, dropped = %d, want one ok call with 2 attempts", records, dropped.Load())
	}
}

func TestHandlerNeverRepeatsAWriteWhoseConnectionDropped(t *testing.T) {
	fx, dropped := droppingFixture(t, 1, 3)

	_, err := fx.handler(context.Background(), 1, "create_item", json.RawMessage(`{"title":"x"}`))

	if !errors.Is(err, upstream.ErrUnavailable) {
		t.Fatalf("err = %v, want the lost connection", err)
	}
	if records := fx.records.Records(); len(records) != 1 || records[0].Attempts != 1 || dropped.Load() != 1 {
		t.Fatalf("records = %+v, dropped = %d, want the write sent once", records, dropped.Load())
	}
}

// create_item carries no annotation, so only the operator's declaration can make it a read.

func TestHandlerRepeatsAnUnannotatedToolThatPolicyReadsDeclaresARead(t *testing.T) {
	fx, dropped := droppingFixtureWithPolicy(t, 1, 1, &policy.Config{Reads: []string{"create_item"}})

	got, err := fx.handler(context.Background(), 1, "create_item", json.RawMessage(`{"title":"x"}`))

	if err != nil || string(got) != `"created item 4: x"` {
		t.Fatalf("got %s err %v, want the repeat to answer", got, err)
	}
	if records := fx.records.Records(); len(records) != 1 || records[0].Attempts != 2 || dropped.Load() != 1 {
		t.Fatalf("records = %+v, dropped = %d, want one call with 2 attempts", records, dropped.Load())
	}
}

func TestHandlerDoesNotRepeatAnUnannotatedToolThatNoDeclarationNames(t *testing.T) {
	fx, dropped := droppingFixtureWithPolicy(t, 1, 3, &policy.Config{AllowWrites: []string{"create_item"}, Reads: []string{"get_nothing"}})

	_, err := fx.handler(context.Background(), 1, "create_item", json.RawMessage(`{"title":"x"}`))

	if !errors.Is(err, upstream.ErrUnavailable) {
		t.Fatalf("err = %v, want the lost connection", err)
	}
	if records := fx.records.Records(); len(records) != 1 || records[0].Attempts != 1 || dropped.Load() != 1 {
		t.Fatalf("records = %+v, dropped = %d, want the call sent once", records, dropped.Load())
	}
}

func TestHandlerWithNoRetriesConfiguredFailsAReadAtOnce(t *testing.T) {
	fx, _ := droppingFixture(t, 1, 0)

	_, err := fx.handler(context.Background(), 1, "echo", json.RawMessage(`{"text":"ping"}`))

	if info, ok := guidance.Of(err); !errors.Is(err, upstream.ErrUnavailable) || !ok || info.Kind != guidance.KindUnavailable || info.Retry != guidance.RetryLater {
		t.Fatalf("err = %v (%+v), want an unavailable failure that says later", err, info)
	}
	if records := fx.records.Records(); len(records) != 1 || records[0].Attempts != 1 {
		t.Fatalf("records = %+v, want one attempt", records)
	}
}
