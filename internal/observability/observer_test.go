package observability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.opentelemetry.io/otel/trace"

	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
)

func TestMetricsExposeValidPrometheusCountersAndCumulativeHistograms(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, script := observer.StartScript(context.Background(), "small", "typescript")
	_, call := observer.StartCall(ctx, "small", "typescript")
	call.End("ok")
	call.End("error")
	script.End("script_error")
	_, unknown := observer.StartScript(context.Background(), "untrusted-profile-value", "untrusted-language-value")
	unknown.End("untrusted-outcome-value")
	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("HTTP metrics response: %d %s", recorder.Code, recorder.Header())
	}
	body := recorder.Body.String()
	if strings.Contains(body, "untrusted") {
		t.Fatalf("unbounded label escaped normalization: %s", body)
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(body))
	if err != nil {
		t.Fatalf("invalid Prometheus text: %v", err)
	}
	counts := families["pneumatube_operations_total"]
	histograms := families["pneumatube_operation_duration_seconds"]
	if counts == nil || histograms == nil || len(counts.Metric) != 3 || len(histograms.Metric) != 3 {
		t.Fatalf("metric families: %s", body)
	}
	for _, metric := range counts.Metric {
		if metric.Counter.GetValue() != 1 {
			t.Fatalf("End was counted more than once: %s", body)
		}
	}
	for _, metric := range histograms.Metric {
		histogram := metric.Histogram
		if histogram.GetSampleCount() != 1 || histogram.GetSampleSum() < 0 || len(histogram.Bucket) != 10 {
			t.Fatalf("invalid histogram: %s", body)
		}
		var previous uint64
		for _, bucket := range histogram.Bucket {
			count := bucket.GetCumulativeCount()
			if count < previous || count > histogram.GetSampleCount() {
				t.Fatalf("histogram is not cumulative: %s", body)
			}
			previous = count
		}
		if previous != histogram.GetSampleCount() {
			t.Fatalf("infinite bucket did not include all operations: %s", body)
		}
	}
}

type exportedSpan struct {
	Name         string `json:"name"`
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId"`
	Attributes   []struct {
		Key   string `json:"key"`
		Value struct {
			String string `json:"stringValue"`
		} `json:"value"`
	} `json:"attributes"`
}

