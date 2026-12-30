package server

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/resulthandle"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	readHandleFunction       = "pneumatube_read_handle"
	errTypeHandleUnavailable = "handle_unavailable"
	errTypeHandleStorage     = "handle_storage"
	privateRunFailure        = "the script did not produce a result that could be stored"
	// storedAtUnknown stands for a stored time the server does not know.
	storedAtUnknown = "unknown"
)

// handleReads records how old the data is that one script read from result handles. A script's
// calls may run at once, so it locks.
type handleReads struct {
	mu      sync.Mutex
	read    bool
	unknown bool
	oldest  time.Time
}

// note records one value handed to the script, stored at storedAt; zero means unknown.
func (r *handleReads) note(storedAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.read = true
	switch {
	case storedAt.IsZero():
		r.unknown = true
	case r.oldest.IsZero() || storedAt.Before(r.oldest):
		r.oldest = storedAt
	}
}

// oldestStored returns the oldest stored time of the values read, zero when any of them is
// unknown, and whether the script read a handle at all.
func (r *handleReads) oldestStored() (oldest time.Time, read bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unknown {
		return time.Time{}, r.read
	}
	return r.oldest, r.read
}

// replyValue is the reply's oldest_handle_stored_at: empty when no handle was read.
func (r *handleReads) replyValue() string {
	oldest, read := r.oldestStored()
	switch {
	case !read:
		return ""
	case oldest.IsZero():
		return storedAtUnknown
	}
	return oldest.UTC().Format(time.RFC3339)
}

type handlePrincipalKey struct{}

func newResultHandleStore() (*resulthandle.Store, error) {
	return resulthandle.New(resulthandle.Limits{
		MaxEntries: 128, MaxTotalBytes: 16 << 20, MaxValueBytes: 1 << 20, TTL: 15 * time.Minute,
	})
}

func handleTool() upstream.Tool {
	return upstream.Tool{
		Name:        readHandleFunction,
		Description: "Read a result handle from this profile into an ad hoc script. Return only the part you need.",
		InputSchema: objectSchema(map[string]any{
			"id": property(jsonString, "Opaque ID from a prior execute reply's handle."),
		}, "id"),
		HasAnnotations: true,
		Annotations:    upstream.Annotations{ReadOnly: true},
	}
}

func (p *profile) handleScope(ctx context.Context) (resulthandle.Scope, bool) {
	principal, ok := ctx.Value(handlePrincipalKey{}).(string)
	return resulthandle.Scope{Profile: p.cfg.Name, Principal: principal}, p.cfg.ResultHandles && ok && principal != ""
}

func (p *profile) withHandleRead(scope resulthandle.Scope, reads *handleReads, next runner.CallHandler) runner.CallHandler {
	return func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		if name != readHandleFunction {
			return next(ctx, seq, name, args)
		}
		var input map[string]json.RawMessage
		var id string
		if json.Unmarshal(args, &input) != nil || len(input) != 1 || json.Unmarshal(input["id"], &id) != nil {
			return nil, errors.New("supply a result handle ID")
		}
		value, storedAt, found := p.srv.handles.Get(scope, id)
		if !found && p.srv.peers != nil && resulthandle.ValidID(id) {
			var held storedValue
			held, found = p.srv.peers.fetch(ctx, p.path(), p.cfg.Token, id)
			value, storedAt = held.value, held.storedAt
		}
		if !found {
			return nil, errors.New("result handle is unavailable")
		}
		reads.note(storedAt)
		return value, nil
	}
}

// storedResult constructs a fresh reply so script output and error details cannot escape.
func (p *profile) storedResult(scope resulthandle.Scope, reads *handleReads, res runner.Result) ExecuteReply {
	if res.ResultTruncated || len(res.Value) > p.cfg.Limits.WithDefaults().MaxResultBytes {
		reply := refusal(errTypeHandleStorage, "the script result exceeded its limit and was not stored")
		reply.ResultTruncated = true
		return reply
	}
	if !res.OK {
		return refusal(scriptOutcome(res), privateRunFailure)
	}
	var handle resulthandle.Descriptor
	var err error
	if oldest, read := reads.oldestStored(); read {
		handle, err = p.srv.handles.PutDerived(scope, res.Value, oldest)
	} else {
		handle, err = p.srv.handles.Put(scope, res.Value)
	}
	if err != nil {
		switch {
		case errors.Is(err, resulthandle.ErrValueTooLarge):
			return refusal(errTypeHandleStorage, "the script result exceeded the handle size limit")
		case errors.Is(err, resulthandle.ErrCapacity):
			return refusal(errTypeHandleStorage, "the handle store is full")
		default:
			return refusal(errTypeHandleStorage, "the script result could not be stored")
		}
	}
	return ExecuteReply{OK: true, Handle: &handle, Logs: []string{}, Calls: []CallInfo{}}
}
