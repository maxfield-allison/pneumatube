// Package config loads and validates Pneumatube's single YAML configuration file.
//
// Environment variables beat the file, and the file
// beats the defaults. Command-line flags, where a command has them, beat all three. Every
// environment variable takes the PNEUMATUBE_ prefix, and each also accepts a _FILE variant that
// names a file holding the value, so a secret never has to sit in the process environment.
//
// Header values for the upstream are never written in the file. Each names the environment
// variable or the file that holds it, and the resolved text lives only in a secret.Value.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
	"github.com/maxfield-allison/pneumatube/internal/value"
)

// EnvPrefix starts the name of every environment variable that overrides the file.
const EnvPrefix = "PNEUMATUBE_"

// FileSuffix, appended to an environment variable name, names a file that holds the value.
const FileSuffix = "_FILE"

// Defaults for the limits the runner does not already own.
const (
	// DefaultConnectTimeout bounds connecting to the upstream and listing its tools.
	DefaultConnectTimeout = 15 * time.Second
	// DefaultMaxResponseBytes bounds one upstream HTTP response. It equals the runner's own cap on
	// one call result, so a larger response could not reach the script anyway.
	DefaultMaxResponseBytes = 4 << 20
	// DefaultLanguage is used when neither the file nor the environment names one.
	DefaultLanguage = catalogue.TypeScript
	// DefaultStubs is how much of a function describe writes when nothing says otherwise.
	DefaultStubs = catalogue.FormatFull
	// DefaultListen is the address `serve` listens on: loopback, so that nothing is exposed
	// until the operator chooses it.
	DefaultListen = "127.0.0.1:8787"
	// DefaultRefreshInterval is how often the server asks the upstream for its tool list again.
	DefaultRefreshInterval = 5 * time.Minute
	// DefaultShutdownGrace is how long running scripts may finish after a stop signal before
	// they are killed.
	DefaultShutdownGrace = 15 * time.Second
	// DefaultMaxConcurrentScripts is the most scripts that run at once.
	DefaultMaxConcurrentScripts = 4
	// DefaultQueueWait is how long a script waits for a free slot before it is refused as busy.
	DefaultQueueWait = 2 * time.Second
	// DefaultMaxQueuedScripts is how many scripts of one profile may wait for a slot at once.
	DefaultMaxQueuedScripts = 16
	// DefaultReadRetries is how many times a read is repeated after its connection fails.
	DefaultReadRetries = 1
	// DefaultRetryBackoff is the pause before the first repeat of a read.
	DefaultRetryBackoff = 200 * time.Millisecond
	// DefaultLogFormat is the log line format.
	DefaultLogFormat = LogJSON
)

// Log formats.
const (
	LogJSON = "json"
	LogText = "text"
)

const (
	// maxConfigBytes bounds the configuration file.
	maxConfigBytes = 1 << 20
	// maxSecretFileBytes bounds a file that holds one secret value.
	maxSecretFileBytes = 64 << 10
	// maxResponseBytesCeiling is the largest upstream response limit an operator may set.
	maxResponseBytesCeiling = 64 << 20
	maxParallelCallsCeiling = runner.MaxParallelCallsLimit
	// maxHeaderValueBytes bounds a resolved header value.
	maxHeaderValueBytes = 8 << 10
	// minRefreshInterval keeps a misconfigured interval from hammering the upstream.
	minRefreshInterval = 10 * time.Second
	// maxQueueWaitCeiling is the longest a script may be made to wait for a slot. A client that waits
	// longer than this has usually given up on the call, and the wait ties up its connection.
	maxQueueWaitCeiling = 5 * time.Minute
	// maxReadRetriesCeiling is the most times a read may be repeated. A connection that is still
	// down after five repeats is not coming back within a call's deadline.
	maxReadRetriesCeiling = 5
	// maxQueuedScriptsCeiling is the most scripts that may wait for a slot at once. Each waiter is an
	// open request, so the bound stops a mistyped value from lifting the limit altogether.
	maxQueuedScriptsCeiling = 10000
)

var (
	upstreamNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	headerNamePattern   = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	// ownedHeaders are set by the MCP transport; configuring one would break the protocol.
	ownedHeaders = map[string]bool{
		"accept": true, "content-type": true, "content-length": true, "host": true,
		"mcp-session-id": true, "mcp-protocol-version": true, "last-event-id": true,
		"transfer-encoding": true, "connection": true,
	}
)

// Config is the validated configuration.
type Config struct {
	// DirectTools opts only the default profile into exact direct function names.
	DirectTools   []string            `yaml:"direct_tools"`
	ScriptTools   scriptToolSelection `yaml:"script_tools"`
	HideCoreTools bool                `yaml:"hide_core_tools"`

	Upstream        Upstream           `yaml:"upstream"`
	Upstreams       []Upstream         `yaml:"upstreams"`
	DefaultLanguage catalogue.Language `yaml:"default_language"`
	Limits          Limits             `yaml:"limits"`
	Policy          Policy             `yaml:"policy"`
	Runners         Runners            `yaml:"runners"`
	Server          Server             `yaml:"server"`
	Log             Log                `yaml:"log"`
	Samples         Samples            `yaml:"samples"`
	Resilience      Resilience         `yaml:"resilience"`
	Observability   Observability      `yaml:"observability"`
	// Profiles are named views of the configured upstreams, each with its own policy, defaults and
	// endpoint. See ProfileSpec; Profile and Profiles return them resolved.
	ProfileSpecs profileSpecs `yaml:"profiles"`

	// Stubs is how much of a function the describe tool writes unless a call asks otherwise: "full"
	// (the default) or "compact", one line per function.
	Stubs catalogue.StubFormat `yaml:"stubs"`
	// SearchRoutes adds missing schema-declared connections to search. It defaults to true.
	SearchRoutes Optional[bool] `yaml:"search_routes"`
	// NextStepHints suggests lookups for IDs in successful results. It defaults to true.
	NextStepHints Optional[bool] `yaml:"next_step_hints"`
	// HintsFile is the path of the file of return-shape hints. A relative path is read from the
	// directory that holds the configuration file. Empty means no hints.
	HintsFile string `yaml:"hints_file"`
	// ScriptLibraryFile enables a reviewed script library in the default profile.
	ScriptLibraryFile string `yaml:"script_library_file"`
	// ResultHandles enables result storage and retrieval in the default profile.
	ResultHandles bool `yaml:"result_handles"`

	filter *policy.Filter
	// dir is the directory of the configuration file, which relative paths in it are read from.
	dir        string
	hintsPath  string
	hintsFound *catalogue.Hints
	// resolved holds the default profile first, then the named ones in name order.
	resolved []*Profile
}

// Hints returns the return-shape hints that hints_file names, or nil when it names none.
func (c *Config) Hints() *catalogue.Hints { return c.hintsFound }

