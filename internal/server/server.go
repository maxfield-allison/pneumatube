// Package server is Pneumatube's MCP server. It offers a model three tools, search, describe and
// execute, in place of the upstream's whole tool list. Profiles may explicitly opt in to
// bounded direct tool exposure.
//
// Every tool works from one catalogue view: the upstream's functions after the policy has hidden
// some. The view is replaced as a whole when the tool list is refreshed, so a call never sees half
// of an update. A server may offer several profiles, each a view of the same upstream with its own
// policy, defaults and endpoint; they share the upstream connection, the tool list, the pool of
// script slots and the shutdown. Nothing the server logs or returns to a model comes from the tool results a script
// handles, other than what the script itself returns. Explicit direct tools return the
// bounded upstream value directly.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/resulthandle"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// Executor runs one script. *runner.Supervisor is the production implementation.
type Executor interface {
	Execute(ctx context.Context, req runner.Request) (runner.Result, error)
}

// DefaultProfile names the profile that Options describes, unless Options.Name says otherwise.
const DefaultProfile = "default"

// Profile is a named view of the upstream, served beside the one Options describes. It holds the
// settings that differ between views; everything else is shared and comes from Options.
type Profile struct {
	// DirectTools explicitly exposes exact visible functions beside the three core tools.
	DirectTools []string
	// ScriptTools lists saved scripts exposed under their own name.
	ScriptTools []string
	// HideCoreTools omits search, describe and execute.
	HideCoreTools bool
	// Name labels the profile in logs and gives its endpoint path. It must be unique.
	Name string
	// DefaultLanguage is used when a call to this profile names no language. It must be one of
	// Options.Languages.
	DefaultLanguage catalogue.Language
	// Filter decides which functions this profile shows.
	Filter *policy.Filter
	// Hints are the operator's notes on what functions return. Nil means none.
	Hints *catalogue.Hints
	// Stubs is how much of a function describe writes when a call names no format.
	Stubs catalogue.StubFormat
	// DisableSearchRoutes omits connecting functions from search.
	DisableSearchRoutes bool
	// DisableNextStepHints omits lookup suggestions from successful execute replies.
	DisableNextStepHints bool
	// Limits bounds each script of this profile; a zero field takes the runner's default.
	Limits runner.Limits
	// MaxConcurrent, when it is greater than zero and less than Options.MaxConcurrent, caps the
	// scripts of this profile that run at once. They still take their slots from the one pool.
	MaxConcurrent int
	// QueueWait is how long an execute call of this profile waits for a free slot before it is
	// answered busy. Zero means it does not wait.
	QueueWait time.Duration
	// MaxQueued is how many execute calls of this profile may wait for a slot at once; one more is
	// answered busy. Zero means none may.
	MaxQueued int
	// Token, when not empty, is the bearer token this profile's endpoint requires.
	Token secret.Value
	// Scripts are the reviewed scripts explicitly enabled in this profile.
	Scripts []scriptlibrary.Entry
	// Upstreams is the named subset this profile may use. Nil uses all configured sources.
	Upstreams []string
	// ResultHandles enables private storage and the in-script read function.
	ResultHandles bool
}