type exportedRequest struct {
	ResourceSpans []struct {
		ScopeSpans []struct {
			Spans []exportedSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

func TestOTLPExporterSendsCorrelatedScriptAndCallSpansToLoopback(t *testing.T) {
	var mu sync.Mutex
	var spans []exportedSpan
	var requestError string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/traces" ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" {
			requestError = "unexpected OTLP HTTP request metadata"
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || bytes.Contains(body, []byte("synthetic-secret")) {
			requestError = "could not safely read bounded OTLP request"
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var request exportedRequest
		if err := json.Unmarshal(body, &request); err != nil {
			requestError = err.Error()
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, resource := range request.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				spans = append(spans, scope.Spans...)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	defer sink.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=synthetic-secret")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=synthetic-secret")
	observer, err := observability.New(context.Background(), observability.Config{
		Profiles: []string{"small"}, TraceEndpoint: sink.URL + "/v1/traces",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, script := observer.StartScript(context.Background(), "small", "python")
	childCtx, call := observer.StartCall(ctx, "small", "python")
	parent := trace.SpanContextFromContext(ctx)
	child := trace.SpanContextFromContext(childCtx)
	if !parent.IsValid() || !child.IsValid() || parent.TraceID() != child.TraceID() || parent.SpanID() == child.SpanID() {
		t.Fatal("operation contexts did not contain related spans")
	}
	call.End("timeout")
	script.End("error")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := observer.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("flush loopback spans: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if requestError != "" || len(spans) != 2 {
		t.Fatalf("exported spans=%+v error=%s", spans, requestError)
	}
	var parentSpan, childSpan exportedSpan
	for _, span := range spans {
		switch span.Name {
		case "pneumatube.script":
			parentSpan = span
		case "pneumatube.call":
			childSpan = span
		default:
			t.Fatalf("unexpected span name %q", span.Name)
		}
		if len(span.Attributes) != 4 {
			t.Fatalf("attributes exceed the bounded contract: %+v", span.Attributes)
		}
	}
	if !strings.EqualFold(parentSpan.TraceID, parent.TraceID().String()) || childSpan.TraceID != parentSpan.TraceID ||
		childSpan.ParentSpanID != parentSpan.SpanID || !strings.EqualFold(childSpan.SpanID, child.SpanID().String()) {
		t.Fatalf("exported trace lost its parent-child relation: %+v", spans)
	}
}

func TestMetricsRemainRaceSafeUnderConcurrentOperationsAndScrapes(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"default"}})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			_, operation := observer.StartScript(context.Background(), "default", "javascript")
			operation.End("ok")
			observer.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
		})
	}
	group.Wait()
	response := httptest.NewRecorder()
	observer.Handler().ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	if !strings.Contains(response.Body.String(),
		`pneumatube_operations_total{profile="default",language="javascript",operation="script",outcome="ok"} 20`) {
		t.Fatalf("concurrent operations lost: %s", response.Body.String())
	}
}

func TestObserverRejectsAmbiguousProfilesAndTraceEndpoints(t *testing.T) {
	for _, config := range []observability.Config{
		{Profiles: []string{"same", "same"}},
		{Profiles: []string{"profile with spaces"}},
		{TraceEndpoint: "ftp://localhost/v1/traces"},
		{TraceEndpoint: "https://user:password@localhost/v1/traces"},
		{TraceEndpoint: "https://localhost/v1/traces?token=secret"},
		{TraceEndpoint: "https://localhost/v1/traces#fragment"},
	} {
		if _, err := observability.New(context.Background(), config); err == nil {
			t.Fatalf("invalid config accepted: %+v", config)
		}
	}
}

func TestMetricsExposeQueueWaitsAndBusyRefusalsWithBoundedLabels(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	observer.ObserveQueueWait("small", observability.QueueGranted, 200*time.Millisecond)
	observer.ObserveQueueWait("small", observability.QueueGranted, 3*time.Second)
	observer.ObserveQueueWait("small", observability.QueueTimeout, 2*time.Second)
	observer.ObserveQueueWait("untrusted-profile-value", "untrusted-result-value", time.Second)
	observer.CountBusy("small", observability.BusyQueueFull)
	observer.CountBusy("small", observability.BusyQueueFull)
	observer.CountBusy("small", observability.BusyNoQueue)
	observer.CountBusy("small", "untrusted-reason-value")
	recorder := httptest.NewRecorder()

	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()

	if strings.Contains(body, "untrusted") {
		t.Fatalf("an unbounded label escaped normalization: %s", body)
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(body))
	if err != nil {
		t.Fatalf("invalid Prometheus text: %v", err)
	}
	for _, want := range []string{
		`pneumatube_script_queue_wait_seconds_count{profile="small",result="granted"} 2`,
		`pneumatube_script_queue_wait_seconds_sum{profile="small",result="granted"} 3.2`,
		`pneumatube_script_queue_wait_seconds_bucket{profile="small",result="granted",le="0.5"} 1`,
		`pneumatube_script_queue_wait_seconds_bucket{profile="small",result="granted",le="5"} 2`,
		`pneumatube_script_queue_wait_seconds_count{profile="small",result="timeout"} 1`,
		`pneumatube_script_queue_wait_seconds_count{profile="other",result="other"} 1`,
		`pneumatube_script_busy_total{profile="small",reason="queue_full"} 2`,
		`pneumatube_script_busy_total{profile="small",reason="no_queue"} 1`,
		`pneumatube_script_busy_total{profile="small",reason="other"} 1`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("metrics lack the line %q:\n%s", want, body)
		}
	}
	if families["pneumatube_script_queue_wait_seconds"] == nil || families["pneumatube_script_busy_total"] == nil {
		t.Errorf("metric families = %v, want the queue histogram and the busy counter", families)
	}
}

func TestCallOutcomesKeepTheKindsOfUpstreamFailuresAndFoldAnythingElseIntoOther(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"ok", "timeout", "unavailable", "too_large", "rejected", "unauthorized", "tool_error", "refused", "canceled", "made-up-kind"} {
		_, call := observer.StartCall(context.Background(), "small", "typescript")
		call.End(outcome)
	}

	body := scrapeObserver(t, observer)

	for _, outcome := range []string{"ok", "timeout", "unavailable", "too_large", "rejected", "unauthorized", "tool_error", "refused", "canceled", "other"} {
		want := `pneumatube_operations_total{profile="small",language="typescript",operation="call",outcome="` + outcome + `"} 1` + "\n"
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "made-up-kind") {
		t.Errorf("an outcome outside the fixed words escaped normalization:\n%s", body)
	}
}

func scrapeObserver(t *testing.T, observer *observability.Observer) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