// HintsPath returns the path hints_file resolved to, or an empty string when it names none.
func (c *Config) HintsPath() string { return c.hintsPath }

// Server configures the `serve` command.
type Server struct {
	// Listen is the HTTP address, host:port. Command-line --listen overrides it.
	Listen string `yaml:"listen"`
	// Token says where the inbound bearer token comes from. A client of the HTTP endpoint must send
	// it. It is required to listen on any address that is not loopback; stdio needs none.
	Token *HeaderSource `yaml:"token"`
	// RefreshInterval is how often the upstream's tool list is read again.
	RefreshInterval time.Duration `yaml:"refresh_interval"`
	// ShutdownGrace is how long running scripts may finish after SIGINT or SIGTERM.
	ShutdownGrace time.Duration `yaml:"shutdown_grace"`
	// StatusTool offers a fourth MCP tool, status, that reports the health of the upstreams and the
	// script slots. It is off by default to save tokens for clients that send the full tool list.
	StatusTool bool `yaml:"status_tool"`
	// Instructions is the text the server sends a client when it connects; MCP clients such as
	// Claude Code place it in the model's system prompt. Unset sends the built-in text, which
	// says when to choose execute and lists the profile's saved scripts. An empty string sends
	// none. A {saved_scripts} line in a custom text is replaced by that list.
	Instructions Optional[string] `yaml:"instructions"`
	// HandlePeers is a host:port whose name resolves to every copy of this server, such as a
	// Kubernetes headless Service. When set, a copy asked for a result handle it does not hold
	// asks the others for it, so several copies can serve one client. Unset means one copy.
	HandlePeers string `yaml:"handle_peers"`
}

// RunnerLocal is the value of a runner that runs on this machine, as a process of this program.
const RunnerLocal = "local"

// Runners says where each script engine runs: RunnerLocal, which is the default, or the host:port
// of a runner service (`pneumatube runner`), usually in a container with no route out.
type Runners struct {
	// Deno runs TypeScript and JavaScript.
	Deno string `yaml:"deno"`
	// Python runs Python.
	Python string `yaml:"python"`
	// DenoSecret and PythonSecret select the shared secret source for each remote service.
	DenoSecret   *HeaderSource `yaml:"deno_secret"`
	PythonSecret *HeaderSource `yaml:"python_secret"`
	// RequireAtStart makes `serve` exit when a runner service does not answer at start, so a
	// supervisor sees the failure. False, the default, starts anyway: the engine's languages are
	// offered, an execute call fails as unavailable until the service answers, and the next call
	// after that runs.
	RequireAtStart bool `yaml:"require_at_start"`
}

// For returns where the engine runs.
func (r Runners) For(engine runner.Engine) string {
	if engine == runner.EnginePython {
		return r.Python
	}
	return r.Deno
}

func (r Runners) validate() []error {
	var problems []error
	for _, engine := range runner.AllEngines() {
		if err := validateRunnerValue(r.For(engine)); err != nil {
			problems = append(problems, fmt.Errorf("runners.%s: %w", engine, err))
		}
		if src := r.secretSource(engine); src != nil {
			key := runnerSecretKey(engine)
			switch {
			case r.For(engine) == RunnerLocal:
				problems = append(problems, fmt.Errorf("%s requires a remote runner", key))
			case (src.Env == "") == (src.File == ""):
				problems = append(problems, fmt.Errorf("%s needs exactly one of env and file", key))
			case src.Prefix != "":
				problems = append(problems, fmt.Errorf("%s does not use a prefix", key))
			}
		}
	}
	return problems
}

func runnerSecretKey(engine runner.Engine) string {
	return "runners." + string(engine) + "_secret"
}

func (r Runners) secretSource(engine runner.Engine) *HeaderSource {
	if engine == runner.EnginePython {
		return r.PythonSecret
	}
	return r.DenoSecret
}

// ResolveSecret loads the configured key for a remote engine. A zero value means no source.
func (r Runners) ResolveSecret(engine runner.Engine, lookup LookupEnv) (secret.Value, error) {
	return resolveRunnerKey(runnerSecretKey(engine), r.secretSource(engine), lookup)
}

// RunnerSecretEnv is the optional shared secret for runner, its probe, and run --runner.
const RunnerSecretEnv = "PNEUMATUBE_RUNNER_SECRET" //nolint:gosec // G101: environment variable name

// ResolveRunnerSecret loads the command's optional shared secret. An explicitly configured
// empty source is an error so a misconfigured service cannot start without authentication.
func ResolveRunnerSecret(lookup LookupEnv) (secret.Value, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	_, direct := lookup(RunnerSecretEnv)
	_, file := lookup(RunnerSecretEnv + FileSuffix)
	if !direct && !file {
		return secret.Value{}, nil
	}
	src := HeaderSource{Env: RunnerSecretEnv}
	return resolveRunnerKey("runner shared secret", &src, lookup)
}

func resolveRunnerKey(key string, src *HeaderSource, lookup LookupEnv) (secret.Value, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	value, present, err := resolveToken(key, src, lookup)
	if err != nil || !present || len(value.Reveal()) >= 32 {
		return value, err
	}
	source := src.File
	if source == "" {
		source = src.Env
		if file, _ := lookup(source + FileSuffix); file != "" {
			source += FileSuffix
		}
	}
	return secret.Value{}, fmt.Errorf("%s: %s must supply at least 32 bytes; generate a secret with head -c 32 /dev/urandom | base64", key, source)
}

// validateRunnerValue accepts "local" or host:port.
func validateRunnerValue(value string) error {
	if value == RunnerLocal {
		return nil
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" {
		return fmt.Errorf("%q must be %q or the host:port of a runner service, for example runner:7600", value, RunnerLocal)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q has no valid port", value)
	}
	return nil
}

// Samples keeps a recording and the source of some successful read-only scripts that `serve`
// ran, for `pneumatube audit --samples`. It is off unless Dir is set. The files hold script code,
// call arguments and call results, so the directory is for a machine the operator trusts with
// that data, and the server says so at start.
type Samples struct {
	// Dir is the directory the samples are written to. A relative path is read from the
	// directory that holds the configuration file. Empty means no samples.
	Dir string `yaml:"dir"`
	// Every samples the first eligible script and then one in this many.
	Every int `yaml:"every"`
	// Keep is how many samples stay; the oldest beyond it are removed.
	Keep int `yaml:"keep"`
}

// Defaults and limits of the samples settings. A sample can be as large as a recording, 8 MiB,
// so Keep bounds the disk the directory takes.
const (
	DefaultSamplesEvery = 20
	DefaultSamplesKeep  = 50
	MaxSamplesEvery     = 1_000_000
	MaxSamplesKeep      = 1000
)

