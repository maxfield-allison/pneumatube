package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const serveUsage = `Usage: pneumatube serve --config <file> [--listen host:port | --stdio [--profile name]] [--log-format json|text]

Serves the search, describe and execute tools to MCP clients, backed by the configured upstream.
By default it listens for streamable HTTP on the configured address (127.0.0.1:8787) at /mcp, and
serves each profile of the configuration at /profiles/<name>/mcp. With --stdio it serves one
client over standard input and output instead, needs no token, and writes its log to standard
error; --profile names the one profile it serves (the default profile when omitted).

An address that is not loopback needs a token on every endpoint: server.token, which each profile
without a token of its own uses, or one token per profile. Clients then send
"Authorization: Bearer <token>". Stop with SIGINT or SIGTERM: the server stops accepting, lets
running scripts finish for server.shutdown_grace, then kills them.
Exit status: 0 after a clean stop, 1 when the upstream cannot be used or serving fails, 2 on a
usage or configuration error, 3 when scripts cannot run: a local engine a profile needs is not
installed, a runner service lists only languages outside its engine, or default_language
is one no runner can run. When a service's language list is absent or empty, the server assumes
it supports its engine's languages. By default the server starts when a runner service does not
answer. It logs a warning, offers that engine's languages and answers execute as unavailable
until the service answers. Set runners.require_at_start to require a reachable runner at
startup.

`

// serveOptions holds the parsed flags of the serve command.
type serveOptions struct {
	configPath string
	listen     string
	stdio      bool
	logFormat  string
	// profile is the profile --stdio serves; empty means the default one.
	profile string
}

// serveSetup is what `serve` has resolved before it connects to anything.
type serveSetup struct {
	cfg *config.Config
	// profiles are the profiles served: every profile over HTTP, the one --profile named (or the
	// default) over stdio. The first is the one the server's options describe.
	profiles []*config.Profile
	// tokens holds each served profile's effective inbound token, keyed by profile name. A name with
	// an empty value is served without a token. It is empty over stdio.
	tokens map[string]secret.Value
}

// serveCommand implements `pneumatube serve`.
func serveCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return serveWithInput(ctx, args, os.Stdin, stdout, stderr)
}

// serveWithInput is serveCommand with the standard input given, so that a test can drive stdio.
func serveWithInput(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, code, done := parseServeFlags(args, stderr)
	if done {
		return code
	}
	setup, err := loadServeConfig(opts)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: serve failed: %v\n", err)
		return exitUsage
	}
	cfg := setup.cfg
	logger := newLogger(stderr, cfg.Log.Format)
	var runners *runnerSet
	if cfg.Runners.RequireAtStart {
		runners = resolveRunners(ctx, cfg, logger, nil, cfg.Limits.ConnectTimeout)
	} else {
		runners = resolveRunnersQuickly(ctx, cfg, logger)
	}
	defer func() {
		if cerr := runners.Close(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()
	if !cfg.Runners.RequireAtStart {
		runners.serveWhileUnreachable(logger)
	}
	if err = requireProfilesServing(runners, setup.profiles); err != nil {
		fmt.Fprintf(stderr, "pneumatube: cannot run scripts: %v\n", err)
		return exitCannotRun
	}
	// A change announced by a watching upstream makes one refresh. RunRefresh joins bursts.
	changed := make(chan struct{}, 1)
	onToolsChanged := func() {
		select {
		case changed <- struct{}{}:
		default: // a refresh is already due
		}
	}
	record := health.New(health.Options{DegradedWindow: cfg.Resilience.DegradedWindow.Value})
	s, err := openSessionWith(ctx, cfg, setup.profiles[0], logger, onToolsChanged, record)
	if err != nil {
		return reportSessionError(stderr, "serve failed", err)
	}
	defer closeSession(s, stderr)

	logger.Info("script languages", "offered", languageList(runners.Languages()))
	serverOptions := setup.serverOptions(s, runners, logger)
	observer, stopObserving, err := startObservability(ctx, setup, logger)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: serve failed: %v\n", err)
		return exitServeFailed
	}
	defer stopObserving()
	serverOptions.Observer = observer
	srv, err := server.New(serverOptions, s.tools)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: serve failed: %v\n", err)
		return exitUsage
	}
	srv.ReportInitialToolOmissions(s.skipped)
	stopMetrics, err := serveMetrics(ctx, setup, observer, srv.Snapshot, logger)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: serve failed: %v\n", err)
		return exitServeFailed
	}
	defer stopMetrics()
	refreshCtx, stopRefresh := context.WithCancel(ctx)
	defer stopRefresh()
	go srv.RunRefresh(refreshCtx, s.client, cfg.Server.RefreshInterval, changed)

	if opts.stdio {
		err = serveStdio(ctx, srv, setup, logger, stdin, stdout)
	} else {
		err = serveHTTP(ctx, srv, setup, logger, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: serve failed: %v\n", err)
		return exitServeFailed
	}
	return exitOK
}

