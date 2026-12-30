package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	// runnerRetryFirst and runnerRetryCap bound the pause between attempts to reach a runner
	// service that is still starting, which doubles from the first to the cap.
	runnerRetryFirst = 250 * time.Millisecond
	runnerRetryCap   = 2 * time.Second
	// startProbeBound is how long `serve` waits at start for runner services when it may start
	// without them: one probe, which a service on the same network answers in milliseconds.
	startProbeBound = time.Second
)

// runnerStatus says where one engine runs and what came of looking for it.
type runnerStatus struct {
	engine runner.Engine
	// where is config.RunnerLocal or the address of a runner service.
	where string
	// languages are the languages the engine runs; it is empty when problem is set.
	languages []runner.Language
	// problem says why the engine cannot run scripts: it is not installed, or its service does not
	// answer or does not serve what the engine should.
	problem error
	// client is the client of a runner service, set even when the service did not answer, so that
	// serve can keep offering the engine and reach the service later.
	client *remote.Client
	// waiting is why a runner service that did not answer is offered anyway; see
	// serveWhileUnreachable. It is nil for every other status.
	waiting error
}

func (s runnerStatus) remote() bool { return s.where != config.RunnerLocal }

// unreachableError is a runner service that did not answer, as opposed to one that answered with
// the wrong languages or an address that is not valid. Its text is the one `check` has always shown.
type unreachableError struct{ cause error }

func (e *unreachableError) Error() string { return "unreachable: " + e.cause.Error() }
func (e *unreachableError) Unwrap() error { return e.cause }

// runnerSet holds the executors that the `runners` configuration selects, one per engine that
// can run. An engine that cannot run is not an error of the set: it is one that is not offered.
type runnerSet struct {
	router   *runner.Router
	routes   map[runner.Language]runner.Executor
	statuses []runnerStatus
	closers  []func() error
}

// resolveRunners starts or reaches each engine in engines (every engine when it is empty) as
// cfg.Runners says. A local engine that is not installed, and a runner service that does not
// answer after probing, leave that engine's languages out of the set. The services are tried
// in turn, with a retry window of wait for each. Each probe has its own timeout. A wait of zero
// tries once. The caller must Close the set.
func resolveRunners(ctx context.Context, cfg *config.Config, logger *slog.Logger, engines []runner.Engine, wait time.Duration) *runnerSet {
	return resolveEngines(ctx, cfg, logger, engines, wait, false)
}

// resolveRunnersQuickly is resolveRunners for a `serve` that may start without a runner service
// that is away. It tries each service once, all of them at the same time, and stops waiting when
// the bound has passed, so the dispatcher begins to listen when the slowest service has answered or
// the bound ends, and not after limits.connect_timeout for each service in turn. A service that
// comes up later is found by the lateRunner that serveWhileUnreachable puts in its place.
func resolveRunnersQuickly(ctx context.Context, cfg *config.Config, logger *slog.Logger) *runnerSet {
	ctx, cancel := context.WithTimeout(ctx, min(startProbeBound, cfg.Limits.ConnectTimeout))
	defer cancel()
	return resolveEngines(ctx, cfg, logger, nil, 0, true)
}

// resolveEngines is the body of both: when parallel is set the runner services are reached at the
// same time, and otherwise one after another. Local engines always start one after another.
func resolveEngines(ctx context.Context, cfg *config.Config, logger *slog.Logger, engines []runner.Engine, wait time.Duration, parallel bool) *runnerSet {
	if len(engines) == 0 {
		engines = runner.AllEngines()
	}
	set := &runnerSet{routes: map[runner.Language]runner.Executor{}}
	for _, engine := range runner.AllEngines() {
		if slices.Contains(engines, engine) {
			set.statuses = append(set.statuses, runnerStatus{engine: engine, where: cfg.Runners.For(engine)})
		}
	}
	executors := make([]runner.Executor, len(set.statuses))
	var reaching sync.WaitGroup
	for i := range set.statuses {
		status, exec := &set.statuses[i], &executors[i]
		if !status.remote() {
			*exec, status.languages, status.problem = set.startLocal(status.engine, logger)
			continue
		}
		reach := func() {
			status.client, status.languages, status.problem = reachRunner(ctx, cfg.Runners, status.engine, wait)
			if status.client != nil {
				*exec = status.client
			}
		}
		if parallel {
			reaching.Go(reach)
		} else {
			reach()
		}
	}
	reaching.Wait()
	for i, status := range set.statuses {
		if status.problem != nil {
			continue
		}
		for _, lang := range status.languages {
			set.routes[lang] = executors[i]
		}
	}
	set.router = runner.NewRouter(set.routes)
	return set
}