func TestHealthSourceAddsTheUpstreamAndSlotSeriesAndNothingWithoutOne(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"small"}})
	if err != nil {
		t.Fatal(err)
	}
	without := scrapeObserver(t, observer)
	age := int64(7)
	observer.SetHealthSource(func() health.Snapshot {
		return health.Snapshot{
			Upstreams: []health.Upstream{
				{Name: "alpha", State: health.StateDegraded, Catalogue: health.Catalogue{Tools: 4, AgeSeconds: &age}, CredentialRefusals: 2, SessionReplaced: 3, ReadRetries: 5},
				{Name: "beta", State: health.StateOK},
			},
			Server: health.Server{
				Slots:    health.Slots{InUse: 1, Limit: 4, Waiting: 2},
				Profiles: []health.Profile{{Name: "small", Slots: health.Slots{InUse: 1, Limit: 4, Waiting: 2}}, {Name: "not-listed", Slots: health.Slots{InUse: 3}}},
			},
		}
	})

	body := scrapeObserver(t, observer)

	// pneumatube_upstream_value_bytes_total is a usage metric and is always present, so the check
	// names the health families rather than the shared prefix.
	for _, healthFamily := range []string{"pneumatube_upstream_state", "pneumatube_upstream_catalogue", "pneumatube_upstream_tools",
		"pneumatube_upstream_credential", "pneumatube_upstream_session", "pneumatube_upstream_read", "pneumatube_script_slots_"} {
		if strings.Contains(without, healthFamily) {
			t.Errorf("a scrape with no health source holds the health family %s:\n%s", healthFamily, without)
		}
	}
	for _, want := range []string{
		`pneumatube_upstream_state{upstream="alpha",state="ok"} 0`,
		`pneumatube_upstream_state{upstream="alpha",state="degraded"} 1`,
		`pneumatube_upstream_state{upstream="alpha",state="unreachable"} 0`,
		`pneumatube_upstream_state{upstream="alpha",state="credential_refused"} 0`,
		`pneumatube_upstream_state{upstream="beta",state="ok"} 1`,
		`pneumatube_upstream_catalogue_age_seconds{upstream="alpha"} 7`,
		`pneumatube_upstream_tools{upstream="alpha"} 4`,
		`pneumatube_upstream_credential_refusals_total{upstream="alpha"} 2`,
		`pneumatube_upstream_session_replacements_total{upstream="alpha"} 3`,
		`pneumatube_upstream_read_retries_total{upstream="alpha"} 5`,
		`pneumatube_script_slots_limit 4`,
		`pneumatube_script_slots_in_use{profile="small"} 1`,
		`pneumatube_script_slots_waiting{profile="small"} 2`,
		`pneumatube_script_slots_in_use{profile="other"} 3`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("metrics lack the line %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `pneumatube_upstream_catalogue_age_seconds{upstream="beta"}`) {
		t.Errorf("an upstream with no good refresh has a catalogue age:\n%s", body)
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(body))
	if err != nil {
		t.Fatalf("the exposition is not valid Prometheus text: %v", err)
	}
	if got := families["pneumatube_upstream_state"].GetType().String(); got != "GAUGE" {
		t.Errorf("pneumatube_upstream_state is a %s, want a gauge", got)
	}
	if got := families["pneumatube_upstream_read_retries_total"].GetType().String(); got != "COUNTER" {
		t.Errorf("pneumatube_upstream_read_retries_total is a %s, want a counter", got)
	}
}

func TestUnknownToolRefreshesAreCountedByResultAndAnythingElseFoldsIntoOther(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{})
	if err != nil {
		t.Fatal(err)
	}
	before := scrapeObserver(t, observer)
	for _, result := range []string{observability.RefreshRan, observability.RefreshRan, observability.RefreshFailed, observability.RefreshJoined, observability.RefreshLimited, "made-up-result"} {
		observer.CountUnknownToolRefresh(result)
	}

	body := scrapeObserver(t, observer)

	if !strings.Contains(before, "# TYPE pneumatube_unknown_tool_refresh_total counter\n") || strings.Contains(before, "pneumatube_unknown_tool_refresh_total{") {
		t.Errorf("before any event the family is declared and has no series:\n%s", before)
	}
	for result, count := range map[string]string{"refreshed": "2", "failed": "1", "joined": "1", "limited": "1", "other": "1"} {
		want := `pneumatube_unknown_tool_refresh_total{result="` + result + `"} ` + count + "\n"
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "made-up-result") {
		t.Errorf("a result outside the fixed words escaped normalization:\n%s", body)
	}
}
