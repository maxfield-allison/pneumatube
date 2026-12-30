package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

// getBody returns the status code and body of one GET.
func getBody(t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestHealthEndpointsAndTheStatusCommandFollowARealServerThroughARefusedCredential(t *testing.T) {
	denotest.Require(t)
	gate := fakemcp.NewGate("X-Test-Token", firstUpstreamToken)
	gateway, err := fakemcp.NewGateway(func() http.Handler { return gate.Wrap(fakemcp.Handler(fakemcp.Options{})) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Stop)
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "upstream-token")
	writeTokenFile(t, tokenPath, firstUpstreamToken)
	cfg := writeTemp(t, dir, "pneumatube.yaml", "upstream:\n  name: demo\n  url: "+gateway.URL()+"\n  headers:\n    X-Test-Token:\n      file: "+tokenPath+
		"\nobservability:\n  metrics_listen: 127.0.0.1:0\n")
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	session := connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), DisableStandaloneSSE: true})
	addr := metricsAddress(t, s.stderr.String())
	base := "http://" + addr
	echo := func() string {
		return callTool(t, session, "execute", map[string]any{"code": `return await echo({text: "x"});`})
	}

	echo()
	healthzCode, _ := getBody(t, base+"/healthz")
	readyCode, _ := getBody(t, base+"/readyz")
	_, goodStatus := getBody(t, base+"/status")
	goodCode, goodTable, goodErr := runCLI("status", "--address", addr)
	gate.Require(secondUpstreamToken)
	echo()
	notReadyCode, notReadyBody := getBody(t, base+"/readyz")
	_, refusedStatus := getBody(t, base+"/status")
	badCode, badTable, _ := runCLI("status", "--address", addr)
	writeTokenFile(t, tokenPath, secondUpstreamToken)
	echo()
	backCode, _ := getBody(t, base+"/readyz")
	jsonCode, jsonOut, _ := runCLI("status", "--address", addr, "--json")
	s.stopAndWait(t)

	if healthzCode != http.StatusOK || readyCode != http.StatusOK {
		t.Errorf("healthz = %d, readyz = %d, want 200 for both while the upstream works", healthzCode, readyCode)
	}
	var good health.Snapshot
	if err := json.Unmarshal([]byte(goodStatus), &good); err != nil || !good.Ready || len(good.Upstreams) != 1 || good.Upstreams[0].Name != "demo" || good.Upstreams[0].State != health.StateOK {
		t.Errorf("status = %s (%v), want a ready server with the upstream demo ok", goodStatus, err)
	}
	if good.Upstreams[0].Catalogue.Tools != 20 || good.Server.Slots.Limit != 4 || good.Upstreams[0].LastSuccess == nil {
		t.Errorf("upstream = %+v, server = %+v, want 20 tools, a last success and the default 4 slots", good.Upstreams[0], good.Server)
	}
	if goodCode != 0 || goodErr != "" || !strings.HasPrefix(goodTable, "ready\n") || !strings.Contains(goodTable, "demo") || !strings.Contains(goodTable, "20 tools") {
		t.Errorf("status command = %d %q (stderr %q), want 0 and a ready table that lists demo with 20 tools", goodCode, goodTable, goodErr)
	}
	if notReadyCode != http.StatusServiceUnavailable || !strings.Contains(notReadyBody, "no upstream is usable") {
		t.Errorf("readyz after the refusal = %d %s, want 503 and its reason", notReadyCode, notReadyBody)
	}
	if !strings.Contains(refusedStatus, `"state":"credential_refused"`) || !strings.Contains(refusedStatus, `"credential_refusals":`) {
		t.Errorf("status after the refusal = %s, want credential_refused", refusedStatus)
	}
	if badCode != 1 || !strings.HasPrefix(badTable, "NOT READY: no upstream is usable\n") || !strings.Contains(badTable, "credential_refused") {
		t.Errorf("status command after the refusal = %d %q, want 1 and a table that says why", badCode, badTable)
	}
	if backCode != http.StatusOK {
		t.Errorf("readyz after the token was rewritten = %d, want 200", backCode)
	}
	var decoded health.Snapshot
	if jsonCode != 0 || json.Unmarshal([]byte(jsonOut), &decoded) != nil || !decoded.Ready {
		t.Errorf("status --json = %d %q, want 0 and a ready snapshot", jsonCode, jsonOut)
	}
	for name, text := range map[string]string{"status": goodStatus + refusedStatus, "table": goodTable + badTable, "json": jsonOut} {
		for _, secretText := range []string{firstUpstreamToken, secondUpstreamToken, gateway.URL()} {
			if strings.Contains(text, secretText) {
				t.Errorf("%s output carries %q, want no token and no upstream address", name, secretText)
			}
		}
	}
}