// serveWhileUnreachable keeps offering the engine of each runner service that did not answer, for
// `serve`, which must start while the service is away: the node carrying it may be what failed.
// Each such engine's languages are routed to a runner that tries the service on every call until it
// answers, and logs one warning here. A service that answered with the wrong languages, an
// address that is not valid and an engine that is not installed are configuration problems and
// stay as they are, for requireServing to refuse.
func (set *runnerSet) serveWhileUnreachable(logger *slog.Logger) {
	for i := range set.statuses {
		status := &set.statuses[i]
		var unreachable *unreachableError
		if !status.remote() || status.client == nil || !errors.As(status.problem, &unreachable) {
			continue
		}
		logger.Warn("runner service does not answer; offering its languages and trying it on each call",
			"engine", string(status.engine), "address", status.where, "reason", unreachable.cause.Error())
		status.waiting, status.problem = status.problem, nil
		status.languages = status.engine.Languages()
		late := newLateRunner(status.engine, status.where, status.client, logger)
		for _, lang := range status.languages {
			set.routes[lang] = late
		}
	}
	set.router = runner.NewRouter(set.routes)
}

// startLocal starts the engine as a process of this program.
func (set *runnerSet) startLocal(engine runner.Engine, logger *slog.Logger) (runner.Executor, []runner.Language, error) {
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{engine}, Logger: logger})
	if err != nil {
		return nil, nil, err
	}
	set.closers = append(set.closers, sup.Close)
	languages := sup.Languages()
	return sup, languages, nil
}

// reachRunner asks the service at addr which languages it runs, retrying while it starts, and
// returns the client together with those of its languages that the engine is meant to run. A
// service that does not answer is an *unreachableError, and the client is returned with it.
func reachRunner(ctx context.Context, settings config.Runners, engine runner.Engine, wait time.Duration) (*remote.Client, []runner.Language, error) {
	key, err := settings.ResolveSecret(engine, nil)
	if err != nil {
		return nil, nil, err
	}
	addr := settings.For(engine)
	client, err := remote.NewClient(remote.ClientConfig{Addr: addr, Secret: key})
	if err != nil {
		return nil, nil, err
	}
	served, err := probeUntil(ctx, client, wait)
	if err != nil {
		if remote.IsAuthRefusal(err) {
			return nil, nil, runnerAuthFailure(err)
		}
		return client, nil, &unreachableError{cause: err}
	}
	wanted, err := languagesServed(engine, addr, served)
	if err != nil {
		return nil, nil, err
	}
	return client, wanted, nil
}

func runnerAuthFailure(err error) error {
	return fmt.Errorf("the runner refused the shared secret: %w; configure the same runner secret on both sides", err)
}

// languagesServed returns those of the engine's languages that a service says it serves, or an
// error that says what it serves instead. A service that names none, such as one built before the
// answer to a ping carried languages, is taken to serve what the engine runs.
func languagesServed(engine runner.Engine, addr string, served []runner.Language) ([]runner.Language, error) {
	if len(served) == 0 {
		return engine.Languages(), nil
	}
	var wanted []runner.Language
	for _, lang := range engine.Languages() {
		if slices.Contains(served, lang) {
			wanted = append(wanted, lang)
		}
	}
	if len(wanted) == 0 {
		return nil, fmt.Errorf("the service at %s serves %s, not %s", addr, joinLanguages(served), joinLanguages(engine.Languages()))
	}
	return wanted, nil
}

// probeUntil probes the service until it answers or wait has passed.
func probeUntil(ctx context.Context, client *remote.Client, wait time.Duration) ([]runner.Language, error) {
	deadline := time.Now().Add(wait)
	pause := runnerRetryFirst
	for {
		languages, err := client.Probe(ctx)
		if err == nil || remote.IsAuthRefusal(err) || ctx.Err() != nil || !time.Now().Add(pause).Before(deadline) {
			return languages, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(pause):
		}
		pause = min(2*pause, runnerRetryCap)
	}
}

