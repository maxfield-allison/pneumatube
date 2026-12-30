package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
)

const (
	remoteTestUpstreamURL   = "https://tools.example.test/private-path/mcp"
	remoteTestUpstreamToken = "remote-listener-token-91c4"
)

// remoteMetrics is one metrics listener started by serveMetrics, with what it was told to serve.
type remoteMetrics struct {
	base string
	logs *bytes.Buffer
}

// freePort returns a TCP port that nothing listens on right now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// writeMetricsConfig writes and loads a configuration whose upstream carries a URL and a token
// that a leak would show, and whose observability block is observability.
func writeMetricsConfig(t *testing.T, observabilityYAML string) (string, *config.Config) {
	t.Helper()
	t.Setenv("REMOTE_TEST_TOKEN", remoteTestUpstreamToken)
	path := writeTemp(t, t.TempDir(), "pneumatube.yaml", "upstream:\n  name: demo\n  url: "+remoteTestUpstreamURL+
		"\n  headers:\n    X-Test-Token:\n      env: REMOTE_TEST_TOKEN\nobservability:\n"+observabilityYAML)
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return path, cfg
}

// metricsFixture is what a metrics listener serves: an observer with one recorded operation and a
// record that holds one working upstream.
type metricsFixture struct {
	observer *observability.Observer
	source   func() health.Snapshot
}

func newMetricsFixture(t *testing.T) metricsFixture {
	t.Helper()
	observer, err := observability.New(t.Context(), observability.Config{Profiles: []string{"default"}})
	if err != nil {
		t.Fatal(err)
	}
	_, script := observer.StartScript(t.Context(), "default", "typescript")
	script.End("ok")
	record := health.New(health.Options{})
	record.CatalogueRefreshed("demo", 20)
	record.CallSucceeded("demo")
	return metricsFixture{observer: observer, source: func() health.Snapshot {
		return health.Assemble(record.Snapshot(), health.Server{Slots: health.Slots{Limit: 4}})
	}}
}

// startMetrics serves the metrics listener of cfg over a fresh fixture.
func startMetrics(t *testing.T, cfg *config.Config) remoteMetrics {
	t.Helper()
	return startMetricsOver(t, cfg, newMetricsFixture(t))
}

// startMetricsOver serves the metrics listener of cfg over fixture and stops it when the test
// ends. Requests go to 127.0.0.1 on the port the listener bound, which a wildcard listener accepts.
func startMetricsOver(t *testing.T, cfg *config.Config, fixture metricsFixture) remoteMetrics {
	t.Helper()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	stop, err := serveMetrics(t.Context(), serveSetup{cfg: cfg}, fixture.observer, fixture.source, logger)
	if err != nil {
		t.Fatalf("serveMetrics: %v", err)
	}
	t.Cleanup(stop)
	return remoteMetrics{base: "http://127.0.0.1:" + strconv.Itoa(boundPort(t, logs)), logs: logs}
}

// boundPort reads the port of the "serving metrics" line.
func boundPort(t *testing.T, logs *bytes.Buffer) int {
	t.Helper()
	_, port, err := net.SplitHostPort(metricsAddress(t, logs.String()))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// warnings returns the warn-level log entries.
func (m remoteMetrics) warnings(t *testing.T) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.SplitSeq(m.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["level"] == "WARN" {
			found = append(found, entry)
		}
	}
	return found
}

func TestRemoteMetricsListenerServesMetricsAndEveryHealthEndpoint(t *testing.T) {
	_, cfg := writeMetricsConfig(t, "  metrics_listen: 0.0.0.0:0\n  metrics_allow_remote: true\n")
	m := startMetrics(t, cfg)

	tests := []struct {
		path, want string
	}{
		{"/metrics", `pneumatube_operations_total{profile="default",language="typescript",operation="script",outcome="ok"} 1`},
		{"/healthz", `"alive":true`},
		{"/readyz", `"ready":true`},
		{"/status", `"name":"demo"`},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			code, body := getBody(t, m.base+tt.path)

			if code != http.StatusOK || !strings.Contains(body, tt.want) {
				t.Errorf("GET %s = %d %q, want 200 and %q", tt.path, code, body, tt.want)
			}
		})
	}
}

