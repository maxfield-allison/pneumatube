package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

// configProblem marks a failure caused by the configuration, which exits as a usage error.
type configProblem struct{ err error }

func (e *configProblem) Error() string { return e.err.Error() }
func (e *configProblem) Unwrap() error { return e.err }

// session is a loaded configuration with a live upstream connection and the catalogue of one
// profile.
type session struct {
	cfg    *config.Config
	client *upstream.Group
	// profile is the view the commands work from: the default one, or the one --profile named.
	profile *config.Profile
	// full holds every function the upstream's tools became; catalogue holds only those the
	// profile's policy leaves visible, and is what search, describe and run work from.
	full      *catalogue.Catalogue
	catalogue *catalogue.Catalogue
	report    policy.Report
	// health is the record the upstream clients report into, which the server reads for its status.
	health *health.Record
	// tools are the upstream's tools as listed, before any naming or filtering.
	tools []upstream.Tool
	// skipped lists upstream tools that were dropped from the list.
	skipped []upstream.Skip
}

// openSessionProfile loads the configuration, finds the profile (the default one when the name is
// empty), connects to the upstream and builds the profile's catalogue. A configuration problem,
// an unknown profile name included, comes back as a *configProblem before any connection is made.
// The caller must Close the session. openSessionWith does the same for a configuration that is
// already loaded.
func openSessionProfile(ctx context.Context, configPath, profileName string, logger *slog.Logger) (*session, error) {
	cfg, err := config.Load(configPath, nil)
	if err != nil {
		return nil, &configProblem{err: err}
	}
	profile, err := cfg.Profile(profileName)
	if err != nil {
		return nil, &configProblem{err: err}
	}
	return openSessionWith(ctx, cfg, profile, logger, nil, nil)
}

// openSessionWith connects to the upstream named by an already loaded configuration and builds
// the catalogue of one of its profiles. When onToolsChanged is not nil it is called each time the
// upstream announces a change to its tools. Every upstream reports its health to record, and a nil
// record gets a new one that the session's server options carry.
func openSessionWith(ctx context.Context, cfg *config.Config, profile *config.Profile, logger *slog.Logger, onToolsChanged func(), record *health.Record) (*session, error) {
	if record == nil {
		record = health.New(health.Options{DegradedWindow: cfg.Resilience.DegradedWindow.Value})
	}
	sources := cfg.Sources(profile.Upstreams)
	opts := make([]upstream.Options, 0, len(sources))
	for _, source := range sources {
		option := upstream.Options{
			Name: source.Name, URL: source.URL, Command: source.Command, Headers: source.ResolvedHeaders(),
			ReloadHeaders:  source.ReloadHeaders,
			ConnectTimeout: cfg.Limits.ConnectTimeout, CallTimeout: cfg.Limits.CallTimeout,
			ReadRetries: cfg.Resilience.ReadRetries.Value, RetryBackoff: cfg.Resilience.RetryBackoff.Value,
			MaxResponseBytes: cfg.Limits.MaxResponseBytes, ClientVersion: version.Version, Health: record, Logger: logger,
		}
		if source.Watches() {
			option.OnToolsChanged = onToolsChanged
		}
		opts = append(opts, option)
	}
	client, err := upstream.ConnectGroup(ctx, opts, cfg.Upstreams != nil)
	if err != nil {
		return nil, err
	}
	tools, skipped, err := client.ListTools(ctx)
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	full := catalogue.Build(cfg.UpstreamLabel(), tools).WithHints(profile.Hints())
	// The policy view, as a server built from s.tools without result handles serves it: run's
	// --record check and bench depend on that. inspect builds the serving view itself.
	visible, report := profile.Filter().Apply(full)
	return &session{cfg: cfg, client: client, profile: profile, full: full, catalogue: visible, report: report, health: record, tools: tools, skipped: skipped}, nil
}

// Close ends the upstream session.
func (s *session) Close() error { return s.client.Close() }

// languageOrDefault parses a --language value, or returns the profile's default when empty.
func (s *session) languageOrDefault(flagValue string) (catalogue.Language, error) {
	if flagValue == "" {
		return s.profile.DefaultLanguage, nil
	}
	lang, err := catalogue.ParseLanguage(flagValue)
	if err != nil {
		return "", fmt.Errorf("--language: %w", err)
	}
	return lang, nil
}

// formatOrDefault parses a --format value, or returns the profile's stubs setting when empty.
func (s *session) formatOrDefault(flagValue string) (catalogue.StubFormat, error) {
	if flagValue == "" {
		return s.profile.Stubs, nil
	}
	return catalogue.ParseStubFormat(flagValue)
}