// Close stops the local engines.
func (set *runnerSet) Close() error {
	var errs []error
	for _, closeFn := range set.closers {
		errs = append(errs, closeFn())
	}
	return errors.Join(errs...)
}

// Executor runs a script on the executor of its language.
func (set *runnerSet) Executor() runner.Executor { return set.router }

// Languages lists the languages that can run, in the order a model is shown them.
func (set *runnerSet) Languages() []catalogue.Language {
	var langs []catalogue.Language
	for _, lang := range set.router.Languages() {
		langs = append(langs, catalogue.Language(lang))
	}
	return langs
}

// statusOf returns the status of the engine that runs lang.
func (set *runnerSet) statusOf(lang runner.Language) (runnerStatus, bool) {
	engine, ok := runner.EngineFor(lang)
	if !ok {
		return runnerStatus{}, false
	}
	for _, status := range set.statuses {
		if status.engine == engine {
			return status, true
		}
	}
	return runnerStatus{}, false
}

// requireLanguage returns nil when lang can run, and otherwise the reason it cannot.
func (set *runnerSet) requireLanguage(lang catalogue.Language) error {
	if slices.Contains(set.Languages(), lang) {
		return nil
	}
	if status, ok := set.statusOf(runner.Language(lang)); ok && status.problem != nil {
		return fmt.Errorf("%s cannot run: runners.%s is %s: %w", lang, status.engine, status.where, status.problem)
	}
	return fmt.Errorf("%s cannot run: no runner is configured for it", lang)
}

// requireServing returns an error when a configured runner service cannot be reached, or when
// the default language cannot run. A local engine that is not installed is not an error by
// itself: its languages are not offered.
func (set *runnerSet) requireServing(defaultLanguage catalogue.Language) error {
	for _, status := range set.statuses {
		if status.remote() && status.problem != nil {
			return fmt.Errorf("runners.%s is %s: %w", status.engine, status.where, status.problem)
		}
	}
	if len(set.Languages()) == 0 {
		return errors.New("no script language can run: " + set.problems())
	}
	if err := set.requireLanguage(defaultLanguage); err != nil {
		return fmt.Errorf("default_language %q: %w; set default_language to one of %s", defaultLanguage, err, languageList(set.Languages()))
	}
	return nil
}

// problems lists why each engine that cannot run cannot.
func (set *runnerSet) problems() string {
	var parts []string
	for _, status := range set.statuses {
		if status.problem != nil {
			parts = append(parts, fmt.Sprintf("%s (%s): %v", status.engine, status.where, status.problem))
		}
	}
	return strings.Join(parts, "; ")
}

// printRunners reports each engine, where it runs and what it serves.
func (set *runnerSet) printRunners(w io.Writer) {
	fmt.Fprintln(w, "runners:")
	for _, status := range set.statuses {
		switch {
		case status.problem != nil && status.remote():
			fmt.Fprintf(w, "  %s: %s, %v\n", status.engine, status.where, status.problem)
		case status.problem != nil:
			fmt.Fprintf(w, "  %s: local, not available: %v\n", status.engine, status.problem)
		case status.remote():
			fmt.Fprintf(w, "  %s: %s, reachable, serves %s\n", status.engine, status.where, joinLanguages(status.languages))
		default:
			fmt.Fprintf(w, "  %s: local, serves %s\n", status.engine, joinLanguages(status.languages))
		}
	}
	if available := set.Languages(); len(available) > 0 {
		fmt.Fprintf(w, "languages available during this check: %s\n", languageList(available))
	} else {
		fmt.Fprintln(w, "languages available during this check: none")
	}
}

func joinLanguages(languages []runner.Language) string {
	names := make([]string, len(languages))
	for i, lang := range languages {
		names[i] = string(lang)
	}
	return strings.Join(names, ", ")
}

func languageList(languages []catalogue.Language) string {
	names := make([]string, len(languages))
	for i, lang := range languages {
		names[i] = string(lang)
	}
	return strings.Join(names, ", ")
}