// serverOptions returns the options of the server `serve` runs: the first profile is the one the
// options describe and the rest are added as named profiles. The process-wide pool of script slots
// is the first profile's limit, which for the default profile is limits.max_concurrent_scripts.
func (setup serveSetup) serverOptions(s *session, runners *runnerSet, logger *slog.Logger) server.Options {
	opts := s.serverOptions(runners)
	opts.Logger, opts.DebugPayloads = logger, setup.cfg.Log.DebugPayloads
	if samples := setup.cfg.Samples; samples.Enabled() {
		opts.Samples = &server.Samples{Dir: samples.Dir, Every: samples.Every, Keep: samples.Keep}
	}
	opts.Token = setup.tokens[setup.profiles[0].Name]
	opts.ResultHandles = setup.profiles[0].ResultHandles
	for _, p := range setup.profiles[1:] {
		opts.Profiles = append(opts.Profiles, serverProfile(p, setup.tokens[p.Name]))
	}
	return opts
}

// requireProfilesServing checks that scripts can run for the first profile as for a single
// profile, and that every other served profile's default language can run too.
func requireProfilesServing(runners *runnerSet, profiles []*config.Profile) error {
	if err := runners.requireServing(profiles[0].DefaultLanguage); err != nil {
		return err
	}
	for _, p := range profiles[1:] {
		if err := runners.requireLanguage(p.DefaultLanguage); err != nil {
			return fmt.Errorf("profile %q: default_language %q: %w", p.Name, p.DefaultLanguage, err)
		}
	}
	return nil
}

// loadServeConfig loads the configuration, applies the command-line overrides and checks
// everything that can be checked before any connection is made: the profile --profile names, and
// over HTTP the token of every profile and that no endpoint would be open on a non-loopback address.
func loadServeConfig(opts serveOptions) (serveSetup, error) {
	cfg, err := config.Load(opts.configPath, nil)
	if err != nil {
		return serveSetup{}, err
	}
	if opts.listen != "" {
		cfg.Server.Listen = opts.listen
	}
	if opts.logFormat != "" {
		cfg.Log.Format = opts.logFormat
	}
	if cfg.Log.Format != config.LogJSON && cfg.Log.Format != config.LogText {
		return serveSetup{}, fmt.Errorf("--log-format %q must be %q or %q", cfg.Log.Format, config.LogJSON, config.LogText)
	}
	if opts.stdio {
		// Standard input and output belong to one client the operator started, so no token applies.
		p, err := cfg.Profile(opts.profile)
		if err != nil {
			return serveSetup{}, fmt.Errorf("--profile: %w", err)
		}
		return serveSetup{cfg: cfg, profiles: []*config.Profile{p}}, nil
	}
	setup := serveSetup{cfg: cfg, profiles: cfg.Profiles(), tokens: map[string]secret.Value{}}
	var unprotected []string
	for _, p := range setup.profiles {
		token, hasToken, err := cfg.ResolveProfileToken(p, nil)
		if err != nil {
			return serveSetup{}, err
		}
		setup.tokens[p.Name] = token
		if !hasToken {
			if p.ResultHandles {
				return serveSetup{}, fmt.Errorf("profile %q: result_handles over HTTP requires server.token or this profile's own token", p.Name)
			}
			unprotected = append(unprotected, server.ProfilePath(p.Name))
		}
	}
	if err := server.CheckEndpoints(cfg.Server.Listen, unprotected); err != nil {
		return serveSetup{}, err
	}
	return setup, nil
}