func TestStatusSaysPlainlyThatTheConfigurationHasNoMetricsListener(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	code, stdout, stderr := runCLI("status", "--config", cfg)

	if code != 2 || stdout != "" || !strings.Contains(stderr, "sets no observability.metrics_listen") || !strings.Contains(stderr, "no status endpoint") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and a plain statement that there is no listener to ask", code, stdout, stderr)
	}
}

func TestStatusReadsTheListenerAddressFromTheConfiguration(t *testing.T) {
	gone := freeLoopbackAddress(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "observability:\n  metrics_listen: "+gone+"\n")

	code, stdout, stderr := runCLI("status", "--config", cfg)

	if code != 1 || stdout != "" || !strings.Contains(stderr, "no server answered at "+gone) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 1 and the address from the configuration named", code, stdout, stderr)
	}
}

// freeLoopbackAddress returns a loopback address that nothing listens on.
func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestStatusRefusesBadUsageAndAddressesTheListenerCannotHave(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"neither flag", []string{"status"}, "exactly one of --config"},
		{"both flags", []string{"status", "--config", cfg, "--address", "127.0.0.1:9090"}, "exactly one of --config"},
		{"a stray argument", []string{"status", "--address", "127.0.0.1:9090", "extra"}, "no other arguments"},
		{"a zero timeout", []string{"status", "--address", "127.0.0.1:9090", "--timeout", "0s"}, "positive --timeout"},
		{"an address that is not host:port", []string{"status", "--address", "nonsense"}, `"nonsense" is not host:port`},
		{"a host that is not loopback", []string{"status", "--address", "192.0.2.1:9090"}, "not a numeric loopback address"},
		{"a name for the host", []string{"status", "--address", "localhost:9090"}, "not a numeric loopback address"},
		{"port zero", []string{"status", "--address", "127.0.0.1:0"}, "port 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(tt.args...)

			if code != 2 || stdout != "" || !strings.Contains(stderr, tt.want) {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and %q", code, stdout, stderr, tt.want)
			}
		})
	}
}

func TestStatusPrintsTheReasonAndExitsOneForAServerThatIsNotReady(t *testing.T) {
	now := time.Now().UTC()
	snapshot := health.Snapshot{
		Reason: health.ReasonNoUpstream,
		Upstreams: []health.Upstream{{
			Name: "demo", State: health.StateUnreachable, Since: now, ForSeconds: 125,
			Catalogue: health.Catalogue{Tools: 7, Stale: true, LastRefresh: &health.Refresh{At: now, Result: health.RefreshFailed, Failure: "unavailable"}},
		}},
		Server: health.Server{
			Slots:    health.Slots{InUse: 1, Limit: 4, Waiting: 2},
			Profiles: []health.Profile{{Name: "default", Slots: health.Slots{InUse: 1, Limit: 4, Waiting: 2}, QueueLimit: 16}},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(snapshot) }))
	t.Cleanup(srv.Close)

	code, stdout, stderr := runCLI("status", "--address", strings.TrimPrefix(srv.URL, "http://"))

	want := `NOT READY: no upstream is usable

UPSTREAM  STATE        FOR   LAST OK  CATALOGUE
demo      unreachable  2m5s  never    7 tools, last refresh failed (unavailable)

SLOTS            IN USE  LIMIT  WAITING  QUEUE LIMIT
all              1       4      2        
profile default  1       4      2        16
`
	if code != 1 || stdout != want || stderr != "" {
		t.Fatalf("code=%d stderr=%q stdout=\n%s\nwant 1 and\n%s", code, stderr, stdout, want)
	}
}

func TestStatusSaysSoWhenTheAddressAnswersSomethingElse(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)

	code, stdout, stderr := runCLI("status", "--address", strings.TrimPrefix(srv.URL, "http://"))

	if code != 1 || stdout != "" || !strings.Contains(stderr, "answered HTTP 404") || !strings.Contains(stderr, "metrics listener") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 1 and a hint that this is not the metrics listener", code, stdout, stderr)
	}
}

func TestStatusStopsWaitingForAServerThatDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })

	code, _, stderr := runCLI("status", "--address", strings.TrimPrefix(srv.URL, "http://"), "--timeout", "100ms")

	if code != 1 || !strings.Contains(stderr, "no server answered") {
		t.Fatalf("code=%d stderr=%q, want 1 after the timeout", code, stderr)
	}
}

func TestStatusUsageMentionsTheCommandInTheMainUsage(t *testing.T) {
	_, _, stderr := runCLI()

	if !strings.Contains(stderr, "  status    ask a running server") {
		t.Errorf("usage = %q, want the status command listed", stderr)
	}
}
