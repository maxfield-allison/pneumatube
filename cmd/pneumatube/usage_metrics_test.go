package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

func TestServeReportsUsageAndValueMetricsWithTheConfiguredSettings(t *testing.T) {
	denotest.Require(t)
	settings := "observability:\n  metrics_listen: 127.0.0.1:0\n  function_label_limit: 1\n  bytes_per_token: 2.5\n  input_price_per_million_tokens: 3\n"
	s := startServe(t, strings.NewReader(""), "--config", writeConfig(t, startFake(t, ""), settings), "--listen", "127.0.0.1:0")
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true})

	reply := callTool(t, session, "execute", map[string]any{"code": `const r = await list_items({status:"open"}); await get_user({id: r.items[0].owner_id}); return r.items.length;`})

	if !strings.Contains(reply, `"ok":true`) {
		t.Fatalf("execute failed: %s", reply)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+metricsAddress(t, s.stderr.String())+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("metrics status=%d err=%v", res.StatusCode, err)
	}
	metrics := string(body)
	for _, want := range []string{
		`pneumatube_value_bytes_per_token 2.5`,
		`pneumatube_value_price_per_million_tokens{direction="input"} 3`,
		`pneumatube_model_turns_avoided_total 1`,
		`pneumatube_function_calls_total{function="list_items",outcome="ok"} 1`,
		`pneumatube_function_calls_total{function="other",outcome="ok"} 1`,
		`pneumatube_tool_list_bytes{profile="default",surface="pneumatube"} `,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %q:\n%s", want, metrics)
		}
	}
	if code := s.stopAndWait(t); code != 0 {
		t.Fatalf("serve exit=%d stderr=%s", code, s.stderr.String())
	}
}
