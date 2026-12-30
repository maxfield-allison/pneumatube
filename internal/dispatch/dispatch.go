// Package dispatch connects a script's function calls to the upstream. It is the runner's call
// handler: it maps a function name to its tool, makes the call, and keeps a record of where each
// result came from outside the value the script receives.
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// Caller makes one upstream tool call. *upstream.Client is the production implementation.
type Caller interface {
	CallTool(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error)
}

// Outcome of one call, as recorded.
const (
	// OutcomeOK: the tool returned a result.
	OutcomeOK = "ok"
	// OutcomeToolError: the tool reported an error, which the script received as an exception.
	OutcomeToolError = "tool_error"
	// OutcomeTimeout: the call ran out of time.
	OutcomeTimeout = "timeout"
	// OutcomeFailed: the call failed before the tool answered (connection, rejection, size).
	OutcomeFailed = "failed"
)

// CallRecord says where one result came from. It belongs to the call summary of a run and is
// never part of the value the script sees.
type CallRecord struct {
	ResultID string `json:"result_id"`
	Upstream string `json:"upstream"`
	Tool     string `json:"tool"`
	Function string `json:"function"`
	Outcome  string `json:"outcome"`
	// Attempts counts the initial upstream attempt and connection-failure retries.
	Attempts int `json:"attempts,omitempty"`
}

// Recorder collects the CallRecords of one run, in the order the calls finished.
type Recorder struct {
	mu      sync.Mutex
	records []CallRecord
}

func (r *Recorder) add(rec CallRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec)
}

// Records returns a copy of the records so far.
func (r *Recorder) Records() []CallRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CallRecord(nil), r.records...)
}

// Dispatcher routes calls for one catalogue to one upstream.
type Dispatcher struct {
	catalogue *catalogue.Catalogue
	caller    Caller
	logger    *slog.Logger
}

// New returns a Dispatcher. A nil logger discards its events.
func New(cat *catalogue.Catalogue, caller Caller, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Dispatcher{catalogue: cat, caller: caller, logger: logger}
}

// Handler returns the call handler for one run. Each call is appended to rec, which may be nil.
//
// An error the handler returns is shown to the script as an exception message. A tool's own
// error carries the upstream's text; every other failure carries a message that names the
// failure and leaves out hosts, addresses and credentials, and the detail goes to the log. A call
// to a read-class function is marked repeatable for the client, which sends it again when its
// connection fails if it is set to; a write never is. The
// error also carries a guidance.Info with the failure's kind and whether a retry can help, which
// the runner hands to the script beside the message.
func (d *Dispatcher) Handler(rec *Recorder) runner.CallHandler {
	return func(ctx context.Context, _ int, name string, args json.RawMessage) (json.RawMessage, error) {
		fn, ok := d.catalogue.Lookup(name)
		if !ok {
			return nil, fmt.Errorf("function %s does not exist; use search to find the right name", name)
		}
		// A read changes nothing, so the client may send it again when its connection drops. A write
		// might have run before the connection failed, so it does not get this retry.
		if fn.Class == catalogue.ClassRead {
			ctx = upstream.WithRepeatable(ctx)
		}
		res, err := d.caller.CallTool(ctx, fn.Tool, args)
		record := CallRecord{ResultID: res.ID.String(), Upstream: fn.Upstream, Tool: fn.Tool, Function: fn.Name, Outcome: OutcomeOK, Attempts: res.Attempts}
		if err != nil {
			record.Outcome = d.outcomeOf(err, fn.Name, res.ID)
		}
		if rec != nil {
			rec.add(record)
		}
		if err != nil {
			return nil, guidance.Wrap(err, infoOf(err))
		}
		return res.Value, nil
	}
}

// outcomeOf classifies a failed call and logs the operator-only detail.
func (d *Dispatcher) outcomeOf(err error, function string, id upstream.ResultID) string {
	var toolErr *upstream.ToolError
	var callErr *upstream.CallError
	switch {
	case errors.As(err, &toolErr):
		return OutcomeToolError
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, upstream.ErrTimeout):
		return OutcomeTimeout
	case errors.As(err, &callErr):
		d.logger.Warn("upstream call failed", "function", function, "result_id", id.String(), "kind", callErr.Kind.Error(), "cause", callErr.Cause)
	}
	return OutcomeFailed
}

// infoOf says how a failed call failed and whether repeating it can help. It returns a zero Info
// for an error that is none of the known kinds, such as the caller's own cancellation: nobody is
// left to read an answer then.
func infoOf(err error) guidance.Info {
	var toolErr *upstream.ToolError
	switch {
	case errors.As(err, &toolErr):
		return guidance.OfKind(guidance.KindToolError)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, upstream.ErrTimeout):
		return guidance.OfKind(guidance.KindTimeout)
	case errors.Is(err, upstream.ErrUnavailable):
		return guidance.OfKind(guidance.KindUnavailable)
	case errors.Is(err, upstream.ErrTooLarge):
		return guidance.OfKind(guidance.KindTooLarge)
	case errors.Is(err, upstream.ErrUnauthorized):
		return guidance.OfKind(guidance.KindUnauthorized)
	case errors.Is(err, upstream.ErrRejected):
		return guidance.OfKind(guidance.KindRejected)
	}
	return guidance.Info{}
}
