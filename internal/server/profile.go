package server

import (
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// profilesPrefix starts the path of every named profile's endpoint.
const profilesPrefix = "/profiles/"

// ProfilePath returns EndpointPath for the default profile and /profiles/<name>/mcp for a named
// profile.
func ProfilePath(name string) string {
	if name == DefaultProfile {
		return EndpointPath
	}
	return profilesPrefix + name + EndpointPath
}

// profile is one view of the upstream: its own MCP server, with its own tool texts, and its own
// visible catalogue. The upstream connection, the pool of script slots and the shutdown belong to
// the Server that holds it.
type profile struct {
	cfg Profile
	srv *Server
	// logger carries the profile's name on every line it writes.
	logger *slog.Logger
	mcp    *mcp.Server
	view   atomic.Pointer[view]
	// slots is the profile's side of the admission: its own cap below the pool's size, if it has
	// one, and its queue settings.
	slots slotState
}

func (s *Server) newProfile(cfg Profile) *profile {
	p := &profile{cfg: cfg, srv: s, logger: s.logger.With("profile", cfg.Name)}
	p.slots = slotState{queueWait: cfg.QueueWait, maxQueued: cfg.MaxQueued}
	if cfg.MaxConcurrent > 0 && cfg.MaxConcurrent < s.admit.size {
		p.slots.limit = cfg.MaxConcurrent
	}
	text := DefaultInstructions
	if s.opts.Instructions != nil {
		text = *s.opts.Instructions
	}
	var options *mcp.ServerOptions
	if cfg.HideCoreTools {
		// A profile can start with an empty list and gain tools after a refresh.
		options = &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}}
	}
	p.mcp = mcp.NewServer(&mcp.Implementation{Name: "pneumatube", Version: s.opts.Version}, options)
	p.mcp.AddReceivingMiddleware(p.withAvailableScriptInstructions(text))
	if p.hasLibrary() {
		names := make([]string, 0, len(cfg.Scripts))
		for _, entry := range cfg.Scripts {
			names = append(names, entry.Name)
		}
		s.opts.Observer.RegisterSavedScripts(names)
	}
	langs := s.opts.Languages
	if !cfg.HideCoreTools {
		mcp.AddTool(p.mcp, describeTool(cfg.DefaultLanguage, langs, stubsOrFull(cfg.Stubs)), p.describe)
	}
	if s.opts.Observer != nil {
		p.mcp.AddReceivingMiddleware(p.observeExecuteAttempts)
	}
	p.mcp.AddReceivingMiddleware(deferSavedArguments)
	if s.opts.StatusTool {
		mcp.AddTool(p.mcp, statusTool(), p.statusTool)
	}
	return p
}

// path is where the profile is served over HTTP.
func (p *profile) path() string { return ProfilePath(p.cfg.Name) }

// VisibleUpstream applies the profile policy and reserves any function name owned by the
// server. Both serving and preflight use this view to qualify saved script dependencies.
func VisibleUpstream(full *catalogue.Catalogue, filter *policy.Filter, resultHandles bool) (*catalogue.Catalogue, policy.Report) {
	visible, report := filter.Apply(full)
	if resultHandles {
		// The local capability owns this name. An upstream tool cannot receive a handle ID.
		visible = visible.Filter(func(f catalogue.Function) bool { return f.Name != readHandleFunction })
		report.Visible = visible.Len()
	}
	return visible, report
}

// ServingDiscovery previews the policy view, available saved scripts and local handle reader.
// inspect uses it before the server removes scripts exposed as tools and adds search routes
// or lookup hints.
func ServingDiscovery(full *catalogue.Catalogue, filter *policy.Filter, scripts []scriptlibrary.Entry, withLibrary, resultHandles bool) *catalogue.Catalogue {
	return buildView(full, filter, scripts, withLibrary, resultHandles).discovery
}

// buildView derives a profile's view from its full catalogue. withLibrary says whether saved
// scripts can run, which needs scripts and a TypeScript runner.
func buildView(full *catalogue.Catalogue, filter *policy.Filter, scripts []scriptlibrary.Entry, withLibrary, resultHandles bool) *view {
	visible, report := VisibleUpstream(full, filter, resultHandles)
	next := &view{full: full, visible: visible, discovery: visible, report: report}
	switch {
	case withLibrary && len(scripts) > 0:
		next.discovery, next.scripts, next.verdicts = scriptlibrary.Discover(scripts, full, visible, filter)
	case len(scripts) > 0:
		next.verdicts = scriptlibrary.WithoutTypeScript(scripts)
	}
	if resultHandles {
		delete(next.scripts, readHandleFunction)
		next.discovery = next.discovery.Filter(func(f catalogue.Function) bool { return f.Name != readHandleFunction })
		next.handleRead = !filter.Denies(readHandleFunction)
		if next.handleRead {
			next.discovery = next.discovery.WithDiscoverable([]upstream.Tool{handleTool()})
		}
	}
	return next
}