// Enabled reports whether samples are kept.
func (s Samples) Enabled() bool { return s.Dir != "" }

func (s Samples) validate() []error {
	var problems []error
	if !s.Enabled() {
		if s.Every != 0 || s.Keep != 0 {
			problems = append(problems, errors.New("samples: every and keep need samples.dir"))
		}
		return problems
	}
	if s.Every < 1 || s.Every > MaxSamplesEvery {
		problems = append(problems, fmt.Errorf("samples.every must be between 1 and %d, got %d", MaxSamplesEvery, s.Every))
	}
	if s.Keep < 1 || s.Keep > MaxSamplesKeep {
		problems = append(problems, fmt.Errorf("samples.keep must be between 1 and %d, got %d", MaxSamplesKeep, s.Keep))
	}
	return problems
}

// Resilience configures connection-failure retries for calls classified as reads. These settings
// apply to every profile because the upstream connection is shared. The call and its retries share
// the call deadline, limits.call_timeout.
type Resilience struct {
	// ReadRetries limits connection-failure retries for a read. Zero disables them. The default
	// is DefaultReadRetries and the maximum is 5.
	ReadRetries Optional[int] `yaml:"read_retries"`
	// RetryBackoff is the pause before the first repeat; each later pause doubles. The default is
	// DefaultRetryBackoff; the most is 30s.
	RetryBackoff Optional[time.Duration] `yaml:"retry_backoff"`
	// DegradedWindow is how long a call that timed out or lost its connection keeps an upstream
	// degraded in the health record. The default is health.DefaultDegradedWindow; it may be from
	// 1s to 1h.
	DegradedWindow Optional[time.Duration] `yaml:"degraded_window"`
	// StatusOnErrors adds a compact status block to an error reply that failed for a reason outside
	// the script: a busy server, a shutdown, an upstream that did not answer. The default is true.
	StatusOnErrors Optional[bool] `yaml:"status_on_errors"`
	// UnknownToolRefreshInterval is the least time between two catalogue refreshes that a call to a
	// tool the upstream no longer has sets off. The default is DefaultUnknownToolRefreshInterval;
	// zero turns them off; the most is 1h.
	UnknownToolRefreshInterval Optional[time.Duration] `yaml:"unknown_tool_refresh_interval"`
	// RetryAfter is the wait an error tells a model to take before it retries a failure that a
	// pause cures: an upstream that could not be reached or did not answer in time, and the
	// server's own unavailable. The default is DefaultRetryAfter; zero leaves the wait out; the
	// most is 5m.
	RetryAfter Optional[time.Duration] `yaml:"retry_after"`
}

const (
	// maxRetryBackoffCeiling is the longest pause an operator may set before a repeat.
	maxRetryBackoffCeiling = 30 * time.Second
	// minDegradedWindow and maxDegradedWindow bound the degraded window. Below a second a failure
	// would lapse before anything could read it; above an hour a failure long gone would still
	// mark the upstream.
	minDegradedWindow = time.Second
	maxDegradedWindow = time.Hour
	// DefaultUnknownToolRefreshInterval is the least time between two refreshes that unknown tools
	// set off: short enough that a renamed tool is found within a script or two, long enough that
	// an upstream that answers "unknown tool" to everything is listed twice a minute at most.
	DefaultUnknownToolRefreshInterval = 30 * time.Second
	// maxUnknownToolRefreshInterval is the longest interval an operator may set.
	maxUnknownToolRefreshInterval = time.Hour
	// DefaultRetryAfter is the wait a model is told to take when an upstream is down or slow. A
	// connection that dropped or an upstream that restarted is mostly back within seconds, and
	// the default script wall time of 10s leaves room for one wait of this length and a call.
	DefaultRetryAfter = 5 * time.Second
)

func (r Resilience) validate() []error {
	var problems []error
	if r.ReadRetries.Set && (r.ReadRetries.Value < 0 || r.ReadRetries.Value > maxReadRetriesCeiling) {
		problems = append(problems, fmt.Errorf("resilience.read_retries must be between 0 and %d, got %d", maxReadRetriesCeiling, r.ReadRetries.Value))
	}
	if r.RetryBackoff.Set && (r.RetryBackoff.Value <= 0 || r.RetryBackoff.Value > maxRetryBackoffCeiling) {
		problems = append(problems, fmt.Errorf("resilience.retry_backoff must be longer than zero and at most %s, got %s", maxRetryBackoffCeiling, r.RetryBackoff.Value))
	}
	if w := r.DegradedWindow.Value; r.DegradedWindow.Set && (w < minDegradedWindow || w > maxDegradedWindow) {
		problems = append(problems, fmt.Errorf("resilience.degraded_window must be between %s and %s, got %s", minDegradedWindow, maxDegradedWindow, w))
	}
	if i := r.UnknownToolRefreshInterval.Value; r.UnknownToolRefreshInterval.Set && (i < 0 || i > maxUnknownToolRefreshInterval) {
		problems = append(problems, fmt.Errorf("resilience.unknown_tool_refresh_interval must be between 0 (off) and %s, got %s", maxUnknownToolRefreshInterval, i))
	}
	if w := r.RetryAfter.Value; r.RetryAfter.Set && (w < 0 || w > runner.MaxRetryAfter) {
		problems = append(problems, fmt.Errorf("resilience.retry_after must be between 0 (leave the wait out) and %s, got %s", runner.MaxRetryAfter, w))
	}
	return problems
}

// Log configures the server's log lines.
type Log struct {
	// Format is "json" or "text". Command-line --log-format overrides it.
	Format string `yaml:"format"`
	// DebugPayloads adds script code, call arguments and call results to the log lines. It is for
	// debugging on a machine the operator trusts with that data, and the server says so at start.
	DebugPayloads bool `yaml:"debug_payloads"`
}

// Policy chooses which functions a model sees and a script may call. Each entry is a glob over
// function names. Deny beats allow; a function that is not read-only stays hidden unless
// AllowWrites names it or Reads declares it a read. The rules are in package policy.
type Policy struct {
	Allow       []string `yaml:"allow"`
	Deny        []string `yaml:"deny"`
	AllowWrites []string `yaml:"allow_writes"`
	Reads       []string `yaml:"reads"`
}

// Filter returns the filter built from the policy section. It is never nil after Load.
func (c *Config) Filter() *policy.Filter { return c.filter }

// Upstream describes one MCP server.
type Upstream struct {
	// Name labels the upstream in logs and result ids: lower-case letters, digits, "_" and "-".
	Name string `yaml:"name"`
	// URL is the streamable HTTP endpoint.
	URL string `yaml:"url"`
	// Command is the absolute executable and literal arguments for a stdio connection.
	Command []string `yaml:"command"`
	// Headers maps a header name to where its value comes from.
	Headers map[string]HeaderSource `yaml:"headers"`
	// WatchChanges makes `serve` refresh its tool list as soon as the upstream announces a change,
	// over a second HTTP connection or the same stdio connection. False leaves the refresh
	// to server.refresh_interval.
	WatchChanges *bool `yaml:"watch_changes"`

	resolved []upstream.Header
	// lookup is the environment the headers were resolved against, kept for ReloadHeaders.
	lookup LookupEnv
}