// Options configures a Server. The fields from DefaultLanguage to Token, and Name, describe the
// first profile; Profiles adds more.
type Options struct {
	// DirectTools opts the first profile into exact direct functions.
	DirectTools []string
	// ScriptTools lists saved scripts exposed under their own name.
	ScriptTools []string
	// HideCoreTools omits search, describe and execute.
	HideCoreTools bool
	// Version is reported to MCP clients.
	Version string
	// Name labels the profile these options describe. Empty means DefaultProfile.
	Name string
	// UpstreamName labels the upstream in function origins and logs.
	UpstreamName string
	// Languages are the script languages that can run, in the order they are listed to a model. A
	// language that is not here is offered by none of the three tools, and a request for it gets
	// an error that names what does run. It must not be empty.
	Languages []catalogue.Language
	// DefaultLanguage is used when a call names no language. It must be one of Languages.
	DefaultLanguage catalogue.Language
	// Filter decides which functions are visible.
	Filter *policy.Filter
	// Hints are the operator's notes on what functions return. Nil means none.
	Hints *catalogue.Hints
	// Stubs is how much of a function describe writes when a call names no format. The zero value
	// means catalogue.FormatFull.
	Stubs catalogue.StubFormat
	// DisableSearchRoutes omits connecting functions from search.
	DisableSearchRoutes bool
	// DisableNextStepHints omits lookup suggestions from successful execute replies.
	DisableNextStepHints bool
	// Limits bounds each script; a zero field takes the runner's default.
	Limits runner.Limits
	// MaxConcurrent is the most scripts that run at once, across every profile. One more waits in
	// the queue when QueueWait and MaxQueued allow it, and is refused as busy when not.
	MaxConcurrent int
	// QueueWait is how long an execute call of the first profile waits for a free slot before it
	// is answered busy. Zero means it does not wait.
	QueueWait time.Duration
	// MaxQueued is how many execute calls of the first profile may wait for a slot at once.
	MaxQueued int
	// Caller makes the upstream tool calls a script asks for.
	Caller dispatch.Caller
	// Executor runs the scripts.
	Executor Executor
	// Logger receives one line per script and one per nested call. Nil discards them.
	Logger *slog.Logger
	// DebugPayloads adds code, arguments and results to the log lines.
	DebugPayloads bool
	// Samples, when set, keeps a recording of some successful read-only scripts for auditing.
	Samples *Samples
	// Observer collects bounded telemetry when configured.
	Observer *observability.Observer
	// Health is the record the upstream clients report into. The server reads it for its status;
	// nil leaves the status without upstreams.
	Health *health.Record
	// Lister reads the upstream's tool list. With UnknownToolRefreshInterval it lets a call that the
	// upstream answers with "unknown tool" refresh the catalogue at once. Nil turns that off.
	Lister ToolLister
	// UnknownToolRefreshInterval is the least time between two refreshes that unknown tools set
	// off. Zero turns them off.
	UnknownToolRefreshInterval time.Duration
	// RetryAfter is the wait an error carries as retry_after_ms when its cause is an upstream
	// that was unreachable or did not answer in time, or the server's own unavailable, and a
	// scripted call's error carries it too. Zero leaves the wait, and the hint that names it, out.
	RetryAfter time.Duration
	// StatusTool offers a fourth tool, status, that reports the health of the upstreams and the
	// script slots. It is off by default to save tokens for clients that send the full tool list.
	StatusTool bool
	// Instructions, when not nil, replaces the text sent to a connecting client; see
	// ProfileInstructions. Nil sends DefaultInstructions.
	Instructions *string
	// StatusOnErrors adds a compact status block to an error reply whose cause lies outside the
	// script. See ErrorStatus.
	StatusOnErrors bool
	// Token, when not empty, is the bearer token the HTTP endpoint requires.
	Token secret.Value
	// Scripts are the reviewed scripts explicitly enabled in the first profile.
	Scripts []scriptlibrary.Entry
	// Upstreams is the named subset the first profile may use.
	Upstreams []string
	// ResultHandles enables result handles in the first profile.
	ResultHandles bool
	// HandlePeers is a host:port that resolves to every copy of this server. A handle this copy
	// does not hold is then looked for on the others. Empty means this copy alone.
	HandlePeers string
	// Profiles are further named views of the configured upstreams. Each is served at
	// ProfilePath(name), and only the first profile is served over stdio.
	Profiles []Profile
	// ChangeDebounce is how long RunRefresh waits after a tools-changed signal before it lists the
	// tools. Zero means 500 ms.
	ChangeDebounce time.Duration
}

// view is the catalogue as the model sees it, with the full one beside it for reporting.
type view struct {
	full    *catalogue.Catalogue
	visible *catalogue.Catalogue
	// discovery adds the available saved scripts to the separately dispatched upstream functions.
	discovery *catalogue.Catalogue
	scripts   map[string]scriptlibrary.Available
	// handleRead says whether ad hoc scripts may read private handles.
	handleRead bool
	// scriptTools is the available subset offered on tools/list.
	scriptTools map[string]bool
	// verdicts say why each saved script is available or not, in manifest order.
	verdicts []scriptlibrary.Verdict
	report   policy.Report
	// unmatchedHints lists the hint keys that match no function of the full catalogue.
	unmatchedHints []string
}

