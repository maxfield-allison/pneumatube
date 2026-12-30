package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// env is a fixed environment for Load, so that no test reads or changes the real one.
type env map[string]string

func (e env) lookup(key string) (string, bool) {
	v, ok := e[key]
	return v, ok
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(t *testing.T, yaml string, e env) (*config.Config, error) {
	t.Helper()
	return config.Load(writeFile(t, t.TempDir(), "pneumatube.yaml", yaml), e.lookup)
}

const minimal = `
upstream:
  name: demo
  url: https://tools.example.com/mcp
`

func TestLoadFillsDefaultsForAMinimalFile(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Upstream.Name != "demo" || cfg.Upstream.URL != "https://tools.example.com/mcp" {
		t.Errorf("upstream = %+v, want demo and the URL", cfg.Upstream)
	}
	if cfg.DefaultLanguage != catalogue.TypeScript {
		t.Errorf("default language = %q, want typescript", cfg.DefaultLanguage)
	}
	l := cfg.Limits
	if l.WallTime != 10*time.Second || l.CallTimeout != 5*time.Second || l.MaxCalls != 50 || l.MaxParallelCalls != 8 || l.MaxResponseBytes != 4<<20 || l.ConnectTimeout != 15*time.Second {
		t.Errorf("limits = %+v, want the documented defaults", l)
	}
}

func TestLoadQueuesScriptsForTwoSecondsAndSixteenPlacesByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := config.Set(2 * time.Second); cfg.Limits.QueueWait != want {
		t.Errorf("queue_wait = %+v, want %+v", cfg.Limits.QueueWait, want)
	}
	if want := config.Set(16); cfg.Limits.MaxQueuedScripts != want {
		t.Errorf("max_queued_scripts = %+v, want %+v", cfg.Limits.MaxQueuedScripts, want)
	}
}

func TestLoadReadsTheQueueSettingsAndKeepsAnExplicitZero(t *testing.T) {
	tests := []struct {
		name, yaml string
		wait       time.Duration
		queued     int
	}{
		{"both set", "limits:\n  queue_wait: 750ms\n  max_queued_scripts: 40\n", 750 * time.Millisecond, 40},
		{"a bare zero wait", "limits:\n  queue_wait: 0\n", 0, 16},
		{"a zero wait with a unit", "limits:\n  queue_wait: 0s\n", 0, 16},
		{"zero places", "limits:\n  max_queued_scripts: 0\n", 2 * time.Second, 0},
		{"the largest values", "limits:\n  queue_wait: 5m\n  max_queued_scripts: 10000\n", 5 * time.Minute, 10000},
		{"a key with no value", "limits:\n  queue_wait:\n  max_queued_scripts:\n", 2 * time.Second, 16},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, nil)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Limits.QueueWait != config.Set(tt.wait) || cfg.Limits.MaxQueuedScripts != config.Set(tt.queued) {
				t.Errorf("queue_wait = %+v, max_queued_scripts = %+v, want %s and %d", cfg.Limits.QueueWait, cfg.Limits.MaxQueuedScripts, tt.wait, tt.queued)
			}
		})
	}
}