func TestMetricsListenerChecksHostOnLoopbackOnly(t *testing.T) {
	_, localCfg := writeMetricsConfig(t, "  metrics_listen: 127.0.0.1:0\n  metrics_allow_remote: true\n")
	_, remoteCfg := writeMetricsConfig(t, "  metrics_listen: 0.0.0.0:0\n  metrics_allow_remote: true\n")
	local, remote := startMetrics(t, localCfg), startMetrics(t, remoteCfg)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, tt := range []struct {
		listener   remoteMetrics
		path, host string
		want       int
	}{
		{local, "/metrics", "localhost", http.StatusOK},
		{local, "/metrics", "localhost:8080", http.StatusOK},
		{local, "/metrics", "127.23.45.67", http.StatusOK},
		{local, "/metrics", "127.23.45.67:8080", http.StatusOK},
		{local, "/metrics", "[::1]", http.StatusOK},
		{local, "/metrics", "[::1]:8080", http.StatusOK},
		{local, "/metrics", "metrics.example.test", http.StatusForbidden},
		{local, "/healthz", "metrics.example.test", http.StatusForbidden},
		{local, "/readyz", "metrics.example.test", http.StatusForbidden},
		{local, "/status", "metrics.example.test", http.StatusForbidden},
		{remote, "/metrics", "metrics.example.test", http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tt.listener.base+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tt.host
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("GET %s with Host %q: status = %d, want %d", req.URL, tt.host, resp.StatusCode, tt.want)
		}
	}
}

func TestRemoteMetricsListenerServesTheSameMetricsAndStatusAsALoopbackOne(t *testing.T) {
	_, remoteCfg := writeMetricsConfig(t, "  metrics_listen: 0.0.0.0:0\n  metrics_allow_remote: true\n")
	_, loopbackCfg := writeMetricsConfig(t, "  metrics_listen: 127.0.0.1:0\n")
	fixture := newMetricsFixture(t)
	remote, loopback := startMetricsOver(t, remoteCfg, fixture), startMetricsOver(t, loopbackCfg, fixture)

	for _, path := range []string{"/metrics", "/status"} {
		t.Run(path, func(t *testing.T) {
			_, fromRemote := getBody(t, remote.base+path)
			_, fromLoopback := getBody(t, loopback.base+path)

			if path == "/status" {
				fromRemote, fromLoopback = withoutTimes(t, fromRemote), withoutTimes(t, fromLoopback)
			}
			if fromRemote != fromLoopback {
				t.Errorf("%s differs between the listeners:\nremote:   %s\nloopback: %s", path, fromRemote, fromLoopback)
			}
		})
	}
}