// Server is the MCP server. Its methods are safe for concurrent use.
type Server struct {
	// catalogueMu serializes catalogue publication and SDK tool definitions across profiles.
	catalogueMu sync.Mutex
	// omissionCounts describes the last successful read and is guarded by catalogueMu.
	omissionCounts map[string]int
	opts           Options
	logger         *slog.Logger
	handles        *resulthandle.Store
	// peers is nil unless Options.HandlePeers is set and result handles are on.
	peers *handlePeers
	// sampler is nil unless Options.Samples is set.
	sampler *sampler
	// profiles holds the profile Options describes first, then Options.Profiles in order.
	profiles []*profile
	byName   map[string]*profile

	// admit hands out the script slots, one pool for every profile, and queues scripts for them.
	admit *admission

	// unknown coalesces and rate-limits the refreshes that a call to an unknown tool sets off.
	unknown unknownToolRefresh
	// now is the clock the rate limit reads.
	now func() time.Time

	// killCtx ends every running script when Kill cancels it.
	killCtx context.Context
	kill    context.CancelFunc

	// mu guards draining and the moment a script joins inFlight, so that Drain never waits on a
	// group that is still being added to.
	mu       sync.Mutex
	draining bool
	inFlight sync.WaitGroup
}

// New builds a Server over the upstream's current tools.
func New(opts Options, tools []upstream.Tool) (*Server, error) {
	if err := validate(opts); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{opts: opts, logger: logger, admit: newAdmission(opts.MaxConcurrent), byName: map[string]*profile{}, now: time.Now}
	profiles := opts.allProfiles()
	for _, cfg := range profiles {
		if cfg.ResultHandles {
			store, err := newResultHandleStore()
			if err != nil {
				return nil, fmt.Errorf("server: enabling result handles: %w", err)
			}
			s.handles = store
			if opts.HandlePeers != "" {
				s.peers = newHandlePeers(opts.HandlePeers, logger, opts.Observer)
			}
			break
		}
	}
	s.killCtx, s.kill = context.WithCancel(context.Background())
	for _, cfg := range profiles {
		p := s.newProfile(cfg)
		s.profiles = append(s.profiles, p)
		s.byName[cfg.Name] = p
	}
	if opts.Samples != nil {
		sampler, err := newSampler(*opts.Samples, logger)
		if err != nil {
			return nil, err
		}
		s.sampler = sampler
		logger.Warn("samples are on: script code, call arguments and call results of sampled read-only scripts are written to the samples directory")
	}
	if opts.DebugPayloads {
		logger.Warn("debug_payloads is on: script code, call arguments and call results will appear in the logs")
	}
	s.SetTools(tools)
	if opts.Observer != nil {
		opts.Observer.SetHealthSource(s.Snapshot)
	}
	return s, nil
}

// allProfiles returns the profile the options describe, then the named ones.
func (o Options) allProfiles() []Profile {
	name := o.Name
	if name == "" {
		name = DefaultProfile
	}
	first := Profile{
		Name: name, DefaultLanguage: o.DefaultLanguage, Filter: o.Filter, Hints: o.Hints, Stubs: o.Stubs,
		Limits: o.Limits, MaxConcurrent: o.MaxConcurrent, QueueWait: o.QueueWait, MaxQueued: o.MaxQueued, Token: o.Token, Scripts: o.Scripts,
		Upstreams: o.Upstreams, DirectTools: o.DirectTools, ResultHandles: o.ResultHandles,
		ScriptTools: o.ScriptTools, HideCoreTools: o.HideCoreTools,
		DisableSearchRoutes: o.DisableSearchRoutes, DisableNextStepHints: o.DisableNextStepHints,
	}
	return append([]Profile{first}, o.Profiles...)
}

// stubsOrFull returns the configured default stub format, or full when none is set.
func stubsOrFull(f catalogue.StubFormat) catalogue.StubFormat {
	if f == "" {
		return catalogue.FormatFull
	}
	return f
}