// setCatalogue replaces the profile's view with one built from the shared base catalogue: the
// profile's hints, then its policy.
func (p *profile) setCatalogue(base *catalogue.Catalogue) {
	full := base.OnlyUpstreams(p.cfg.Upstreams).WithHints(p.cfg.Hints)
	unmatched := full.UnmatchedHints(p.cfg.Hints)
	next := buildView(full, p.cfg.Filter, p.cfg.Scripts, p.hasLibrary(), p.cfg.ResultHandles)
	next.scriptTools = make(map[string]bool, len(p.cfg.ScriptTools))
	for _, name := range p.cfg.ScriptTools {
		if _, available := next.scripts[name]; available {
			next.scriptTools[name] = true
		}
	}
	if len(next.scriptTools) > 0 {
		next.discovery = next.discovery.Filter(func(f catalogue.Function) bool { return !next.scriptTools[f.Name] })
	}
	if p.cfg.DisableSearchRoutes {
		next.discovery = next.discovery.WithLookupHints()
	} else {
		next.discovery = next.discovery.WithSearchRoutes()
	}
	next.unmatchedHints = unmatched
	report := next.report
	previous := p.view.Swap(next)
	if !p.cfg.HideCoreTools {
		p.syncCoreTools(previous, next)
	}
	directBytes := p.syncDirectTools(p.cfg.DirectTools, p.cfg.Filter.AllowsDirectWrite)
	scriptBytes := p.syncScriptTools(previous, next)
	p.recordToolListBytes(next, directBytes+scriptBytes)
	p.logCatalogue(previous, full, report)
	p.logUnmatchedHints(previous, unmatched)
	p.logReadDeclarations(previous, report.Reads)
	p.logSavedScripts(previous, next.verdicts)
}

// logSavedScripts says why each saved script is available or not, once at the first load and again
// only for a script whose verdict changed on a refresh, so that a steady catalogue does not repeat
// itself. An unavailable script logs at warn level, because nothing else tells the operator why a
// model cannot find it; the reason is the same text `pneumatube check` prints.
func (p *profile) logSavedScripts(previous *view, verdicts []scriptlibrary.Verdict) {
	var before []scriptlibrary.Verdict
	if previous != nil {
		before = previous.verdicts
	}
	for i, v := range verdicts {
		if previous != nil && i < len(before) && before[i] == v {
			continue
		}
		if v.Available {
			p.logger.Info("saved script available", "script", v.Script)
			continue
		}
		p.logger.Warn("saved script unavailable", "script", v.Script, "reason", v.Reason)
	}
}

// logReadDeclarations says what policy.reads left alone, when that is new: at the first load and
// whenever a refresh changes it. A function that stayed a write although a pattern named it, and
// a pattern that names nothing, are the two ways a declaration does not do what its author meant.
func (p *profile) logReadDeclarations(previous *view, reads policy.ReadDeclarations) {
	var before policy.ReadDeclarations
	if previous != nil {
		before = previous.report.Reads
	}
	if len(reads.Refused) > 0 && !slices.Equal(before.Refused, reads.Refused) {
		for _, refusal := range reads.Refused {
			p.logger.Warn("a reads pattern matched a function that stays a write", "function", refusal.Function, "reason", refusal.Reason)
		}
	}
	if len(reads.Unmatched) > 0 && !slices.Equal(before.Unmatched, reads.Unmatched) {
		p.logger.Warn("reads patterns match no function", "count", len(reads.Unmatched), "patterns", reads.Unmatched)
	}
}

// logUnmatchedHints warns about hints that match no function, when the list is new: at the first
// load and whenever a refresh changes it, so that a steady catalogue does not repeat itself.
func (p *profile) logUnmatchedHints(previous *view, unmatched []string) {
	if len(unmatched) == 0 || (previous != nil && slices.Equal(previous.unmatchedHints, unmatched)) {
		return
	}
	p.logger.Warn("hints match no function", "count", len(unmatched), "patterns", unmatched)
}

// logCatalogue says what was loaded, and on a refresh only when something changed.
func (p *profile) logCatalogue(previous *view, full *catalogue.Catalogue, report policy.Report) {
	if previous == nil {
		p.logger.Info("catalogue loaded", "functions", full.Len(), "visible", report.Visible, "hidden", report.HiddenCount(), "declared_reads", len(report.Reads.Declared))
		return
	}
	added, removed := diffNames(previous.full.Names(), full.Names())
	if added == 0 && removed == 0 && previous.report.Visible == report.Visible {
		return
	}
	p.logger.Info("catalogue changed", "functions", full.Len(), "visible", report.Visible, "hidden", report.HiddenCount(),
		"functions_added", added, "functions_removed", removed)
}

// diffNames counts the names only in next (added) and only in previous (removed).
func diffNames(previous, next []string) (added, removed int) {
	was := make(map[string]bool, len(previous))
	for _, n := range previous {
		was[n] = true
	}
	for _, n := range next {
		if was[n] {
			delete(was, n)
		} else {
			added++
		}
	}
	return added, len(was)
}

// languageOrDefault resolves the language argument of a tool call: the profile's default when it
// is empty, otherwise a language that can run. An unknown name and a language that cannot run here
// are different errors, and both say what to use.
func (p *profile) languageOrDefault(name string) (catalogue.Language, error) {
	if name == "" {
		return p.cfg.DefaultLanguage, nil
	}
	lang, err := catalogue.ParseLanguage(name)
	if err != nil {
		return "", err
	}
	if !slices.Contains(p.srv.opts.Languages, lang) {
		return "", fmt.Errorf("scripts cannot run in %s on this server; use %s", lang, languageList(p.srv.opts.Languages))
	}
	return lang, nil
}

// formatOrDefault resolves the format argument of a describe call: the profile's default when it
// is empty, otherwise full or compact.
func (p *profile) formatOrDefault(name string) (catalogue.StubFormat, error) {
	if name == "" {
		return stubsOrFull(p.cfg.Stubs), nil
	}
	return catalogue.ParseStubFormat(name)
}