// Watches reports whether `serve` listens for the upstream's tools-changed notification.
func (u Upstream) Watches() bool { return u.WatchChanges == nil || *u.WatchChanges }

// HeaderSource says where one header value comes from. Exactly one of Env and File is set.
type HeaderSource struct {
	// Env names an environment variable. If it is unset, "<Env>_FILE" may name a file instead.
	Env string `yaml:"env"`
	// File is the path of a file that holds the value.
	File string `yaml:"file"`
	// Prefix is literal, non-secret text put before the value, such as "Bearer ".
	Prefix string `yaml:"prefix"`
}

// ResolvedHeaders returns the headers with their values read, sorted by name.
func (u Upstream) ResolvedHeaders() []upstream.Header {
	return append([]upstream.Header(nil), u.resolved...)
}

// ReloadHeaders reads every header value again from its file or variable, so a token that was
// rewritten in its file is picked up without a restart. A value that cannot be read (a missing,
// empty or unreadable file) is an error that names the header and the file, and never the value.
// It returns nil, nil for an upstream with no headers.
func (u Upstream) ReloadHeaders() ([]upstream.Header, error) {
	if len(u.Headers) == 0 {
		return nil, nil
	}
	lookup := u.lookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	// u is a copy, so reading again leaves the loaded configuration as it was.
	if err := u.resolveHeaders(u.Name, lookup); err != nil {
		return nil, err
	}
	return u.ResolvedHeaders(), nil
}

// Limits bounds scripts and upstream traffic. Load fills every zero field with its default.
type Limits struct {
	WallTime         time.Duration `yaml:"wall_time"`
	CallTimeout      time.Duration `yaml:"call_timeout"`
	MaxCalls         int           `yaml:"max_calls"`
	MaxParallelCalls int           `yaml:"max_parallel_calls"`
	MaxCodeBytes     int           `yaml:"max_code_bytes"`
	MaxResultBytes   int           `yaml:"max_result_bytes"`
	MaxLogBytes      int           `yaml:"max_log_bytes"`
	MaxResponseBytes int           `yaml:"max_response_bytes"`
	ConnectTimeout   time.Duration `yaml:"connect_timeout"`
	// MaxConcurrentScripts is the most scripts `serve` runs at once.
	MaxConcurrentScripts int `yaml:"max_concurrent_scripts"`
	// QueueWait is how long a script that finds every slot taken waits for one before it is refused
	// as busy. Zero, which is a value and not a missing one, turns queueing off.
	QueueWait Optional[time.Duration] `yaml:"queue_wait"`
	// MaxQueuedScripts is how many scripts may wait for a slot at once; one more is refused as
	// busy. Zero turns queueing off, as a zero QueueWait does.
	MaxQueuedScripts Optional[int] `yaml:"max_queued_scripts"`
}

// Runner returns the limits the script runner enforces.
func (l Limits) Runner() runner.Limits {
	return runner.Limits{
		WallTime:         l.WallTime,
		CallTimeout:      l.CallTimeout,
		MaxCalls:         l.MaxCalls,
		MaxParallelCalls: l.MaxParallelCalls,
		MaxCodeBytes:     l.MaxCodeBytes,
		MaxResultBytes:   l.MaxResultBytes,
		MaxLogBytes:      l.MaxLogBytes,
	}
}

// LookupEnv reads one environment variable the way os.LookupEnv does.
type LookupEnv func(key string) (string, bool)

// Load reads the file at path, applies environment overrides, fills defaults and validates.
// A nil lookup reads the process environment. The error lists every problem found, each naming
// the value to fix.
func Load(path string, lookup LookupEnv) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	data, err := readLimited(path, maxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("reading the configuration file: %w", err)
	}
	cfg, err := parse(data)
	if err != nil {
		return nil, err
	}
	cfg.dir = filepath.Dir(path)
	if err := applyEnv(cfg, lookup); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if err := cfg.resolveUpstreamHeaders(lookup); err != nil {
		return nil, err
	}
	return cfg, nil
}

// parse decodes the YAML strictly, so a misspelled key is an error instead of a silent default.
func parse(data []byte) (*Config, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("the configuration file is empty")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("the configuration file is not valid: %w", err)
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.DefaultLanguage == "" {
		c.DefaultLanguage = DefaultLanguage
	}
	if c.Stubs == "" {
		c.Stubs = DefaultStubs
	}
	c.SearchRoutes = c.SearchRoutes.OrDefault(true)
	c.NextStepHints = c.NextStepHints.OrDefault(true)
	l := &c.Limits
	setDurationDefault(&l.WallTime, runner.DefaultWallTime)
	setDurationDefault(&l.CallTimeout, runner.DefaultCallTimeout)
	setDurationDefault(&l.ConnectTimeout, DefaultConnectTimeout)
	setIntDefault(&l.MaxCalls, runner.DefaultMaxCalls)
	setIntDefault(&l.MaxParallelCalls, runner.DefaultMaxParallelCalls)
	setIntDefault(&l.MaxCodeBytes, runner.DefaultMaxCodeBytes)
	setIntDefault(&l.MaxResultBytes, runner.DefaultMaxResultBytes)
	setIntDefault(&l.MaxLogBytes, runner.DefaultMaxLogBytes)
	setIntDefault(&l.MaxResponseBytes, DefaultMaxResponseBytes)
	setIntDefault(&l.MaxConcurrentScripts, DefaultMaxConcurrentScripts)
	l.QueueWait = l.QueueWait.OrDefault(DefaultQueueWait)
	l.MaxQueuedScripts = l.MaxQueuedScripts.OrDefault(DefaultMaxQueuedScripts)
	c.Resilience.ReadRetries = c.Resilience.ReadRetries.OrDefault(DefaultReadRetries)
	c.Resilience.RetryBackoff = c.Resilience.RetryBackoff.OrDefault(DefaultRetryBackoff)
	c.Resilience.DegradedWindow = c.Resilience.DegradedWindow.OrDefault(health.DefaultDegradedWindow)
	c.Resilience.StatusOnErrors = c.Resilience.StatusOnErrors.OrDefault(true)
	c.Resilience.UnknownToolRefreshInterval = c.Resilience.UnknownToolRefreshInterval.OrDefault(DefaultUnknownToolRefreshInterval)
	c.Resilience.RetryAfter = c.Resilience.RetryAfter.OrDefault(DefaultRetryAfter)
	c.Observability.FunctionLabels = c.Observability.FunctionLabels.OrDefault(true)
	c.Observability.FunctionLabelLimit = c.Observability.FunctionLabelLimit.OrDefault(observability.DefaultFunctionLabelLimit)
	c.Observability.BytesPerToken = c.Observability.BytesPerToken.OrDefault(value.DefaultBytesPerToken)
	if c.Runners.Deno == "" {
		c.Runners.Deno = RunnerLocal
	}
	if c.Runners.Python == "" {
		c.Runners.Python = RunnerLocal
	}
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	setDurationDefault(&c.Server.RefreshInterval, DefaultRefreshInterval)
	setDurationDefault(&c.Server.ShutdownGrace, DefaultShutdownGrace)
	if c.Log.Format == "" {
		c.Log.Format = DefaultLogFormat
	}
	if c.Samples.Enabled() {
		setIntDefault(&c.Samples.Every, DefaultSamplesEvery)
		setIntDefault(&c.Samples.Keep, DefaultSamplesKeep)
		if !filepath.IsAbs(c.Samples.Dir) {
			c.Samples.Dir = filepath.Join(c.dir, c.Samples.Dir)
		}
	}
}