func TestLoadRefusesQueueSettingsOutsideTheirBoundsAndNamesTheKey(t *testing.T) {
	tests := []struct{ name, limits, want string }{
		{"negative wait", "queue_wait: -1s", "limits.queue_wait must be between 0 and 5m0s, got -1s"},
		{"wait above five minutes", "queue_wait: 5m1s", "limits.queue_wait must be between 0 and 5m0s, got 5m1s"},
		{"negative places", "max_queued_scripts: -1", "limits.max_queued_scripts must be between 0 and 10000, got -1"},
		{"places above the ceiling", "max_queued_scripts: 10001", "limits.max_queued_scripts must be between 0 and 10000, got 10001"},
		{"a wait that is not a duration", "queue_wait: soon", "cannot unmarshal !!str `soon` into time.Duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+"limits:\n  "+tt.limits+"\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadLetsTheEnvironmentOverrideTheQueueSettingsIncludingZero(t *testing.T) {
	tests := []struct {
		name   string
		yaml   string
		env    env
		wait   time.Duration
		queued int
	}{
		{"values", "", env{"PNEUMATUBE_LIMITS_QUEUE_WAIT": "30s", "PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS": "99"}, 30 * time.Second, 99},
		{"zero wait beats the file", "limits:\n  queue_wait: 4s\n", env{"PNEUMATUBE_LIMITS_QUEUE_WAIT": "0"}, 0, 16},
		{"zero places beats the file", "limits:\n  max_queued_scripts: 5\n", env{"PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS": "0"}, 2 * time.Second, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Limits.QueueWait != config.Set(tt.wait) || cfg.Limits.MaxQueuedScripts != config.Set(tt.queued) {
				t.Errorf("queue_wait = %+v, max_queued_scripts = %+v, want %s and %d", cfg.Limits.QueueWait, cfg.Limits.MaxQueuedScripts, tt.wait, tt.queued)
			}
		})
	}
}

func TestLoadRefusesBadQueueEnvironmentValuesAndNamesTheVariable(t *testing.T) {
	tests := []struct {
		name string
		env  env
		want string
	}{
		{"wait not a duration", env{"PNEUMATUBE_LIMITS_QUEUE_WAIT": "soon"}, `PNEUMATUBE_LIMITS_QUEUE_WAIT: "soon" is not a duration such as 2s`},
		{"places not a number", env{"PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS": "many"}, `PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS: "many" is not a whole number`},
		{"wait above the ceiling", env{"PNEUMATUBE_LIMITS_QUEUE_WAIT": "6m"}, "limits.queue_wait must be between 0 and 5m0s, got 6m0s"},
		{"places above the ceiling", env{"PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS": "20000"}, "limits.max_queued_scripts must be between 0 and 10000, got 20000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal, tt.env)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadReadsEveryField(t *testing.T) {
	yaml := `
upstream:
  name: demo
  url: http://localhost:8080/mcp
default_language: python
limits:
  wall_time: 30s
  call_timeout: 2s
  connect_timeout: 3s
  max_calls: 7
  max_parallel_calls: 3
  max_code_bytes: 1000
  max_result_bytes: 2000
  max_log_bytes: 3000
  max_response_bytes: 4000
  max_concurrent_scripts: 2
`

	cfg, err := load(t, yaml, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := config.Limits{WallTime: 30 * time.Second, CallTimeout: 2 * time.Second, ConnectTimeout: 3 * time.Second,
		MaxCalls: 7, MaxParallelCalls: 3, MaxCodeBytes: 1000, MaxResultBytes: 2000, MaxLogBytes: 3000, MaxResponseBytes: 4000, MaxConcurrentScripts: 2,
		QueueWait: config.Set(2 * time.Second), MaxQueuedScripts: config.Set(16)}
	if cfg.Limits != want || cfg.DefaultLanguage != catalogue.Python {
		t.Fatalf("limits = %+v language = %q, want %+v and python", cfg.Limits, cfg.DefaultLanguage, want)
	}
}

func TestLoadNamesEachMissingRequiredValue(t *testing.T) {
	_, err := load(t, "default_language: typescript\n", nil)

	if err == nil {
		t.Fatal("Load succeeded, want an error")
	}
	for _, want := range []string{"upstream.name is required", "upstream.url is required", "PNEUMATUBE_UPSTREAM_URL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestLoadRejectsAnUnreadableOrEmptyOrMisspeltFile(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		path string
		want string
	}{
		{"missing file", filepath.Join(dir, "absent.yaml"), "reading the configuration file"},
		{"empty file", writeFile(t, dir, "empty.yaml", "  \n"), "is empty"},
		{"misspelled key", writeFile(t, dir, "typo.yaml", minimal+"limits:\n  wall_tme: 5s\n"), "wall_tme"},
		{"not yaml", writeFile(t, dir, "bad.yaml", "upstream: [unclosed"), "not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Load(tt.path, env(nil).lookup)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestLoadRejectsInvalidValuesAndNamesThem(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"url with credentials", "upstream:\n  name: demo\n  url: https://user:pw@tools.example.com/mcp\n", "upstream.url must not carry a user name or password"},
		{"url with another scheme", "upstream:\n  name: demo\n  url: ftp://tools.example.com\n", "must start with http:// or https://"},
		{"url without a host", "upstream:\n  name: demo\n  url: http:///mcp\n", "upstream.url has no host"},
		{"bad upstream name", "upstream:\n  name: Demo Tools\n  url: http://x.example.com\n", "upstream.name"},
		{"unknown language", minimal + "default_language: cobol\n", `default_language: unknown language "cobol"`},
		{"negative limit", minimal + "limits:\n  max_calls: -1\n", "limits.max_calls must be greater than zero"},
		{"negative parallel calls", minimal + "limits:\n  max_parallel_calls: -1\n", "limits.max_parallel_calls must be greater than zero"},
		{"parallel calls above the ceiling", minimal + "limits:\n  max_parallel_calls: 1001\n", "limits.max_parallel_calls must not exceed 1000"},
		{"response limit above the ceiling", minimal + "limits:\n  max_response_bytes: 999999999\n", "limits.max_response_bytes must not exceed"},
		{"header with no source", minimal + "  headers:\n    X-Token: {}\n", "upstream.headers.X-Token needs exactly one of env and file"},
		{"header with two sources", minimal + "  headers:\n    X-Token: {env: A, file: /x}\n", "needs exactly one of env and file"},
		{"header owned by the transport", minimal + "  headers:\n    Content-Type: {env: A}\n", "set by the MCP transport"},
		{"invalid header name", minimal + "  headers:\n    \"bad name\": {env: A}\n", "not a valid header name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, tt.yaml, nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestLoadLetsTheEnvironmentOverrideTheFile(t *testing.T) {
	e := env{
		"PNEUMATUBE_UPSTREAM_URL":              "http://override.example.com/mcp",
		"PNEUMATUBE_LIMITS_MAX_CALLS":          "9",
		"PNEUMATUBE_LIMITS_MAX_PARALLEL_CALLS": "4",
		"PNEUMATUBE_LIMITS_WALL_TIME":          "45s",
		"PNEUMATUBE_DEFAULT_LANGUAGE":          "javascript",
	}

	cfg, err := load(t, minimal, e)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Upstream.URL != "http://override.example.com/mcp" || cfg.Limits.MaxCalls != 9 || cfg.Limits.MaxParallelCalls != 4 || cfg.Limits.WallTime != 45*time.Second || cfg.DefaultLanguage != catalogue.JavaScript {
		t.Fatalf("config = %+v, want the environment's values", cfg)
	}
}

func TestLoadReadsAnEnvironmentValueFromItsFileVariant(t *testing.T) {
	dir := t.TempDir()
	urlFile := writeFile(t, dir, "url", "http://from-file.example.com/mcp\n")

	cfg, err := config.Load(writeFile(t, dir, "c.yaml", "upstream:\n  name: demo\n"), env{"PNEUMATUBE_UPSTREAM_URL_FILE": urlFile}.lookup)

	if err != nil || cfg.Upstream.URL != "http://from-file.example.com/mcp" {
		t.Fatalf("url = %v, err = %v, want the file's content without the newline", cfg, err)
	}
}

func TestLoadRejectsAValueSetByBothItsVariableAndItsFileVariant(t *testing.T) {
	e := env{"PNEUMATUBE_UPSTREAM_URL": "http://a.example.com", "PNEUMATUBE_UPSTREAM_URL_FILE": "/some/file"}

	_, err := load(t, minimal, e)

	if err == nil || !strings.Contains(err.Error(), "set only one of PNEUMATUBE_UPSTREAM_URL and PNEUMATUBE_UPSTREAM_URL_FILE") {
		t.Fatalf("error = %v, want the conflict named", err)
	}
}

func TestLoadRejectsAnEnvironmentValueOfTheWrongKind(t *testing.T) {
	_, err := load(t, minimal, env{"PNEUMATUBE_LIMITS_MAX_CALLS": "many", "PNEUMATUBE_LIMITS_WALL_TIME": "soon"})

	if err == nil || !strings.Contains(err.Error(), "PNEUMATUBE_LIMITS_MAX_CALLS") || !strings.Contains(err.Error(), "PNEUMATUBE_LIMITS_WALL_TIME") {
		t.Fatalf("error = %v, want both variables named", err)
	}
}

const withHeaders = minimal + `  headers:
    Authorization:
      env: UPSTREAM_TOKEN
      prefix: "Bearer "
    X-Api-Key:
      file: %s
`

func TestLoadResolvesHeaderValuesFromTheEnvironmentAndFiles(t *testing.T) {
	dir := t.TempDir()
	keyFile := writeFile(t, dir, "key", "file-secret-value\n")
	yaml := strings.Replace(withHeaders, "%s", keyFile, 1)

	cfg, err := config.Load(writeFile(t, dir, "c.yaml", yaml), env{"UPSTREAM_TOKEN": "env-secret-value"}.lookup)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	headers := cfg.Upstream.ResolvedHeaders()
	if len(headers) != 2 || headers[0].Name != "Authorization" || headers[0].Value.Reveal() != "Bearer env-secret-value" ||
		headers[1].Name != "X-Api-Key" || headers[1].Value.Reveal() != "file-secret-value" {
		t.Fatalf("headers = %v, want Authorization then X-Api-Key with their values", headers)
	}
}

func TestLoadReadsAHeaderValueFromTheFileVariantOfItsVariable(t *testing.T) {
	dir := t.TempDir()
	tokenFile := writeFile(t, dir, "token", "docker-secret-value\n")
	yaml := minimal + "  headers:\n    Authorization: {env: UPSTREAM_TOKEN}\n"

	cfg, err := config.Load(writeFile(t, dir, "c.yaml", yaml), env{"UPSTREAM_TOKEN_FILE": tokenFile}.lookup)

	if err != nil || cfg.Upstream.ResolvedHeaders()[0].Value.Reveal() != "docker-secret-value" {
		t.Fatalf("err = %v, want the value read from UPSTREAM_TOKEN_FILE", err)
	}
}

func TestLoadNamesTheVariableWhenAHeaderValueIsMissing(t *testing.T) {
	_, err := load(t, minimal+"  headers:\n    Authorization: {env: UPSTREAM_TOKEN}\n", nil)

	if err == nil || !strings.Contains(err.Error(), "upstream.headers.Authorization") || !strings.Contains(err.Error(), "UPSTREAM_TOKEN is not set") {
		t.Fatalf("error = %v, want the header and the variable named", err)
	}
}

func TestLoadRefusesAHeaderValueWithControlCharactersWithoutEchoingIt(t *testing.T) {
	e := env{"UPSTREAM_TOKEN": "abc-secret\r\nX-Injected: 1"}

	_, err := load(t, minimal+"  headers:\n    Authorization: {env: UPSTREAM_TOKEN}\n", e)

	if err == nil || !strings.Contains(err.Error(), "control characters") {
		t.Fatalf("error = %v, want a control-character refusal", err)
	}
	if strings.Contains(err.Error(), "abc-secret") {
		t.Fatalf("error %q leaks the secret", err)
	}
}

func TestLoadRefusesAnEmptySecretFile(t *testing.T) {
	dir := t.TempDir()
	empty := writeFile(t, dir, "empty", "\n")
	yaml := minimal + "  headers:\n    X-Api-Key: {file: " + empty + "}\n"

	_, err := config.Load(writeFile(t, dir, "c.yaml", yaml), env(nil).lookup)

	if err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("error = %v, want an empty-file refusal", err)
	}
}

func TestRunnerLimitsCarryTheConfiguredValues(t *testing.T) {
	cfg, err := load(t, minimal+"limits:\n  wall_time: 20s\n  max_calls: 3\n", nil)
	if err != nil {
		t.Fatal(err)
	}

	got := cfg.Limits.Runner()

	if got.WallTime != 20*time.Second || got.MaxCalls != 3 || got.CallTimeout != 5*time.Second {
		t.Fatalf("runner limits = %+v, want 20s wall time, 3 calls and the default call timeout", got)
	}
}

func TestLoadReadsThePolicyLists(t *testing.T) {
	cfg, err := load(t, minimal+"policy:\n  allow: [\"list_*\"]\n  deny: [list_secrets]\n  allow_writes: [create_item]\n", nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := config.Policy{Allow: []string{"list_*"}, Deny: []string{"list_secrets"}, AllowWrites: []string{"create_item"}}
	if !reflect.DeepEqual(cfg.Policy, want) || cfg.Filter() == nil {
		t.Fatalf("policy = %+v, want %+v and a filter", cfg.Policy, want)
	}
}

func TestLoadReadsThePolicyReadsList(t *testing.T) {
	cfg, err := load(t, minimal+"policy:\n  reads: [\"list_*\", get_item]\n", nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"list_*", "get_item"}; !reflect.DeepEqual(cfg.Policy.Reads, want) {
		t.Fatalf("reads = %v, want %v", cfg.Policy.Reads, want)
	}
}

func TestLoadRejectsAnExactNameInBothReadsAndAllowWrites(t *testing.T) {
	_, err := load(t, minimal+"policy:\n  reads: [get_item]\n  allow_writes: [get_item]\n", nil)

	if err == nil || !strings.Contains(err.Error(), `policy.reads: "get_item" is also in policy.allow_writes`) {
		t.Fatalf("err = %v, want the overlap named", err)
	}
}

func TestLoadRejectsAMalformedPolicyPatternAndNamesTheList(t *testing.T) {
	_, err := load(t, minimal+"policy:\n  deny: [\"list_[\"]\n", nil)

	if err == nil || !strings.Contains(err.Error(), `policy.deny: "list_[" is not a valid pattern`) {
		t.Fatalf("err = %v, want the deny list named", err)
	}
}

func TestLoadFillsTheServerAndLogDefaults(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:8787" || cfg.Server.RefreshInterval != 5*time.Minute || cfg.Server.ShutdownGrace != 15*time.Second {
		t.Errorf("server = %+v, want loopback, 5m refresh and 15s grace", cfg.Server)
	}
	if cfg.Server.Token != nil || cfg.Log.Format != "json" || cfg.Log.DebugPayloads || cfg.Limits.MaxConcurrentScripts != 4 {
		t.Errorf("token=%v log=%+v scripts=%d, want no token, json, payloads off and 4 scripts", cfg.Server.Token, cfg.Log, cfg.Limits.MaxConcurrentScripts)
	}
}

func TestLoadReadsTheServerAndLogSections(t *testing.T) {
	yaml := minimal + `
server:
  listen: 0.0.0.0:9000
  token:
    env: SERVE_TOKEN
  refresh_interval: 30s
  shutdown_grace: 2s
log:
  format: text
  debug_payloads: true
`

	cfg, err := load(t, yaml, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Listen != "0.0.0.0:9000" || cfg.Server.RefreshInterval != 30*time.Second || cfg.Server.ShutdownGrace != 2*time.Second ||
		cfg.Log.Format != "text" || !cfg.Log.DebugPayloads {
		t.Fatalf("server = %+v log = %+v, want the file's values", cfg.Server, cfg.Log)
	}
}

func TestResolveTokenReadsTheEnvironmentVariableOrItsFileForm(t *testing.T) {
	dir := t.TempDir()
	tokenFile := writeFile(t, dir, "token", "from-a-file\n")
	cfg, err := load(t, minimal+"server:\n  token:\n    env: SERVE_TOKEN\n", env{"SERVE_TOKEN_FILE": tokenFile})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	token, ok, err := cfg.ResolveToken(env{"SERVE_TOKEN_FILE": tokenFile}.lookup)

	if err != nil || !ok || token.Reveal() != "from-a-file" {
		t.Fatalf("token ok=%v err=%v value=%q, want the file's text", ok, err, token.Reveal())
	}
	if _, _, err := cfg.ResolveToken(env{}.lookup); err == nil || !strings.Contains(err.Error(), "server.token: environment variable SERVE_TOKEN is not set") {
		t.Fatalf("err = %v, want the missing variable named", err)
	}
}

func TestResolveTokenReportsNoTokenWhenNoneIsConfigured(t *testing.T) {
	cfg, err := load(t, minimal, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, ok, err := cfg.ResolveToken(nil)

	if ok || err != nil {
		t.Fatalf("ok=%v err=%v, want no token and no error", ok, err)
	}
}

func TestLoadRejectsBadServerAndLogValuesAndNamesEachKey(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"listen without a port", "server:\n  listen: localhost\n", `server.listen: "localhost" is not host:port`},
		{"listen with a bad port", "server:\n  listen: \"127.0.0.1:99999\"\n", `server.listen: "127.0.0.1:99999" has no valid port`},
		{"refresh interval too short", "server:\n  refresh_interval: 1s\n", "server.refresh_interval must be at least 10s"},
		{"handle peers without a port", "server:\n  handle_peers: dispatcher-peers\n", "server.handle_peers must be host:port"},
		{"token with both sources", "server:\n  token:\n    env: A\n    file: /b\n", "server.token needs exactly one of env and file"},
		{"token with a prefix", "server:\n  token:\n    env: A\n    prefix: \"Bearer \"\n", "server.token.prefix is not used"},
		{"unknown log format", "log:\n  format: xml\n", `log.format "xml" must be "json" or "text"`},
		{"negative concurrency", "limits:\n  max_concurrent_scripts: -1\n", "limits.max_concurrent_scripts must be greater than zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadLetsEnvironmentVariablesOverrideTheServerAndLogSections(t *testing.T) {
	cfg, err := load(t, minimal, env{
		"PNEUMATUBE_SERVER_LISTEN": "127.0.0.1:9", "PNEUMATUBE_LOG_FORMAT": "text", "PNEUMATUBE_LOG_DEBUG_PAYLOADS": "true",
		"PNEUMATUBE_LIMITS_MAX_CONCURRENT_SCRIPTS": "9", "PNEUMATUBE_SERVER_SHUTDOWN_GRACE": "1s",
	})

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Listen != "127.0.0.1:9" || cfg.Log.Format != "text" || !cfg.Log.DebugPayloads || cfg.Limits.MaxConcurrentScripts != 9 || cfg.Server.ShutdownGrace != time.Second {
		t.Fatalf("server = %+v log = %+v limits = %+v, want the environment's values", cfg.Server, cfg.Log, cfg.Limits)
	}
}

func TestIsLoopbackListenAcceptsOnlyAddressesThisMachineAloneReaches(t *testing.T) {
	tests := map[string]bool{
		"127.0.0.1:8787": true, "[::1]:8787": true, "localhost:8787": true, "127.5.5.5:1": true,
		"0.0.0.0:8787": false, ":8787": false, "[::]:8787": false, "192.0.2.5:8787": false, "example.com:80": false, "nonsense": false,
	}
	for addr, want := range tests {
		if got := config.IsLoopbackListen(addr); got != want {
			t.Errorf("IsLoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestLoadRunsEveryEngineLocallyAndWatchesTheUpstreamByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Runners.Deno != "local" || cfg.Runners.Python != "local" || !cfg.Upstream.Watches() {
		t.Fatalf("runners = %+v, watches = %v, want local runners and a watching upstream", cfg.Runners, cfg.Upstream.Watches())
	}
}

func TestLoadReadsTheRunnersSectionAndTheWatchSwitch(t *testing.T) {
	yaml := minimal + "  watch_changes: false\nrunners:\n  deno: runner:7600\n  python: runner-python:7600\n"

	cfg, err := load(t, yaml, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Runners.Deno != "runner:7600" || cfg.Runners.Python != "runner-python:7600" || cfg.Upstream.Watches() {
		t.Fatalf("runners = %+v, watches = %v, want both addresses and no watching", cfg.Runners, cfg.Upstream.Watches())
	}
}

func TestLoadLetsTheEnvironmentChooseTheRunners(t *testing.T) {
	e := env{"PNEUMATUBE_RUNNERS_PYTHON": "192.0.2.5:7600", "PNEUMATUBE_UPSTREAM_WATCH_CHANGES": "false"}

	cfg, err := load(t, minimal+"runners:\n  python: local\n", e)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Runners.Deno != "local" || cfg.Runners.Python != "192.0.2.5:7600" || cfg.Upstream.Watches() {
		t.Fatalf("runners = %+v, watches = %v, want the environment's python address and no watching", cfg.Runners, cfg.Upstream.Watches())
	}
}

func TestLoadRejectsARunnerThatIsNeitherLocalNorAnAddress(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"no port", minimal + "runners:\n  deno: runner\n", `runners.deno: "runner" must be "local" or the host:port`},
		{"no host", minimal + "runners:\n  python: \":7600\"\n", `runners.python: ":7600" must be "local"`},
		{"port out of range", minimal + "runners:\n  python: runner:70000\n", `runners.python: "runner:70000" has no valid port`},
		{"unknown engine", minimal + "runners:\n  ruby: local\n", "field ruby not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, tt.yaml, nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

const goodHints = "functions:\n  get_report:\n    returns: plain text\n    kind: text\n"

func TestLoadDefaultsToFullStubsAndNoHints(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Stubs != catalogue.FormatFull || cfg.Hints() != nil || cfg.HintsPath() != "" {
		t.Errorf("stubs = %q, hints = %v, path = %q; want full, none, empty", cfg.Stubs, cfg.Hints(), cfg.HintsPath())
	}
}

func TestLoadReadsARelativeHintsFileFromTheConfigurationDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "hints.yaml", goodHints)
	path := writeFile(t, dir, "pneumatube.yaml", minimal+"hints_file: hints.yaml\nstubs: compact\n")
	t.Chdir(t.TempDir()) // a different working directory must not matter

	cfg, err := config.Load(path, env(nil).lookup)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	hint, ok := cfg.Hints().For("get_report")
	if !ok || hint.Kind != catalogue.KindText {
		t.Errorf("hint for get_report = %+v (found %v), want the text hint", hint, ok)
	}
	if cfg.HintsPath() != filepath.Join(dir, "hints.yaml") || cfg.Stubs != catalogue.FormatCompact {
		t.Errorf("path = %q, stubs = %q; want the file beside the configuration and compact", cfg.HintsPath(), cfg.Stubs)
	}
}

func TestLoadReadsAnAbsoluteHintsFile(t *testing.T) {
	hints := writeFile(t, t.TempDir(), "hints.yaml", goodHints)

	cfg, err := load(t, minimal+"hints_file: "+hints+"\n", nil)

	if err != nil || cfg.Hints().Len() != 1 || cfg.HintsPath() != hints {
		t.Fatalf("Load = %v, %v; want one hint read from %s", cfg, err, hints)
	}
}

func TestLoadRefusesAHintsFileItCannotUseAndNamesIt(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "bad.yaml", "functions:\n  get_report:\n    returns: x\n    kind: xml\n")
	writeFile(t, dir, "empty.yaml", "\n")
	tests := []struct {
		name string
		file string
		want []string
	}{
		{"a missing file", "absent.yaml", []string{"hints_file", filepath.Join(dir, "absent.yaml"), "no such file"}},
		{"an empty file", "empty.yaml", []string{"hints_file " + filepath.Join(dir, "empty.yaml"), "the file is empty"}},
		{"a malformed entry", "bad.yaml", []string{"hints_file " + filepath.Join(dir, "bad.yaml"), `functions."get_report"`, `kind "xml" must be text, json or object`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, dir, "pneumatube.yaml", minimal+"hints_file: "+tt.file+"\n")

			_, err := config.Load(path, env(nil).lookup)

			for _, want := range tt.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}

func TestLoadRefusesAnUnknownStubsValueAndLetsTheEnvironmentOverrideIt(t *testing.T) {
	_, err := load(t, minimal+"stubs: tiny\n", nil)
	cfg, envErr := load(t, minimal+"stubs: full\n", env{"PNEUMATUBE_STUBS": "compact"})

	if err == nil || !strings.Contains(err.Error(), `stubs: unknown format "tiny": use full or compact`) {
		t.Errorf("err = %v, want the stubs value named", err)
	}
	if envErr != nil || cfg.Stubs != catalogue.FormatCompact {
		t.Errorf("stubs = %v, err = %v; want compact from the environment", cfg, envErr)
	}
}

func TestLoadRepeatsAReadOnceAfterTwoHundredMillisecondsByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := config.Set(1); cfg.Resilience.ReadRetries != want {
		t.Errorf("read_retries = %+v, want %+v", cfg.Resilience.ReadRetries, want)
	}
	if want := config.Set(200 * time.Millisecond); cfg.Resilience.RetryBackoff != want {
		t.Errorf("retry_backoff = %+v, want %+v", cfg.Resilience.RetryBackoff, want)
	}
}

func TestLoadReadsTheResilienceSettingsAndKeepsAnExplicitZeroRetries(t *testing.T) {
	tests := []struct {
		name, yaml string
		retries    int
		backoff    time.Duration
	}{
		{"both set", "resilience:\n  read_retries: 3\n  retry_backoff: 1s\n", 3, time.Second},
		{"zero turns repeating off", "resilience:\n  read_retries: 0\n", 0, 200 * time.Millisecond},
		{"the largest values", "resilience:\n  read_retries: 5\n  retry_backoff: 30s\n", 5, 30 * time.Second},
		{"a key with no value", "resilience:\n  read_retries:\n  retry_backoff:\n", 1, 200 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, nil)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.ReadRetries != config.Set(tt.retries) || cfg.Resilience.RetryBackoff != config.Set(tt.backoff) {
				t.Errorf("read_retries = %+v, retry_backoff = %+v, want %d and %s", cfg.Resilience.ReadRetries, cfg.Resilience.RetryBackoff, tt.retries, tt.backoff)
			}
		})
	}
}

func TestLoadRefusesResilienceSettingsOutsideTheirBoundsAndNamesTheKey(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"negative retries", "read_retries: -1", "resilience.read_retries must be between 0 and 5, got -1"},
		{"more than five retries", "read_retries: 6", "resilience.read_retries must be between 0 and 5, got 6"},
		{"retries that are not a number", "read_retries: many", "cannot unmarshal !!str `many` into int"},
		{"a zero backoff", "retry_backoff: 0", "resilience.retry_backoff must be longer than zero and at most 30s, got 0s"},
		{"a negative backoff", "retry_backoff: -1s", "resilience.retry_backoff must be longer than zero and at most 30s, got -1s"},
		{"a backoff above thirty seconds", "retry_backoff: 31s", "resilience.retry_backoff must be longer than zero and at most 30s, got 31s"},
		{"a backoff that is not a duration", "retry_backoff: soon", "cannot unmarshal !!str `soon` into time.Duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+"resilience:\n  "+tt.yaml+"\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadLetsTheEnvironmentOverrideTheResilienceSettingsIncludingZero(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		env     env
		retries int
		backoff time.Duration
	}{
		{"values", "", env{"PNEUMATUBE_RESILIENCE_READ_RETRIES": "4", "PNEUMATUBE_RESILIENCE_RETRY_BACKOFF": "2s"}, 4, 2 * time.Second},
		{"zero retries beats the file", "resilience:\n  read_retries: 3\n", env{"PNEUMATUBE_RESILIENCE_READ_RETRIES": "0"}, 0, 200 * time.Millisecond},
		{"the variable beats the file for the backoff", "resilience:\n  retry_backoff: 5s\n", env{"PNEUMATUBE_RESILIENCE_RETRY_BACKOFF": "50ms"}, 1, 50 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.ReadRetries != config.Set(tt.retries) || cfg.Resilience.RetryBackoff != config.Set(tt.backoff) {
				t.Errorf("read_retries = %+v, retry_backoff = %+v, want %d and %s", cfg.Resilience.ReadRetries, cfg.Resilience.RetryBackoff, tt.retries, tt.backoff)
			}
		})
	}
}

func TestLoadRefusesBadResilienceEnvironmentValuesAndNamesTheVariable(t *testing.T) {
	tests := []struct {
		name string
		env  env
		want string
	}{
		{"retries not a number", env{"PNEUMATUBE_RESILIENCE_READ_RETRIES": "many"}, `PNEUMATUBE_RESILIENCE_READ_RETRIES: "many" is not a whole number`},
		{"backoff not a duration", env{"PNEUMATUBE_RESILIENCE_RETRY_BACKOFF": "soon"}, `PNEUMATUBE_RESILIENCE_RETRY_BACKOFF: "soon" is not a duration such as 2s`},
		{"retries above the ceiling", env{"PNEUMATUBE_RESILIENCE_READ_RETRIES": "9"}, "resilience.read_retries must be between 0 and 5, got 9"},
		{"backoff above the ceiling", env{"PNEUMATUBE_RESILIENCE_RETRY_BACKOFF": "1m"}, "resilience.retry_backoff must be longer than zero and at most 30s, got 1m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal, tt.env)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadTellsAnEmptyInstructionsTextFromAnUnsetOne(t *testing.T) {
	unset, err := load(t, minimal, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	empty, err := load(t, minimal+"server:\n  instructions: \"\"\n", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if unset.Server.Instructions.Set || !empty.Server.Instructions.Set || empty.Server.Instructions.Value != "" {
		t.Fatalf("unset=%+v empty=%+v, want unset and set-but-empty", unset.Server.Instructions, empty.Server.Instructions)
	}
}

func TestRunnerSecretsResolvePerEngineUsingEnvironmentOrFile(t *testing.T) {
	file := writeFile(t, t.TempDir(), "runner-key", "fixture-python-key-for-config-test\n")
	values := env{"DENO_KEY": "fixture-deno-key-for-config-test", "PYTHON_KEY_FILE": file}
	cfg, err := load(t, minimal+"runners:\n  deno: deno:7600\n  deno_secret: {env: DENO_KEY}\n  python: python:7600\n  python_secret: {env: PYTHON_KEY}\n", values)
	if err != nil {
		t.Fatal(err)
	}

	deno, denoErr := cfg.Runners.ResolveSecret(runner.EngineDeno, values.lookup)
	python, pythonErr := cfg.Runners.ResolveSecret(runner.EnginePython, values.lookup)

	if denoErr != nil || pythonErr != nil || deno.Reveal() != "fixture-deno-key-for-config-test" || python.Reveal() != "fixture-python-key-for-config-test" {
		t.Fatalf("runner secret sources did not resolve independently: %v, %v", denoErr, pythonErr)
	}
}

func TestExplicitlyEmptyRunnerServiceSecretFailsClosed(t *testing.T) {
	value, err := config.ResolveRunnerSecret(env{config.RunnerSecretEnv: ""}.lookup)

	if !value.IsEmpty() || err == nil || !strings.Contains(err.Error(), config.RunnerSecretEnv) {
		t.Fatalf("empty secret = %v, want an error naming %s", err, config.RunnerSecretEnv)
	}
}

func TestRunnerSecretRejectsShortValuesFromBothCommandAndConfiguredFile(t *testing.T) {
	const fragment = "short-fixture"
	service, serviceErr := config.ResolveRunnerSecret(env{config.RunnerSecretEnv: fragment}.lookup)
	file := writeFile(t, t.TempDir(), "runner-key", fragment)
	settings := config.Runners{DenoSecret: &config.HeaderSource{File: file}}
	dispatcher, dispatcherErr := settings.ResolveSecret(runner.EngineDeno, nil)
	for _, check := range []struct {
		empty  bool
		err    error
		source string
	}{{service.IsEmpty(), serviceErr, config.RunnerSecretEnv}, {dispatcher.IsEmpty(), dispatcherErr, file}} {
		if !check.empty || check.err == nil || !strings.Contains(check.err.Error(), check.source+" must supply at least 32 bytes") ||
			!strings.Contains(check.err.Error(), "head -c 32 /dev/urandom | base64") || strings.Contains(check.err.Error(), fragment) {
			t.Fatalf("short runner secret for %s did not produce a safe, actionable refusal", check.source)
		}
	}
}