func validate(opts Options) error {
	var problems []error
	if opts.Caller == nil || opts.Executor == nil {
		problems = append(problems, errors.New("server: an upstream caller and a script executor are required"))
	}
	if opts.MaxConcurrent <= 0 {
		problems = append(problems, errors.New("server: MaxConcurrent must be greater than zero"))
	}
	if len(opts.Languages) == 0 {
		problems = append(problems, errors.New("server: at least one script language is required"))
	}
	if err := validateSamples(opts.Samples); err != nil {
		problems = append(problems, err)
	}
	if opts.UnknownToolRefreshInterval < 0 {
		problems = append(problems, errors.New("server: UnknownToolRefreshInterval must not be negative"))
	}
	if opts.RetryAfter < 0 || opts.RetryAfter > runner.MaxRetryAfter {
		problems = append(problems, fmt.Errorf("server: RetryAfter must be between 0 and %s", runner.MaxRetryAfter))
	}
	seen := map[string]bool{}
	for i, p := range opts.allProfiles() {
		if i > 0 && p.Name == "" {
			problems = append(problems, errors.New("server: a profile needs a name"))
		}
		if seen[p.Name] {
			problems = append(problems, fmt.Errorf("server: the profile name %q is used twice", p.Name))
		}
		seen[p.Name] = true
		if opts.DebugPayloads && p.ResultHandles {
			problems = append(problems, fmt.Errorf("server: profile %q cannot enable both result handles and debug payloads", p.Name))
		}
		if opts.Samples != nil && p.ResultHandles {
			problems = append(problems, fmt.Errorf("server: profile %q cannot enable result handles while samples are on", p.Name))
		}
		problems = append(problems, validateProfile(p, opts.Languages)...)
	}
	return errors.Join(problems...)
}

// validateProfile checks the settings of one profile against the languages that can run.
func validateProfile(p Profile, languages []catalogue.Language) []error {
	var problems []error
	if err := policy.ValidateDirectTools(p.DirectTools); err != nil {
		problems = append(problems, fmt.Errorf("server: profile %q: %w", p.Name, err))
	}
	if err := scriptlibrary.ValidateToolNames(p.ScriptTools, p.Scripts, p.DirectTools); err != nil {
		problems = append(problems, fmt.Errorf("server: profile %q: %w", p.Name, err))
	}
	if p.Stubs != "" {
		if _, err := catalogue.ParseStubFormat(string(p.Stubs)); err != nil {
			problems = append(problems, fmt.Errorf("server: profile %q: Stubs: %w", p.Name, err))
		}
	}
	if p.Filter == nil {
		problems = append(problems, fmt.Errorf("server: profile %q: a policy filter is required", p.Name))
	}
	if p.QueueWait < 0 || p.MaxQueued < 0 {
		problems = append(problems, fmt.Errorf("server: profile %q: QueueWait and MaxQueued must not be negative", p.Name))
	}
	if len(languages) > 0 {
		if err := LanguageError(p.DefaultLanguage, languages); err != nil {
			problems = append(problems, fmt.Errorf("server: profile %q: %w", p.Name, err))
		}
	}
	return problems
}

// MCP returns the MCP server of the first profile, for a transport to run.
func (s *Server) MCP() *mcp.Server { return s.profiles[0].mcp }

// ProfileNames lists the profiles, the one Options describes first.
func (s *Server) ProfileNames() []string {
	names := make([]string, len(s.profiles))
	for i, p := range s.profiles {
		names[i] = p.cfg.Name
	}
	return names
}

// SetTools replaces the catalogue of every profile with one built from tools. Function names
// are deterministic for a tool list, and a new collision can change an adjusted name. Each
// profile filters the same base catalogue.
func (s *Server) SetTools(tools []upstream.Tool) {
	s.catalogueMu.Lock()
	defer s.catalogueMu.Unlock()
	s.setTools(tools)
}

func (s *Server) setTools(tools []upstream.Tool) {
	base := catalogue.Build(s.opts.UpstreamName, tools)
	for _, p := range s.profiles {
		p.setCatalogue(base)
	}
}

// Kill ends every running script now and waits until they are gone.
func (s *Server) Kill() {
	s.kill()
	s.inFlight.Wait()
}

// stopStartingScripts makes every execute call from now on fail as shutting_down.
// Scripts still waiting for a slot are released with that answer too: they have not started, and
// Drain would otherwise wait for them.
func (s *Server) stopStartingScripts() {
	s.mu.Lock()
	s.draining = true
	s.mu.Unlock()
	s.admit.close()
}

// Drain stops new scripts from starting, waits for running ones until ctx ends, then kills any
// that remain and waits for them to be gone.
func (s *Server) Drain(ctx context.Context) {
	s.stopStartingScripts()
	done := make(chan struct{})
	go func() { s.inFlight.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.kill()
		<-done
	}
}

// beginScript registers one running script. It returns false when the server is draining.
func (s *Server) beginScript() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return false
	}
	s.inFlight.Add(1)
	return true
}

func (s *Server) endScript() { s.inFlight.Done() }