func setDurationDefault(d *time.Duration, def time.Duration) {
	if *d == 0 {
		*d = def
	}
}

func setIntDefault(n *int, def int) {
	if *n == 0 {
		*n = def
	}
}

// validate checks every value and reports all problems together.
func (c *Config) validate() error {
	var problems []error
	add := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	problems = append(problems, c.validateUpstreams()...)
	if _, err := catalogue.ParseLanguage(string(c.DefaultLanguage)); err != nil {
		add("default_language: %v", err)
	}
	if _, err := catalogue.ParseStubFormat(string(c.Stubs)); err != nil {
		add("stubs: %v", err)
	}
	problems = append(problems, c.loadHints()...)
	problems = append(problems, checkLimitFields(c.Limits.fields("limits"), false)...)
	problems = append(problems, c.Limits.validateCeilings()...)
	problems = append(problems, c.Limits.validateQueue("limits")...)
	problems = append(problems, c.Server.validate()...)
	problems = append(problems, c.Observability.validate()...)
	problems = append(problems, c.Runners.validate()...)
	problems = append(problems, c.Samples.validate()...)
	problems = append(problems, c.Resilience.validate()...)
	if c.Log.Format != LogJSON && c.Log.Format != LogText {
		add("log.format %q must be %q or %q", c.Log.Format, LogJSON, LogText)
	}
	filter, err := policy.New(policy.Config{
		Allow: c.Policy.Allow, Deny: c.Policy.Deny, AllowWrites: c.Policy.AllowWrites, Reads: c.Policy.Reads,
		ExactAllowWrites: c.Upstreams != nil,
	})
	if err != nil {
		problems = append(problems, err)
	}
	c.filter = filter
	problems = append(problems, c.resolveProfiles()...)
	return errors.Join(problems...)
}

// loadHints reads and checks the hints file, when there is one, so that an unreadable or malformed
// file fails at load and not on the first describe.
func (c *Config) loadHints() []error {
	if c.HintsFile == "" {
		return nil
	}
	hints, path, err := c.readHints("hints_file", c.HintsFile)
	c.hintsPath, c.hintsFound = path, hints
	if err != nil {
		return []error{err}
	}
	return nil
}

// readHints reads and parses one hints file. key names the setting in an error. A relative file is
// read from the directory of the configuration file.
func (c *Config) readHints(key, file string) (*catalogue.Hints, string, error) {
	path := file
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.dir, path)
	}
	data, err := readLimited(path, catalogue.MaxHintsBytes)
	if err != nil {
		return nil, path, fmt.Errorf("%s: %w", key, err)
	}
	hints, err := catalogue.ParseHints(data)
	if err != nil {
		return nil, path, fmt.Errorf("%s %s: %w", key, path, err)
	}
	return hints, path, nil
}

func validateURL(key, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s.url is required (or set %sUPSTREAM_URL)", key, EnvPrefix)
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return fmt.Errorf("%s.url is not a valid URL", key)
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("%s.url must start with http:// or https://", key)
	case u.Host == "":
		return fmt.Errorf("%s.url has no host", key)
	case u.User != nil:
		return fmt.Errorf("%s.url must not carry a user name or password (configure %s.headers)", key, key)
	}
	return nil
}

// limitField is one limit with the key it has in the file.
type limitField struct {
	key      string
	value    int64
	duration bool
}

// fields lists every limit under the given key prefix.
func (l Limits) fields(prefix string) []limitField {
	key := func(name string) string { return prefix + "." + name }
	return []limitField{
		{key("wall_time"), int64(l.WallTime), true}, {key("call_timeout"), int64(l.CallTimeout), true},
		{key("connect_timeout"), int64(l.ConnectTimeout), true},
		{key("max_calls"), int64(l.MaxCalls), false}, {key("max_parallel_calls"), int64(l.MaxParallelCalls), false},
		{key("max_code_bytes"), int64(l.MaxCodeBytes), false},
		{key("max_result_bytes"), int64(l.MaxResultBytes), false}, {key("max_log_bytes"), int64(l.MaxLogBytes), false},
		{key("max_response_bytes"), int64(l.MaxResponseBytes), false},
		{key("max_concurrent_scripts"), int64(l.MaxConcurrentScripts), false},
	}
}

// checkLimitFields reports each limit that is not positive. With zeroUnset a zero is not a
// problem, because it means the setting was left out; only a negative value is.
func checkLimitFields(fields []limitField, zeroUnset bool) []error {
	var problems []error
	for _, f := range fields {
		if f.value > 0 || (zeroUnset && f.value == 0) {
			continue
		}
		if f.duration {
			problems = append(problems, fmt.Errorf("%s must be longer than zero", f.key))
		} else {
			problems = append(problems, fmt.Errorf("%s must be greater than zero", f.key))
		}
	}
	return problems
}

// validateCeilings checks the limits that have a fixed maximum.
func (l Limits) validateCeilings() []error {
	var problems []error
	if l.MaxResponseBytes > maxResponseBytesCeiling {
		problems = append(problems, fmt.Errorf("limits.max_response_bytes must not exceed %d", maxResponseBytesCeiling))
	}
	if l.MaxParallelCalls > maxParallelCallsCeiling {
		problems = append(problems, fmt.Errorf("limits.max_parallel_calls must not exceed %d", maxParallelCallsCeiling))
	}
	return append(problems, l.outputCeilings("limits")...)
}

