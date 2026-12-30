package recording

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Replay serves only the values and errors in one loaded recording.
type Replay struct {
	trace *Trace
	mu    sync.Mutex
	seen  []bool
	count int
	err   error
}

// NewReplay binds an offline call handler to a validated trace.
func NewReplay(trace *Trace) *Replay {
	return &Replay{trace: trace, seen: make([]bool, len(trace.Calls))}
}

// Request supplies recorded metadata while keeping local resource limits.
func (r *Replay) Request(code string, limits runner.Limits) runner.Request {
	limits.MaxCalls = max(runner.DefaultMaxCalls, len(r.trace.Calls))
	return runner.Request{
		Code: code, Language: r.trace.Language, Functions: r.trace.Functions, Limits: limits, Handler: r.call,
	}
}

func (r *Replay) call(_ context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
	actual, err := canonicalArguments(args)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.err != nil:
		return nil, r.err
	case seq <= 0 || seq > len(r.trace.Calls):
		r.err = fmt.Errorf("unexpected replay call %d to %s", seq, name)
	case r.seen[seq-1]:
		r.err = fmt.Errorf("replay call %d repeated", seq)
	default:
		want := r.trace.Calls[seq-1]
		if err == nil && name == want.Function && bytes.Equal(actual, want.Arguments) {
			r.seen[seq-1] = true
			r.count++
			if want.Error != nil {
				return nil, errors.New(want.errorText)
			}
			return want.Result, nil
		}
		r.err = fmt.Errorf("replay call %d does not match the recorded function and arguments", seq)
	}
	return nil, r.err
}

// Check makes divergence a command failure even if the script caught the
// mismatch or the sandbox rejected a call before it reached the handler.
func (r *Replay) Check(result runner.Result) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.count != len(r.trace.Calls) {
		return fmt.Errorf("replay used %d of %d recorded calls", r.count, len(r.trace.Calls))
	}
	if result.OmittedCalls != 0 || len(result.Calls) != r.count {
		return fmt.Errorf("runner refused or omitted a replay call")
	}
	for i, summary := range result.Calls {
		call := r.trace.Calls[i]
		outcome := runner.OutcomeOK
		if call.Error != nil {
			outcome = runner.OutcomeError
		}
		if summary.Seq != i+1 || summary.Name != call.Function || summary.Outcome != outcome || summary.Error != call.errorText {
			return fmt.Errorf("replay call %d did not deliver its recorded outcome", i+1)
		}
	}
	return nil
}
