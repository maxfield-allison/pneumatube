package main

import (
	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

// serverOptions returns the options of a server that serves the session's profile alone, over the
// session's upstream and the executors in runners. The caller adds what only it knows (a logger,
// a token, other profiles) and may change any field, as a mode of `bench` changes the default
// language. The pool of script slots is the profile's own limit.
func (s *session) serverOptions(runners *runnerSet) server.Options {
	p := s.profile
	return server.Options{
		Version: version.Version, Name: p.Name, UpstreamName: s.cfg.UpstreamLabel(), Languages: runners.Languages(),
		DefaultLanguage: p.DefaultLanguage, Filter: p.Filter(), Hints: p.Hints(), Stubs: p.Stubs,
		DisableSearchRoutes: !p.SearchRoutes, DisableNextStepHints: !p.NextStepHints,
		Limits: p.Limits.Runner(), MaxConcurrent: p.Limits.MaxConcurrentScripts,
		QueueWait: p.Limits.QueueWait.Value, MaxQueued: p.Limits.MaxQueuedScripts.Value,
		Caller: s.client, Executor: runners.Executor(), Scripts: p.Scripts, Upstreams: p.Upstreams,
		DirectTools: p.DirectTools, ScriptTools: p.ScriptTools, HideCoreTools: p.HideCoreTools, Health: s.health, StatusOnErrors: s.cfg.Resilience.StatusOnErrors.Value,
		StatusTool: s.cfg.Server.StatusTool, Lister: s.client, UnknownToolRefreshInterval: s.cfg.Resilience.UnknownToolRefreshInterval.Value,
		RetryAfter: s.cfg.Resilience.RetryAfter.Value, Instructions: instructions(s.cfg.Server.Instructions),
		HandlePeers: s.cfg.Server.HandlePeers,
	}
}

// instructions is the configured server text, or nil for the built-in one.
func instructions(o config.Optional[string]) *string {
	if !o.Set {
		return nil
	}
	return &o.Value
}

// serverProfile converts a resolved profile to the server's, with the token that guards its endpoint.
func serverProfile(p *config.Profile, token secret.Value) server.Profile {
	return server.Profile{
		Name: p.Name, DefaultLanguage: p.DefaultLanguage, Filter: p.Filter(), Hints: p.Hints(), Stubs: p.Stubs,
		DisableSearchRoutes: !p.SearchRoutes, DisableNextStepHints: !p.NextStepHints,
		Limits: p.Limits.Runner(), MaxConcurrent: p.Limits.MaxConcurrentScripts,
		QueueWait: p.Limits.QueueWait.Value, MaxQueued: p.Limits.MaxQueuedScripts.Value, Token: token, Scripts: p.Scripts, Upstreams: p.Upstreams,
		DirectTools: p.DirectTools, ScriptTools: p.ScriptTools, HideCoreTools: p.HideCoreTools, ResultHandles: p.ResultHandles,
	}
}