// validateQueue checks the queue settings that are set, each against its bounds. A zero is valid for
// both: it turns queueing off. An unset value is not checked, so a profile that leaves a setting
// out inherits one that was.
func (l Limits) validateQueue(prefix string) []error {
	var problems []error
	if l.QueueWait.Set && (l.QueueWait.Value < 0 || l.QueueWait.Value > maxQueueWaitCeiling) {
		problems = append(problems, fmt.Errorf("%s.queue_wait must be between 0 and %s, got %s", prefix, maxQueueWaitCeiling, l.QueueWait.Value))
	}
	if l.MaxQueuedScripts.Set && (l.MaxQueuedScripts.Value < 0 || l.MaxQueuedScripts.Value > maxQueuedScriptsCeiling) {
		problems = append(problems, fmt.Errorf("%s.max_queued_scripts must be between 0 and %d, got %d", prefix, maxQueuedScriptsCeiling, l.MaxQueuedScripts.Value))
	}
	return problems
}

// outputCeilings checks the two limits the runner's line bound is sized from. A zero means
// the setting was left out.
func (l Limits) outputCeilings(prefix string) []error {
	var problems []error
	for _, f := range []struct {
		key   string
		value int
	}{{"max_result_bytes", l.MaxResultBytes}, {"max_log_bytes", l.MaxLogBytes}} {
		if f.value > runner.MaxOutputLimitBytes {
			problems = append(problems, fmt.Errorf("%s.%s must not exceed %d", prefix, f.key, runner.MaxOutputLimitBytes))
		}
	}
	return problems
}

func (s Server) validate() []error {
	var problems []error
	if err := ValidateListen(s.Listen); err != nil {
		problems = append(problems, fmt.Errorf("server.listen: %w", err))
	}
	if s.RefreshInterval < minRefreshInterval {
		problems = append(problems, fmt.Errorf("server.refresh_interval must be at least %s", minRefreshInterval))
	}
	if s.ShutdownGrace <= 0 {
		problems = append(problems, errors.New("server.shutdown_grace must be longer than zero"))
	}
	if s.HandlePeers != "" {
		if host, port, err := net.SplitHostPort(s.HandlePeers); err != nil || host == "" || port == "" {
			problems = append(problems, fmt.Errorf("server.handle_peers must be host:port, got %q", s.HandlePeers))
		}
	}
	return append(problems, validateToken("server.token", s.Token)...)
}

// Observability configures the optional metrics listener and OTLP HTTP destination.
type Observability struct {
	// MetricsListen is where /metrics and the health endpoints are served. It must be a numeric
	// loopback address unless MetricsAllowRemote is set.
	MetricsListen string `yaml:"metrics_listen"`
	// MetricsAllowRemote lets MetricsListen be any address, for a probe or a scrape that comes
	// from outside the host. The listener needs no credential, so the operator limits who can
	// reach it.
	MetricsAllowRemote bool   `yaml:"metrics_allow_remote"`
	TraceEndpoint      string `yaml:"trace_endpoint"`

	// FunctionLabels adds the name of the function to pneumatube_function_calls_total. The
	// default is true; false counts calls by outcome alone.
	FunctionLabels Optional[bool] `yaml:"function_labels"`
	// FunctionLabelLimit is how many distinct function names get a series of their own, from 1 to
	// observability.MaxFunctionLabelLimit; calls to any further name count as function="other".
	// The default is observability.DefaultFunctionLabelLimit.
	FunctionLabelLimit Optional[int] `yaml:"function_label_limit"`
	// BytesPerToken is the ratio the token estimates of the value metrics divide by, and a
	// dashboard reads back. It must be finite and positive. The default is
	// value.DefaultBytesPerToken.
	BytesPerToken Optional[float64] `yaml:"bytes_per_token"`
	// InputPricePerMillionTokens and OutputPricePerMillionTokens are the prices of a million input
	// and output tokens, in the operator's currency, for the dashboard's cost panels. Unset by
	// default: no price is exported.
	InputPricePerMillionTokens  Optional[float64] `yaml:"input_price_per_million_tokens"`
	OutputPricePerMillionTokens Optional[float64] `yaml:"output_price_per_million_tokens"`
}

// Usage returns the settings of the usage and value metrics.
func (o Observability) Usage() observability.UsageConfig {
	usage := observability.UsageConfig{
		DisableFunctionLabels: !o.FunctionLabels.Or(Set(true)).Value,
		FunctionLabelLimit:    o.FunctionLabelLimit.Value,
		BytesPerToken:         o.BytesPerToken.Value,
	}
	if o.InputPricePerMillionTokens.Set {
		price := o.InputPricePerMillionTokens.Value
		usage.InputPrice = &price
	}
	if o.OutputPricePerMillionTokens.Set {
		price := o.OutputPricePerMillionTokens.Value
		usage.OutputPrice = &price
	}
	return usage
}

func (o Observability) validate() []error {
	var problems []error
	if o.MetricsListen == "" && o.MetricsAllowRemote {
		problems = append(problems, errors.New("observability.metrics_allow_remote needs observability.metrics_listen: it only widens where that listener may be, and none is set"))
	}
	if o.MetricsListen != "" {
		if err := ValidateListen(o.MetricsListen); err != nil {
			problems = append(problems, fmt.Errorf("observability.metrics_listen: %w", err))
		} else if !o.MetricsAllowRemote {
			host, _, _ := net.SplitHostPort(o.MetricsListen)
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				problems = append(problems, errors.New("observability.metrics_listen requires a numeric loopback address"))
			}
		}
	}
	if err := observability.ValidateTraceEndpoint(o.TraceEndpoint); err != nil {
		problems = append(problems, fmt.Errorf("observability.trace_endpoint: %w", err))
	}
	return append(problems, o.validateUsage()...)
}

// validateUsage checks the settings of the usage and value metrics.
func (o Observability) validateUsage() []error {
	var problems []error
	if o.FunctionLabelLimit.Set && (o.FunctionLabelLimit.Value < 1 || o.FunctionLabelLimit.Value > observability.MaxFunctionLabelLimit) {
		problems = append(problems, fmt.Errorf("observability.function_label_limit must be between 1 and %d, got %d", observability.MaxFunctionLabelLimit, o.FunctionLabelLimit.Value))
	}
	if r := o.BytesPerToken.Value; o.BytesPerToken.Set && (r <= 0 || math.IsNaN(r) || math.IsInf(r, 0)) {
		problems = append(problems, fmt.Errorf("observability.bytes_per_token must be finite and greater than zero, got %g", r))
	}
	for _, price := range []struct {
		key   string
		value Optional[float64]
	}{
		{"observability.input_price_per_million_tokens", o.InputPricePerMillionTokens},
		{"observability.output_price_per_million_tokens", o.OutputPricePerMillionTokens},
	} {
		if p := price.value.Value; price.value.Set && (p < 0 || math.IsNaN(p) || math.IsInf(p, 0)) {
			problems = append(problems, fmt.Errorf("%s must be finite and not negative, got %g", price.key, p))
		}
	}
	return problems
}