// withoutTimes decodes a status and writes it back without the fields that hold the clock, so two
// servers started a moment apart compare equal.
func withoutTimes(t *testing.T, status string) string {
	t.Helper()
	var s health.Snapshot
	if err := json.Unmarshal([]byte(status), &s); err != nil {
		t.Fatalf("status is not a snapshot: %v: %s", err, status)
	}
	for i := range s.Upstreams {
		u := &s.Upstreams[i]
		u.Since, u.ForSeconds, u.LastSuccess = time.Time{}, 0, nil
		u.Catalogue.AgeSeconds, u.Catalogue.LastRefresh = nil, nil
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestRemoteStatusCarriesNoUpstreamAddressHeaderOrToken(t *testing.T) {
	_, cfg := writeMetricsConfig(t, "  metrics_listen: 0.0.0.0:0\n  metrics_allow_remote: true\n")
	m := startMetrics(t, cfg)

	_, status := getBody(t, m.base+"/status")
	_, metrics := getBody(t, m.base+"/metrics")

	for name, text := range map[string]string{"/status": status, "/metrics": metrics} {
		for _, leak := range []string{remoteTestUpstreamURL, "tools.example.test", "private-path", remoteTestUpstreamToken, "X-Test-Token"} {
			if strings.Contains(text, leak) {
				t.Errorf("%s carries %q, want nothing a remote reader could use to reach the upstream", name, leak)
			}
		}
	}
}

func TestMetricsListenerWarnsOnceWhenItIsNotOnLoopback(t *testing.T) {
	tests := []struct {
		name, yaml string
		wantWarn   bool
	}{
		{"a wildcard", "  metrics_listen: 0.0.0.0:0\n  metrics_allow_remote: true\n", true},
		{"loopback with remote allowed", "  metrics_listen: 127.0.0.1:0\n  metrics_allow_remote: true\n", false},
		{"loopback by default", "  metrics_listen: 127.0.0.1:0\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, cfg := writeMetricsConfig(t, tt.yaml)

			m := startMetrics(t, cfg)

			warns := m.warnings(t)
			if !tt.wantWarn {
				if len(warns) != 0 {
					t.Errorf("warnings = %v, want none for a loopback listener", warns)
				}
				return
			}
			if len(warns) != 1 {
				t.Fatalf("warnings = %v, want exactly one", warns)
			}
			msg, _ := warns[0]["msg"].(string)
			if !strings.Contains(msg, "need no credential") || !strings.Contains(msg, "network policy") {
				t.Errorf("warning = %q, want it to say the endpoints need no credential and to name network policy", msg)
			}
			if listen, _ := warns[0]["listen"].(string); listen != metricsAddress(t, m.logs.String()) {
				t.Errorf("warning listen = %q, want the address already logged", listen)
			}
			for _, secretText := range []string{remoteTestUpstreamURL, remoteTestUpstreamToken} {
				if strings.Contains(m.logs.String(), secretText) {
					t.Errorf("logs carry %q", secretText)
				}
			}
		})
	}
}

func TestStatusConfigDialsLoopbackWhenTheListenerIsAWildcard(t *testing.T) {
	tests := []struct {
		name, host string
		needsIPv6  bool
	}{
		{"0.0.0.0", "0.0.0.0", false},
		{"the IPv6 wildcard", "[::]", true},
		{"no host", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.needsIPv6 {
				if ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "[::1]:0"); err != nil {
					t.Skipf("no IPv6 here: %v", err)
				} else {
					_ = ln.Close()
				}
			}
			port := freePort(t)
			listen := tt.host + ":" + strconv.Itoa(port)
			path, cfg := writeMetricsConfig(t, "  metrics_listen: \""+listen+"\"\n  metrics_allow_remote: true\n")
			startMetrics(t, cfg)

			code, stdout, stderr := runCLI("status", "--config", path)

			if code != 0 || !strings.HasPrefix(stdout, "ready\n") || !strings.Contains(stdout, "demo") || stderr != "" {
				t.Errorf("status --config for %s = %d %q (stderr %q), want 0 and a ready table that lists demo", listen, code, stdout, stderr)
			}
		})
	}
}

func TestStatusConfigNamesTheListenerItDialedWhenNothingAnswersOnAWildcard(t *testing.T) {
	port := freePort(t)
	path, _ := writeMetricsConfig(t, "  metrics_listen: 0.0.0.0:"+strconv.Itoa(port)+"\n  metrics_allow_remote: true\n")

	code, stdout, stderr := runCLI("status", "--config", path)

	if want := "no server answered at 127.0.0.1:" + strconv.Itoa(port); code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Errorf("code=%d stdout=%q stderr=%q, want 1 and %q", code, stdout, stderr, want)
	}
}

func TestStatusAddressStillRefusesAHostThatIsNotLoopbackWhateverTheConfigurationAllows(t *testing.T) {
	code, stdout, stderr := runCLI("status", "--address", "0.0.0.0:9464")

	if code != 2 || stdout != "" || !strings.Contains(stderr, "not a numeric loopback address") {
		t.Errorf("code=%d stdout=%q stderr=%q, want 2 and the loopback refusal", code, stdout, stderr)
	}
}

func TestServeWithARemoteMetricsListenerAnswersProbesWarnsAndLetsStatusFindIt(t *testing.T) {
	denotest.Require(t)
	port := strconv.Itoa(freePort(t))
	cfg := writeConfig(t, startFake(t, cliSecret), "observability:\n  metrics_listen: 0.0.0.0:"+port+"\n  metrics_allow_remote: true\n")
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	s.endpoint(t)
	base := "http://127.0.0.1:" + port

	codes := map[string]int{}
	for _, path := range []string{"/metrics", "/healthz", "/readyz", "/status"} {
		codes[path], _ = getBody(t, base+path)
	}
	statusCode, table, statusErr := runCLI("status", "--config", cfg)
	s.stopAndWait(t)

	for path, code := range codes {
		if code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200 on a remote listener", path, code)
		}
	}
	if statusCode != 0 || !strings.HasPrefix(table, "ready\n") || statusErr != "" {
		t.Errorf("status --config = %d %q (stderr %q), want 0 and a ready table", statusCode, table, statusErr)
	}
	if got := strings.Count(s.stderr.String(), "need no credential"); got != 1 {
		t.Errorf("the start-up log has %d warnings about the open listener, want 1: %s", got, s.stderr.String())
	}
}
