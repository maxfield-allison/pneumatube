package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// callEntry is what the server learned about one call that reached the dispatcher.
type callEntry struct {
	// origin is the id of the upstream result, such as "demo/list_items#3". It is empty when the
	// call failed before the upstream answered.
	origin string
	// attempts counts the initial upstream attempt and connection-failure retries.
	// It is zero when the call never reached a client.
	attempts int
	// text is true when the call returned a JSON string, which a script that indexes it as an
	// object gets wrong.
	text bool
	// args and value are kept only when debug payloads are on.
	args      json.RawMessage
	value     json.RawMessage
	resultIDs []catalogue.IDValue
}

// callTracker follows the calls of one script. The runner's summary lists calls in the order they
// started and says nothing about where each result came from; the tracker records that as the
// dispatcher answers. The runner numbers every call it lets through and gives the number both to
// the handler and to the summary, so entry joins the two exactly, however the handlers were
// scheduled.
type callTracker struct {
	debug bool
	ids   *catalogue.Catalogue

	mu             sync.Mutex
	entries        map[int]*callEntry
	writeAttempted bool
	refused        int
}

func newCallTracker(debug bool, ids *catalogue.Catalogue) *callTracker {
	return &callTracker{debug: debug, ids: ids, entries: map[int]*callEntry{}}
}

// wrap returns a handler that behaves as inner and records each call under its sequence number.
func (t *callTracker) wrap(d *dispatch.Dispatcher, visible *catalogue.Catalogue) runner.CallHandler {
	return func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		entry := &callEntry{}
		if t.debug {
			entry.args = args
		}
		t.mu.Lock()
		t.writeAttempted = t.writeAttempted || isWrite(visible, name)
		started := *entry
		t.entries[seq] = &started
		t.mu.Unlock()

		// A recorder per call keeps this call's record apart from the others'.
		rec := &dispatch.Recorder{}
		value, err := d.Handler(rec)(ctx, seq, name, args)

		if t.ids != nil && err == nil {
			if fn, ok := t.ids.Lookup(name); ok {
				entry.resultIDs = fn.ResultIDs(value)
			}
		}
		if records := rec.Records(); len(records) > 0 {
			entry.origin = records[0].ResultID
			entry.attempts = records[0].Attempts
		}
		entry.text = isJSONString(value)
		if t.debug {
			entry.value = value
		}
		t.mu.Lock()
		t.entries[seq] = entry
		t.mu.Unlock()
		return value, err
	}
}

// guard checks the latest profile view before the dispatcher can send the call.
func (t *callTracker) guard(p *profile, admitted *catalogue.Catalogue, saved string, next runner.CallHandler) runner.CallHandler {
	return func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		if err := p.view.Load().checkScriptCall(admitted, saved, name); err != nil {
			t.mu.Lock()
			t.refused++
			t.mu.Unlock()
			return nil, guidance.Wrap(err, guidance.OfKind(guidance.KindRefused))
		}
		return next(ctx, seq, name, args)
	}
}

func (v *view) checkScriptCall(admitted *catalogue.Catalogue, saved, name string) error {
	current := v.visible
	if saved != "" {
		script, ok := v.scripts[saved]
		if !ok {
			return errors.New("saved script became unavailable during execution")
		}
		current = script.Allowed
	}
	before, admittedCall := admitted.Lookup(name)
	if !admittedCall {
		return nil // The dispatcher already rejects names outside the original view.
	}
	now, visible := current.Lookup(name)
	if !visible || before.Upstream != now.Upstream || before.Tool != now.Tool ||
		(before.Class == catalogue.ClassRead && now.Class != catalogue.ClassRead) {
		return errors.New("the function is no longer available to this script; use search or describe")
	}
	return nil
}

// markRefused labels refused calls in the reply and returns how many refusals were omitted
// from the runner's capped summary. They all count as script attempts, but not as sent calls.
func (t *callTracker) markRefused(res *runner.Result) int {
	t.mu.Lock()
	omitted := t.refused
	t.mu.Unlock()
	for i := range res.Calls {
		call := &res.Calls[i]
		if call.Seq > 0 && call.Kind == guidance.KindRefused {
			call.Outcome = runner.OutcomeRefused
			omitted--
		}
	}
	return min(max(omitted, 0), res.OmittedCalls)
}

func (t *callTracker) attemptedWrite() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writeAttempted
}

func (t *callTracker) mayHaveAttemptedWrite(res runner.Result, visible *catalogue.Catalogue) bool {
	// Dispatched writes are tracked even when the summary is full. Refused writes appear
	// only in the summary, so assume one was possible if entries were omitted.
	if t.attemptedWrite() || (res.OmittedCalls > 0 && !readOnly(visible)) {
		return true
	}
	for _, call := range res.Calls {
		if call.Seq > 0 && call.Outcome == runner.OutcomeRefused {
			continue // The profile refused this call before dispatch.
		}
		if isWrite(visible, call.Name) {
			return true
		}
	}
	return false
}

func isWrite(visible *catalogue.Catalogue, name string) bool {
	fn, ok := visible.Lookup(name)
	return ok && fn.Class == catalogue.ClassWrite
}

// entry returns what was recorded for the call with this sequence number, or nil when the call
// never reached the handler (the runner refused it) or has no number.
func (t *callTracker) entry(seq int) *callEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entries[seq]
}

// isJSONString reports whether value is a JSON string, which is when it starts with a quote.
func isJSONString(value json.RawMessage) bool {
	trimmed := bytes.TrimLeft(value, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '"'
}