// validateToken checks the source of an inbound bearer token. key names it in an error.
func validateToken(key string, t *HeaderSource) []error {
	switch {
	case t == nil:
		return nil
	case (t.Env == "") == (t.File == ""):
		return []error{fmt.Errorf("%s needs exactly one of env and file", key)}
	case t.Prefix != "":
		return []error{fmt.Errorf("%s.prefix is not used: the client sends \"Authorization: Bearer <token>\"", key)}
	}
	return nil
}

// ValidateListen checks that addr is host:port with a port from 0 to 65535. An empty host means
// every interface.
func ValidateListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port, for example 127.0.0.1:8787", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%q has no valid port", addr)
	}
	return nil
}

// IsLoopbackListen reports whether addr (host:port) accepts connections from this machine only.
// An empty or wildcard host, and any host name other than "localhost", count as not loopback.
func IsLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ResolveToken reads the inbound bearer token. It returns false when none is configured. It is
// separate from Load so that commands that do not serve need not have the token available. A nil
// lookup reads the process environment.
func (c *Config) ResolveToken(lookup LookupEnv) (secret.Value, bool, error) {
	return resolveToken("server.token", c.Server.Token, lookup)
}

// resolveToken reads one inbound token source. key names it in an error.
func resolveToken(key string, src *HeaderSource, lookup LookupEnv) (secret.Value, bool, error) {
	if src == nil {
		return secret.Value{}, false, nil
	}
	if lookup == nil {
		lookup = os.LookupEnv
	}
	text, err := src.read(lookup)
	if err == nil && hasControlChars(text) {
		err = errors.New("the value contains control characters")
	}
	if err != nil {
		return secret.Value{}, false, fmt.Errorf("%s: %w", key, err)
	}
	return secret.New(text), true, nil
}

func (u Upstream) validateHeaders(prefix string) []error {
	var problems []error
	for _, name := range sortedKeys(u.Headers) {
		key := prefix + ".headers." + name
		src := u.Headers[name]
		switch {
		case !headerNamePattern.MatchString(name):
			problems = append(problems, fmt.Errorf("%s is not a valid header name", key))
		case ownedHeaders[strings.ToLower(name)]:
			problems = append(problems, fmt.Errorf("%s is set by the MCP transport and cannot be configured", key))
		case (src.Env == "") == (src.File == ""):
			problems = append(problems, fmt.Errorf("%s needs exactly one of env and file", key))
		case hasControlChars(src.Prefix):
			problems = append(problems, fmt.Errorf("%s.prefix must not contain control characters", key))
		}
	}
	return problems
}

// resolveHeaders reads each header value from its environment variable or file.
func (u *Upstream) resolveHeaders(prefix string, lookup LookupEnv) error {
	var problems []error
	resolved := make([]upstream.Header, 0, len(u.Headers))
	for _, name := range sortedKeys(u.Headers) {
		src := u.Headers[name]
		value, err := src.read(lookup)
		if err == nil && hasControlChars(value) {
			err = errors.New("the value contains control characters")
		}
		if err == nil && len(value)+len(src.Prefix) > maxHeaderValueBytes {
			err = fmt.Errorf("the value is longer than %d bytes", maxHeaderValueBytes)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s.headers.%s: %w", prefix, name, err))
			continue
		}
		resolved = append(resolved, upstream.Header{Name: name, Value: secret.New(src.Prefix + value)})
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}
	u.resolved, u.lookup = resolved, lookup
	return nil
}

// read returns the secret text. Errors name the variable or file, never the value.
func (s HeaderSource) read(lookup LookupEnv) (string, error) {
	if s.File != "" {
		return readSecretFile(s.File)
	}
	value, err := lookupWithFile(s.Env, lookup)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", fmt.Errorf("environment variable %s is not set; set it, or set %s%s to a file path", s.Env, s.Env, FileSuffix)
	}
	return value, nil
}

// lookupWithFile resolves key, falling back to the key_FILE convention. Setting both is an
// error because the two could disagree.
func lookupWithFile(key string, lookup LookupEnv) (string, error) {
	direct, hasDirect := lookup(key)
	path, hasFile := lookup(key + FileSuffix)
	switch {
	case hasDirect && direct != "" && hasFile && path != "":
		return "", fmt.Errorf("set only one of %s and %s%s", key, key, FileSuffix)
	case hasFile && path != "":
		return readSecretFile(path)
	case hasDirect:
		return strings.TrimSpace(direct), nil
	}
	return "", nil
}

func readSecretFile(path string) (string, error) {
	data, err := readLimited(path, maxSecretFileBytes)
	if err != nil {
		return "", fmt.Errorf("reading the secret file: %w", err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", fmt.Errorf("the secret file %s is empty", path)
	}
	return text, nil
}

// readLimited reads a whole file and fails when it is larger than maxBytes.
func readLimited(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if cerr := f.Close(); readErr == nil {
		readErr = cerr
	}
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxBytes)
	}
	return data, nil
}

// envOverride maps one environment variable suffix to the setting it overrides.
type envOverride struct {
	suffix string
	apply  func(c *Config, value string) error
}

func stringSetting(field func(*Config) *string) func(*Config, string) error {
	return func(c *Config, v string) error { *field(c) = v; return nil }
}

func durationSetting(field func(*Config) *time.Duration) func(*Config, string) error {
	return func(c *Config, v string) error {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("%q is not a duration such as 10s", v)
		}
		*field(c) = d
		return nil
	}
}

func boolSetting(field func(*Config) *bool) func(*Config, string) error {
	return func(c *Config, v string) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%q is not true or false", v)
		}
		*field(c) = b
		return nil
	}
}

func intSetting(field func(*Config) *int) func(*Config, string) error {
	return func(c *Config, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("%q is not a whole number", v)
		}
		*field(c) = n
		return nil
	}
}

func optionalDurationSetting(field func(*Config) *Optional[time.Duration]) func(*Config, string) error {
	return func(c *Config, v string) error {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("%q is not a duration such as 2s", v)
		}
		*field(c) = Set(d)
		return nil
	}
}

func optionalBoolSetting(field func(*Config) *Optional[bool]) func(*Config, string) error {
	return func(c *Config, v string) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%q is not true or false", v)
		}
		*field(c) = Set(b)
		return nil
	}
}

func optionalFloatSetting(field func(*Config) *Optional[float64]) func(*Config, string) error {
	return func(c *Config, v string) error {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("%q is not a number", v)
		}
		*field(c) = Set(n)
		return nil
	}
}

func optionalIntSetting(field func(*Config) *Optional[int]) func(*Config, string) error {
	return func(c *Config, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("%q is not a whole number", v)
		}
		*field(c) = Set(n)
		return nil
	}
}

