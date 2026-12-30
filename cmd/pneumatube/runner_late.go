package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// serviceProber is the part of a runner service client that lateRunner needs.
type serviceProber interface {
	runner.Executor
	Probe(ctx context.Context) ([]runner.Language, error)
}

var _ serviceProber = (*remote.Client)(nil)

// What lateRunner last said about its service, so that it logs a change and not each call.
const (
	lateUnreachable = "unreachable"
	lateReady       = "ready"
)

// lateRunner is the executor of an engine whose runner service did not answer when `serve`
// started. Until the service answers, Execute fails as the client does when a service goes away
// during a run, so a model gets the reply it already knows. The first call that finds the service
// answering, with languages the engine runs, sends the script to it, and every later call goes
// straight there: from then on the client itself reports an outage, call by call.
type lateRunner struct {
	engine runner.Engine
	addr   string
	client serviceProber
	logger *slog.Logger
	ready  atomic.Bool

	mu sync.Mutex
	// said is the state last logged: lateUnreachable, lateReady, or the reason the service serves
	// the wrong languages, which changes when what it serves changes.
	said string
}

var _ runner.Executor = (*lateRunner)(nil)

// newLateRunner returns the executor for an engine whose service at addr has not answered yet. The
// caller has already logged that, so the first unreachable answer is not logged again.
func newLateRunner(engine runner.Engine, addr string, client serviceProber, logger *slog.Logger) *lateRunner {
	return &lateRunner{engine: engine, addr: addr, client: client, logger: logger, said: lateUnreachable}
}

// Execute runs the script in the service once the service answers. Until then it returns an error
// wrapping remote.ErrUnavailable and nothing runs.
func (r *lateRunner) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	if !r.ready.Load() {
		if err := r.reach(ctx); err != nil {
			return runner.Result{}, err
		}
	}
	return r.client.Execute(ctx, req)
}

// reach asks the service which languages it serves. It marks the runner ready when it answers with
// languages the engine runs, and otherwise returns why not. Concurrent calls may each probe.
func (r *lateRunner) reach(ctx context.Context) error {
	served, err := r.client.Probe(ctx)
	if err != nil {
		if remote.IsAuthRefusal(err) {
			failure := runnerAuthFailure(err)
			r.note(failure.Error(), slog.LevelWarn, "runner service refused authentication", "reason", failure.Error())
			return failure
		}
		r.note(lateUnreachable, slog.LevelWarn, "runner service does not answer", "reason", err.Error())
		return fmt.Errorf("runners.%s is %s: unreachable: %w", r.engine, r.addr, err)
	}
	if _, err = languagesServed(r.engine, r.addr, served); err != nil {
		r.note(err.Error(), slog.LevelWarn, "runner service serves other languages than its engine; scripts are refused until it does",
			"serves", joinLanguages(served))
		return fmt.Errorf("%w: %w", remote.ErrUnavailable, err)
	}
	r.ready.Store(true)
	r.note(lateReady, slog.LevelInfo, "runner service answers; scripts run in it again")
	return nil
}

// note logs msg when state differs from the one last logged.
func (r *lateRunner) note(state string, level slog.Level, msg string, attrs ...any) {
	r.mu.Lock()
	changed := r.said != state
	r.said = state
	r.mu.Unlock()
	if changed {
		r.logger.Log(context.Background(), level, msg, append([]any{"engine", string(r.engine), "address", r.addr}, attrs...)...)
	}
}
