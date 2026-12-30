package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

type testSpan struct {
	Name         string `json:"name"`
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId"`
}

func TestServeExportsRelatedScriptAndCallSpansAndLoopbackMetrics(t *testing.T) {
	denotest.Require(t)
	exports := make(chan []byte, 8)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/traces" {
			http.NotFound(w, r)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "invalid export", http.StatusBadRequest)
			return
		}
		select {
		case exports <- data:
			_, _ = io.WriteString(w, "{}")
		default:
			http.Error(w, "unexpected export volume", http.StatusBadRequest)
		}
	}))
	defer sink.Close()
	cfg := writeConfig(t, startFake(t, ""), fmt.Sprintf("observability:\n  metrics_listen: 127.0.0.1:0\n  trace_endpoint: %q\n", sink.URL+"/v1/traces"))
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true})
	reply := callTool(t, session, "execute", map[string]any{"code": `await list_items({status:"open"}); return "private-fixture-marker";`})
	if !strings.Contains(reply, `"result":"private-fixture-marker"`) {
		t.Fatalf("execute did not reach the upstream: %s", reply)
	}
	addr := metricsAddress(t, s.stderr.String())
	req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("metrics status=%d err=%v", res.StatusCode, err)
	}
	for _, op := range []string{"script", "call"} {
		want := fmt.Sprintf(`pneumatube_operations_total{profile="default",language="typescript",operation=%q,outcome="ok"} 1`, op)
		if !strings.Contains(string(metrics), want) {
			t.Errorf("metrics missing %s", want)
		}
	}
	if strings.Contains(string(metrics), "private-fixture-marker") {
		t.Fatal("fixture payload appeared in metrics")
	}
	if code := s.stopAndWait(t); code != 0 {
		t.Fatalf("serve exit=%d stderr=%s", code, s.stderr.String())
	}
	spans := map[string]testSpan{}
	for len(exports) > 0 {
		data := <-exports
		if strings.Contains(string(data), "private-fixture-marker") || strings.Contains(string(data), "list_items") {
			t.Fatal("payload or tool name appeared in traces")
		}
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []testSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		for _, resource := range doc.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					spans[span.Name] = span
				}
			}
		}
	}
	script, call := spans["pneumatube.script"], spans["pneumatube.call"]
	if len(spans) != 2 || script.TraceID == "" || script.SpanID == "" ||
		call.TraceID != script.TraceID || call.ParentSpanID != script.SpanID {
		t.Fatalf("expected a script span and its child call, got %+v", spans)
	}
}

func metricsAddress(t *testing.T, logs string) string {
	t.Helper()
	for line := range strings.SplitSeq(logs, "\n") {
		var entry struct {
			Message string `json:"msg"`
			Address string `json:"listen"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "serving metrics" && entry.Address != "" {
			return entry.Address
		}
	}
	t.Fatal("no metrics listener address in the logs")
	return ""
}

func TestTraceExporterWarnsOnceOnlyForPlainHTTPBeyondLoopback(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		want     int
	}{
		{"http://192.0.2.1:4318/v1/traces", 1},
		{"https://192.0.2.1:4318/v1/traces", 0},
		{"http://127.0.0.1:4318/v1/traces", 0},
		{"http://[::1]:4318/v1/traces", 0},
		{"http://localhost:4318/v1/traces", 0},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			var logs strings.Builder
			cfg := &config.Config{Observability: config.Observability{TraceEndpoint: tc.endpoint}}
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			_, stop, err := startObservability(t.Context(), serveSetup{cfg: cfg}, logger)
			if err != nil {
				t.Fatal(err)
			}
			stop() // no spans were created, so the exporter has nothing to send
			const message = "trace export uses plain HTTP beyond loopback"
			if count := strings.Count(logs.String(), message); count != tc.want {
				t.Fatalf("warning count = %d, want %d, logs = %q", count, tc.want, logs.String())
			}
		})
	}
}