var envOverrides = []envOverride{
	{"UPSTREAM_NAME", stringSetting(func(c *Config) *string { return &c.Upstream.Name })},
	{"UPSTREAM_URL", stringSetting(func(c *Config) *string { return &c.Upstream.URL })},
	{"UPSTREAM_WATCH_CHANGES", func(c *Config, v string) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%q is not true or false", v)
		}
		c.Upstream.WatchChanges = &b
		return nil
	}},
	{"RUNNERS_DENO", stringSetting(func(c *Config) *string { return &c.Runners.Deno })},
	{"RUNNERS_PYTHON", stringSetting(func(c *Config) *string { return &c.Runners.Python })},
	{"RUNNERS_REQUIRE_AT_START", boolSetting(func(c *Config) *bool { return &c.Runners.RequireAtStart })},
	{"DEFAULT_LANGUAGE", func(c *Config, v string) error { c.DefaultLanguage = catalogue.Language(v); return nil }},
	{"SEARCH_ROUTES", optionalBoolSetting(func(c *Config) *Optional[bool] { return &c.SearchRoutes })},
	{"NEXT_STEP_HINTS", optionalBoolSetting(func(c *Config) *Optional[bool] { return &c.NextStepHints })},
	{"STUBS", func(c *Config, v string) error { c.Stubs = catalogue.StubFormat(v); return nil }},
	{"LIMITS_WALL_TIME", durationSetting(func(c *Config) *time.Duration { return &c.Limits.WallTime })},
	{"LIMITS_CALL_TIMEOUT", durationSetting(func(c *Config) *time.Duration { return &c.Limits.CallTimeout })},
	{"LIMITS_CONNECT_TIMEOUT", durationSetting(func(c *Config) *time.Duration { return &c.Limits.ConnectTimeout })},
	{"LIMITS_MAX_CALLS", intSetting(func(c *Config) *int { return &c.Limits.MaxCalls })},
	{"LIMITS_MAX_PARALLEL_CALLS", intSetting(func(c *Config) *int { return &c.Limits.MaxParallelCalls })},
	{"LIMITS_MAX_CODE_BYTES", intSetting(func(c *Config) *int { return &c.Limits.MaxCodeBytes })},
	{"LIMITS_MAX_RESULT_BYTES", intSetting(func(c *Config) *int { return &c.Limits.MaxResultBytes })},
	{"LIMITS_MAX_LOG_BYTES", intSetting(func(c *Config) *int { return &c.Limits.MaxLogBytes })},
	{"LIMITS_MAX_RESPONSE_BYTES", intSetting(func(c *Config) *int { return &c.Limits.MaxResponseBytes })},
	{"LIMITS_MAX_CONCURRENT_SCRIPTS", intSetting(func(c *Config) *int { return &c.Limits.MaxConcurrentScripts })},
	{"LIMITS_QUEUE_WAIT", optionalDurationSetting(func(c *Config) *Optional[time.Duration] { return &c.Limits.QueueWait })},
	{"LIMITS_MAX_QUEUED_SCRIPTS", optionalIntSetting(func(c *Config) *Optional[int] { return &c.Limits.MaxQueuedScripts })},
	{"SERVER_LISTEN", stringSetting(func(c *Config) *string { return &c.Server.Listen })},
	{"SERVER_REFRESH_INTERVAL", durationSetting(func(c *Config) *time.Duration { return &c.Server.RefreshInterval })},
	{"SERVER_STATUS_TOOL", boolSetting(func(c *Config) *bool { return &c.Server.StatusTool })},
	{"SERVER_SHUTDOWN_GRACE", durationSetting(func(c *Config) *time.Duration { return &c.Server.ShutdownGrace })},
	{"OBSERVABILITY_METRICS_ALLOW_REMOTE", boolSetting(func(c *Config) *bool { return &c.Observability.MetricsAllowRemote })},
	{"OBSERVABILITY_FUNCTION_LABELS", optionalBoolSetting(func(c *Config) *Optional[bool] { return &c.Observability.FunctionLabels })},
	{"OBSERVABILITY_FUNCTION_LABEL_LIMIT", optionalIntSetting(func(c *Config) *Optional[int] { return &c.Observability.FunctionLabelLimit })},
	{"OBSERVABILITY_BYTES_PER_TOKEN", optionalFloatSetting(func(c *Config) *Optional[float64] { return &c.Observability.BytesPerToken })},
	{"OBSERVABILITY_INPUT_PRICE_PER_MILLION_TOKENS", optionalFloatSetting(func(c *Config) *Optional[float64] { return &c.Observability.InputPricePerMillionTokens })},
	{"OBSERVABILITY_OUTPUT_PRICE_PER_MILLION_TOKENS", optionalFloatSetting(func(c *Config) *Optional[float64] { return &c.Observability.OutputPricePerMillionTokens })},
	{"LOG_FORMAT", stringSetting(func(c *Config) *string { return &c.Log.Format })},
	{"LOG_DEBUG_PAYLOADS", boolSetting(func(c *Config) *bool { return &c.Log.DebugPayloads })},
	{"RESILIENCE_READ_RETRIES", optionalIntSetting(func(c *Config) *Optional[int] { return &c.Resilience.ReadRetries })},
	{"RESILIENCE_RETRY_BACKOFF", optionalDurationSetting(func(c *Config) *Optional[time.Duration] { return &c.Resilience.RetryBackoff })},
	{"RESILIENCE_DEGRADED_WINDOW", optionalDurationSetting(func(c *Config) *Optional[time.Duration] { return &c.Resilience.DegradedWindow })},
	{"RESILIENCE_STATUS_ON_ERRORS", optionalBoolSetting(func(c *Config) *Optional[bool] { return &c.Resilience.StatusOnErrors })},
	{"RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL", optionalDurationSetting(func(c *Config) *Optional[time.Duration] { return &c.Resilience.UnknownToolRefreshInterval })},
	{"RESILIENCE_RETRY_AFTER", optionalDurationSetting(func(c *Config) *Optional[time.Duration] { return &c.Resilience.RetryAfter })},
	{"SAMPLES_DIR", stringSetting(func(c *Config) *string { return &c.Samples.Dir })},
	{"SAMPLES_EVERY", intSetting(func(c *Config) *int { return &c.Samples.Every })},
	{"SAMPLES_KEEP", intSetting(func(c *Config) *int { return &c.Samples.Keep })},
}

// applyEnv lets PNEUMATUBE_* variables (or their _FILE variants) override the file.
func applyEnv(c *Config, lookup LookupEnv) error {
	var problems []error
	for _, o := range envOverrides {
		key := EnvPrefix + o.suffix
		value, err := lookupWithFile(key, lookup)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", key, err))
			continue
		}
		if value == "" {
			continue
		}
		if err := o.apply(c, value); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", key, err))
		}
	}
	return errors.Join(problems...)
}

func hasControlChars(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