// newLogger writes JSON or text log lines to w at info level.
func newLogger(w io.Writer, format string) *slog.Logger {
	handlerOpts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if format == config.LogText {
		return slog.New(slog.NewTextHandler(w, handlerOpts))
	}
	return slog.New(slog.NewJSONHandler(w, handlerOpts))
}

func serveHTTP(ctx context.Context, srv *server.Server, setup serveSetup, logger *slog.Logger, stdout io.Writer) error {
	cfg := setup.cfg
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Server.Listen)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.Server.Listen, err)
	}
	// The first line is the default endpoint, which a script of the operator's may parse.
	fmt.Fprintf(stdout, "pneumatube: serving MCP at http://%s%s\n", ln.Addr(), server.EndpointPath)
	for _, p := range setup.profiles[1:] {
		fmt.Fprintf(stdout, "pneumatube: profile %s at http://%s%s\n", p.Name, ln.Addr(), server.ProfilePath(p.Name))
	}
	logger.Info("serving", "transport", "http", "address", ln.Addr().String(), "endpoint", server.EndpointPath,
		"token_required", !setup.tokens[config.DefaultProfileName].IsEmpty(), "default_language", string(cfg.DefaultLanguage),
		"profiles", srv.ProfileNames())
	return srv.ServeHTTP(ctx, ln, cfg.Server.ShutdownGrace)
}

func serveStdio(ctx context.Context, srv *server.Server, setup serveSetup, logger *slog.Logger, stdin io.Reader, stdout io.Writer) error {
	p := setup.profiles[0]
	logger.Info("serving", "transport", "stdio", "profile", p.Name, "default_language", string(p.DefaultLanguage))
	return srv.ServeStdio(ctx, io.NopCloser(stdin), nopWriteCloser{stdout}, setup.cfg.Server.ShutdownGrace)
}

// nopWriteCloser lets standard output be the server's writer without the server closing it.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// parseServeFlags reads the flags. When done is true the command is over and code is its exit code.
func parseServeFlags(args []string, stderr io.Writer) (opts serveOptions, code int, done bool) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, serveUsage); fs.PrintDefaults() }
	fs.StringVar(&opts.configPath, "config", "", "path of the YAML configuration file (required)")
	fs.StringVar(&opts.listen, "listen", "", "HTTP address host:port (default: server.listen, which defaults to 127.0.0.1:8787)")
	fs.BoolVar(&opts.stdio, "stdio", false, "serve one client over standard input and output instead of HTTP")
	fs.StringVar(&opts.logFormat, "log-format", "", "json or text (default: log.format, which defaults to json)")
	fs.StringVar(&opts.profile, "profile", "", "with --stdio, the profile to serve (default: the default profile); HTTP serves every profile")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitOK, true
		}
		return opts, exitUsage, true
	}
	switch {
	case opts.configPath == "" || fs.NArg() != 0:
		fmt.Fprintf(stderr, "pneumatube: serve needs --config <file> and no other arguments\n\n%s", serveUsage)
	case opts.stdio && opts.listen != "":
		fmt.Fprintf(stderr, "pneumatube: --stdio and --listen cannot be used together\n\n%s", serveUsage)
	case opts.profile != "" && !opts.stdio:
		fmt.Fprintf(stderr, "pneumatube: --profile needs --stdio; over HTTP every profile is served at its own path\n\n%s", serveUsage)
	default:
		return opts, exitOK, false
	}
	return opts, exitUsage, true
}
