package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/resulthandle"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// ExecuteReply is the whole of what an execute call returns. Every field is data, except the
// error's hint, which uses wording the server chose. A tool result appears only as far as the
// script returned it.
type ExecuteReply struct {
	OK bool `json:"ok"`
	// Script identifies a selected saved script and its exact source bytes.
	Script *ScriptRevision `json:"script,omitempty"`
	// Result is the script's return value, or a string holding its first bytes when
	// ResultTruncated is set, or null when the script failed.
	Result json.RawMessage `json:"result"`
	// Handle replaces Result for an opted-in storage request that succeeded.
	Handle *resulthandle.Descriptor `json:"handle,omitempty"`
	// Logs holds the script's console output, omitting copies of a complete successful result.
	Logs  []string   `json:"logs"`
	Error *ErrorInfo `json:"error"`
	// Calls lists the function calls the script made, in the order they started.
	Calls           []CallInfo `json:"calls"`
	ResultTruncated bool       `json:"result_truncated"`
	LogsTruncated   bool       `json:"logs_truncated"`
	// CallsOmitted counts calls left out of Calls because the list reached its size cap.
	CallsOmitted int `json:"calls_omitted,omitempty"`
	// ReadAt is when the server handed the admitted script to its executor, in UTC (RFC 3339).
	// Every upstream call it made read state at or after this time. Data it read from a result
	// handle is older: see OldestHandleStoredAt. Known pre-execution refusals omit it.
	ReadAt string `json:"read_at,omitempty"`
	// OldestHandleStoredAt is present when the script read a result handle: the earliest time,
	// in UTC (RFC 3339), at which the data of any handle it read was stored, or "unknown" when
	// that is not known for one of them. The data was read from its source at or before that
	// time. A result stored by a script that read a handle keeps the older time.
	OldestHandleStoredAt string `json:"oldest_handle_stored_at,omitempty"`
	// Warnings holds fixed sentences about potential problems with the result or a missing return.
	Warnings []string `json:"warnings,omitempty"`
	// NextStepHints names optional lookups for IDs already present in Result.
	NextStepHints string `json:"next_step_hints,omitempty"`
}

// ErrorInfo says why a script did not return a value, and what the script needs to repair it.
//
// Type, Message and Line are the script's error as the runner reported it; Line is 1-based and
// absent when unknown. The rest is written for repair, and each field is absent when it does not
// apply:
//   - Retry says whether running the same script again can help: "now", "later" or "no". It is
//     present on every error. RetryAfterMS is how long to wait first, and is absent when unknown:
//     it is set for busy, for the server's own unavailable and for a call that failed as
//     unavailable or timeout, the last two from resilience.retry_after.
//   - Kind is how the upstream call that caused the failure failed (unavailable, timeout,
//     too_large, rejected, unauthorized or tool_error). It is absent unless an upstream call
//     caused the failure and its kind is known; Retry then follows the call's own answer.
//   - Status is a few fields on the state of the server or the upstream, present only when the
//     cause is outside the script and resilience.status_on_errors is on.
//   - Function names the function whose call the error came from or through: a tool error, a
//     call refused or timed out, a call with the wrong kind of arguments.
//   - Stub is that function's full stub in the script's language, cut at 2000 bytes with a
//     visible marker. It is absent for a function the script may not call, and for a failure
//     outside the script (see outsideScript), which no other script would have avoided.
//   - Source is the text of the failing line, trimmed and cut at 200 runes. It is absent for the
//     same failures as Stub.
//   - Hint is a short repair hint, at most 240 runes, chosen from fixed wording.
//     It carries no text from the upstream; the upstream's wording stays in Message, cut at
//     4096 bytes, and is data.
type ErrorInfo struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
	// Retry, RetryAfterMS and Kind come before the stub, so that the cheap machine-readable answer
	// is read first.
	Retry        guidance.Retry `json:"retry,omitempty"`
	RetryAfterMS int64          `json:"retry_after_ms,omitempty"`
	Kind         guidance.Kind  `json:"kind,omitempty"`
	// Status is the compact state of the server or the upstream, for a failure whose cause is
	// outside the script. See ErrorStatus.
	Status   *ErrorStatus `json:"status,omitempty"`
	Function string       `json:"function,omitempty"`
	Stub     string       `json:"stub,omitempty"`
	Source   string       `json:"source,omitempty"`
	Hint     string       `json:"hint,omitempty"`

	// upstream is the upstream the failing call went to, which Status is read for.
	upstream string
	// class says why the script failed, as a word of observability's closed set of error kinds.
	// It is empty until the repair step or a refusal sets it; errorKind falls back to the type.
	class string
}

// CallInfo summarizes one function call a script made. Origin identifies the result the call
// produced, so that a value can be traced to the call that made it.
type CallInfo struct {
	Name       string  `json:"name"`
	DurationMS float64 `json:"duration_ms"`
	Bytes      int     `json:"bytes"`
	Outcome    string  `json:"outcome"`
	Origin     string  `json:"origin,omitempty"`
	// Attempts counts the initial upstream attempt and connection-failure retries.
	// It is present only when there was a connection-failure retry.
	Attempts int `json:"attempts,omitempty"`
}

// Error types the server itself reports, beside the runner's.
const (
	// ErrTypeBusy: every script slot was in use, and stayed in use for as long as the script was
	// allowed to wait, so the script did not start.
	ErrTypeBusy = "busy"
	// ErrTypeShuttingDown: the server is stopping and starts no new scripts.
	ErrTypeShuttingDown = "shutting_down"
	// ErrTypeUnsupportedLanguage: no runner executes the requested language.
	ErrTypeUnsupportedLanguage = "unsupported_language"
	// ErrTypeUnavailable: the server could not start the script runner. The cause is in the log.
	ErrTypeUnavailable = "unavailable"
)

// Outcomes of a script, as logged. A script that throws has outcome script_error, whatever it
// named the error: that name is the script's own text and has no place in a bounded vocabulary.
const (
	outcomeOK          = "ok"
	outcomeScriptError = "script_error"
)

const (
	logKeyLanguage  = "language"
	logKeyRequestID = "request_id"
	logKeyDuration  = "duration_ms"
	logKeyQueued    = "queued_ms"
	logKeyOutcome   = "outcome"
)

const (
	// maxDebugBytes bounds each payload logged when debug payloads are on.
	maxDebugBytes = 2048
	// maxLanguageBytes bounds a language name copied into a log line before it is validated.
	maxLanguageBytes = 32
)

// search answers the search tool.
func (p *profile) search(_ context.Context, _ *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
	lang, err := p.languageOrDefault(in.Language)
	if err != nil {
		return textResult(err.Error(), true), nil, nil
	}
	found := p.view.Load().discovery.Search(in.Query, in.Limit, lang)
	text := found.Text()
	p.srv.opts.Observer.ObserveSearch(len(found.Hits) > 0, len(text))
	return textResult(text, false), nil, nil
}

// describe answers the describe tool.
func (p *profile) describe(_ context.Context, _ *mcp.CallToolRequest, in describeInput) (*mcp.CallToolResult, any, error) {
	lang, err := p.languageOrDefault(in.Language)
	if err != nil {
		return textResult(err.Error(), true), nil, nil
	}
	format, err := p.formatOrDefault(in.Format)
	if err != nil {
		return textResult(err.Error(), true), nil, nil
	}
	described := p.view.Load().discovery.DescribeIn(in.Names, lang, format)
	text := described.Text()
	known := 0
	for _, entry := range described.Entries {
		if entry.Function != nil {
			known++
		}
	}
	p.srv.opts.Observer.ObserveDescribe(known, len(described.Entries)-known, len(text))
	return textResult(text, false), nil, nil
}

func textResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

// execute answers the execute tool: the reply object goes out as structured content and as
// compact JSON text, for clients that read only one of the two.
func (p *profile) execute(ctx context.Context, _ *mcp.CallToolRequest, in executeInput) (*mcp.CallToolResult, any, error) {
	if attempt, _ := ctx.Value(executeAttemptKey{}).(*executeAttempt); attempt != nil {
		attempt.source = in.requestedSource()
		attempt.script = in.scriptName()
		attempt.classified = true
	}
	if supplied, ok := ctx.Value(suppliedArgumentsKey{}).(json.RawMessage); ok {
		in.Arguments = supplied
	}
	reply := p.runScript(ctx, in)
	text := compactJSON(reply)
	p.srv.opts.Observer.ObserveReply(reply.OK, len(text))
	return textResult(text, !reply.OK), reply, nil
}

// busyRetryAfterMS is how long a script refused as busy is told to wait. The refusal says to retry
// in a few seconds, and 2 seconds is the default queue wait: a slot that stayed taken for that long
// is likely to free soon, and a shorter pause only joins the same crowd again.
const busyRetryAfterMS = 2000

// refusal builds the reply for a script that never started.
func refusal(errType, message string) ExecuteReply {
	info := &ErrorInfo{Type: errType, Message: message, Retry: guidance.ForType(errType), class: classifyType(errType)}
	if errType == ErrTypeBusy {
		info.RetryAfterMS = busyRetryAfterMS
	}
	return ExecuteReply{Logs: []string{}, Calls: []CallInfo{}, Error: info}
}

// scriptRun is the identity of one execute call, as logged.
type scriptRun struct {
	id       string
	language string
	codeHash string
	code     string
	saved    string
	private  bool
	asTool   bool
	// queued is how long the script waited for a slot; zero when it did not wait.
	queued time.Duration
	// written is the size of the script text the model wrote for this call: zero for a saved
	// script, whose text the model did not write.
	written int
	// figures are the sizes and kinds a finished script adds to the value accounting.
	figures scriptFigures
}

// RunScript runs one script in the first profile, by the same path the execute tool takes, and
// returns the reply the tool would. An empty language means the profile's default.
func (s *Server) RunScript(ctx context.Context, language, code string) ExecuteReply {
	return s.profiles[0].runScript(ctx, executeInput{Code: &code, Language: language})
}

// runScript runs one script under the profile's limits and returns the reply. It logs one line
// for the script and one for each call the script made.
func (p *profile) runScript(ctx context.Context, in executeInput) (reply ExecuteReply) {
	s := p.srv
	began := time.Now()
	run := scriptRun{id: newRequestID(), private: in.StoreResult, asTool: in.asTool}
	if in.Code != nil {
		run.written = len(*in.Code)
	}
	if !p.cfg.ResultHandles && !run.private {
		run.language = truncate(in.Language, maxLanguageBytes)
	}
	v := p.view.Load()
	visible := v.visible
	var saved scriptlibrary.Available
	var code string
	var lang catalogue.Language
	var err error
	var operation *observability.Operation
	outcome := "refused"
	defer p.addStatus(&reply)
	defer func() {
		if s.opts.Observer != nil {
			if operation == nil {
				_, operation = s.opts.Observer.StartScript(ctx, p.cfg.Name, run.language)
			}
			operation.End(outcome)
		}
	}()
	scope, scoped := p.handleScope(ctx)
	if run.private && !scoped {
		return p.refuse(run, began, errTypeHandleUnavailable, "result handles are unavailable for this connection")
	}
	switch {
	case in.Script != nil && in.Code == nil && in.Language == "":
		var ok bool
		saved, ok = v.scripts[*in.Script]
		if !ok {
			message := "saved script is unavailable in this profile; use search"
			if in.asTool {
				run.saved = *in.Script
				message = "saved script tool is unavailable; refresh the tool list"
			} else if !scriptlibrary.ValidName(*in.Script) {
				message = scriptNotANameMessage
			}
			return p.refuse(run, began, errTypeScriptHidden, message)
		}
		if !run.private {
			defer func() { reply.Script = &ScriptRevision{Name: saved.Entry.Name, SHA256: saved.Entry.SHA256} }()
		}
		lang, visible = catalogue.TypeScript, saved.Allowed
		run.saved = saved.Entry.Name
		run.language, run.codeHash, run.code = string(lang), saved.Entry.SHA256, saved.Entry.SourceCode()
		code, err = saved.Entry.Bind(in.Arguments)
		if err != nil {
			return p.refuse(run, began, errTypeScriptArgs, err.Error())
		}
	case in.Code != nil && in.Script == nil && in.Arguments == nil:
		code = *in.Code
		run.code, run.codeHash = code, hashCode(code)
		lang, err = p.languageOrDefault(in.Language)
		if err != nil {
			return p.refuse(run, began, ErrTypeUnsupportedLanguage, err.Error())
		}
	case in.Script != nil && in.Code == nil && !scriptlibrary.ValidName(*in.Script):
		// Code sent in `script` with a `language`: the general message would not say what is wrong.
		return p.refuse(run, began, errTypeInvalidExecute, scriptNotANameMessage)
	default:
		return p.refuse(run, began, errTypeInvalidExecute, "supply code with optional language, or script with arguments")
	}
	run.language = string(lang)
	if s.opts.Observer != nil {
		ctx, operation = s.opts.Observer.StartScript(ctx, p.cfg.Name, run.language)
	}
	if !s.beginScript() {
		return p.refuse(run, began, ErrTypeShuttingDown, "the server is shutting down and starts no new scripts")
	}
	defer s.endScript()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.killCtx, cancel)()
	if request := requestContext(ctx); request != nil {
		// The client went away, so nobody can read the reply: end the script, or stop waiting
		// for a slot, and free what it holds.
		defer context.AfterFunc(request, cancel)()
	}
	// The wait for a slot is not part of the script's wall_time: the runner starts that clock
	// when the script starts.
	grant := s.admit.acquire(runCtx, &p.slots)
	if grant.refusal == nil && s.killCtx.Err() != nil {
		// A kill that raced the grant: the script would only be canceled the moment it started.
		grant.release()
		grant.release, grant.refusal = nil, &slotRefusal{kind: refusedShutdown}
	}
	run.queued = grant.waited
	p.recordAdmission(grant)
	if grant.refusal != nil {
		errType, message := p.slotRefusalReply(grant.refusal)
		if errType == runner.ErrTypeCanceled {
			outcome = errType
		}
		return p.refuse(run, began, errType, message)
	}
	defer grant.release()

	var trackIDs *catalogue.Catalogue
	if !p.cfg.DisableNextStepHints && !run.private && in.Arguments == nil {
		trackIDs = visible
	}
	calls := newCallTracker(s.opts.DebugPayloads, trackIDs)
	reads := &handleReads{}
	dispatchLogger := p.logger
	if p.cfg.ResultHandles {
		// A private value read inside the script can become an upstream argument.
		// Its failure is still counted. The remote error body may repeat the argument.
		dispatchLogger = nil
	}
	handler := calls.wrap(dispatch.New(visible, s.opts.Caller, dispatchLogger), visible)
	handler = calls.guard(p, visible, run.saved, handler)
	functions := visible.Names()
	handleRead := in.Script == nil && scoped && v.handleRead
	if handleRead {
		handler = p.withHandleRead(scope, reads, handler)
		functions = append(functions, readHandleFunction)
	}
	handler = p.refreshOnUnknownTool(handler)
	handler = p.observeCalls(run.language, handler)
	executor := s.opts.Executor
	var sampled *sample
	// Only a script a model wrote, in a view that cannot write and keeps no private values, is
	// sampled: its recording can be replayed and holds nothing the logs must not.
	if s.sampler != nil && in.Script == nil && !scoped && !p.cfg.ResultHandles && readOnly(visible) {
		if sampled = s.sampler.begin(run.id); sampled != nil {
			defer sampled.capture.Close()
			executor = sampled.capture.Wrap(executor)
		}
	}
	req := runner.Request{
		Language:  runnerLanguage(lang),
		Code:      code,
		Functions: functions,
		Limits:    p.cfg.Limits,
		Handler:   handler,
		// The runner adds it to each failed call that a pause cures, so a script sees it too.
		RetryAfter: s.opts.RetryAfter,
	}
	dispatched := time.Now()
	res, err := executor.Execute(runCtx, req)
	if err != nil {
		outcome = ErrTypeUnavailable
		if remote.IsAuthRefusal(err) {
			p.logRefusal(run, began, outcome)
			failed := refusal(outcome, "the runner refused the shared secret; configure the same runner secret on the dispatcher and runner service")
			failed.Error.Retry = guidance.RetryNo
			return failed
		}
		var ceiling *remote.CeilingError
		if errors.As(err, &ceiling) {
			outcome = runner.ErrTypeLimitExceeded
			return p.refuse(run, began, outcome, ceiling.Error())
		}
		if !p.cfg.ResultHandles {
			p.logger.Error("script could not be run", logKeyRequestID, run.id, "error", err)
		}
		if calls.attemptedWrite() {
			reply = p.refuse(run, began, ErrTypeUnavailable, "the runner did not return the script's result")
			reply.Error.Hint = writeRetryAdvice
			return reply
		}
		return p.refuse(run, began, ErrTypeUnavailable, "the server could not start the script runner")
	}
	if in.Script != nil {
		checkSavedResult(saved.Entry, &res)
	}
	omittedRefusals := calls.markRefused(&res)
	reply, infos := buildReply(res, calls, repairRun{language: lang, code: run.code, visible: visible, scripts: v.scripts, limits: p.cfg.Limits.WithDefaults()})
	outcome, resultBytes := scriptOutcome(res), len(res.Value)
	placeholders, noReturn := 0, false
	otherWarnings := 0
	if res.OK && !run.private {
		reply.Warnings, placeholders = placeholderWarnings(lang, res.Value)
		if warning := unsafeIntegerWarning(lang, res.Value); warning != "" {
			reply.Warnings = append(reply.Warnings, warning)
			otherWarnings++
		}
		if in.Script == nil {
			var warning string
			warning, noReturn = calls.nullResultWarning(lang, run.code, res, visible)
			if warning != "" {
				reply.Warnings = append(reply.Warnings, warning)
				if !noReturn {
					otherWarnings++
				}
			}
		}
		if !reply.ResultTruncated && !reply.LogsTruncated {
			reply.Logs = dropLoggedResult(reply.Logs, reply.Result)
		}
	}
	if run.private {
		reply = p.storedResult(scope, reads, res)
		resultBytes = 0
		if reply.Handle != nil {
			resultBytes = len(compactJSON(reply.Handle))
		} else {
			outcome = reply.Error.Type
			if calls.mayHaveAttemptedWrite(res, visible) {
				reply.Error.Hint = writeRetryAdvice
			}
		}
	}
	if !runnerRefusedCode(req, res) {
		reply.ReadAt = dispatched.UTC().Format(time.RFC3339)
	}
	reply.OldestHandleStoredAt = reads.replyValue()
	if trackIDs != nil && reply.OldestHandleStoredAt == "" {
		reply.NextStepHints = nextStepHints(reply, infos, v.visible, lang)
	}
	counted := res
	counted.OmittedCalls -= omittedRefusals
	if omittedRefusals > 0 && counted.OmittedCalls == 0 {
		counted.OmittedCallErrorFunctions = nil
	}
	if attempt, _ := ctx.Value(executeAttemptKey{}).(*executeAttempt); attempt != nil && reply.OK {
		attempt.result = successfulRunResult(counted, handleRead)
	}
	if sampled != nil && res.OK {
		s.sampler.keep(sampled, run.id, lang, code)
	}
	run.figures = scriptFigures{warnings: warningKinds(placeholders, noReturn, otherWarnings), errorKind: errorKind(reply.Error)}
	run.figures.value, run.figures.calls = accountScript(counted, resultBytes)
	run.figures.omitted = res.OmittedCalls
	p.logScript(run, began, res, len(infos), resultBytes, placeholders, outcome)
	p.logCalls(run, visible, infos)
	p.recordScript(run, run.figures, reply.OK)
	return reply
}

// runnerRefusedCode checks the request because a running script can throw an error with the
// same name as the runner's code validation errors.
func runnerRefusedCode(req runner.Request, res runner.Result) bool {
	if res.Error == nil {
		return false
	}
	switch res.Error.Type {
	case runner.ErrTypeCodeTooLarge, runner.ErrTypeInvalidCode:
		_, rejected, _ := runner.Precheck(req)
		return rejected
	default:
		return false
	}
}

// slotRefusalReply says what a script that got no slot is told: an error type and a message. A
// message names what happened and what to do, and nothing from the script or the upstream.
func (p *profile) slotRefusalReply(r *slotRefusal) (errType, message string) {
	whose := ""
	if r.profileCap {
		whose = " of this profile"
	}
	switch r.kind {
	case refusedShutdown:
		return ErrTypeShuttingDown, "the server is shutting down and starts no new scripts"
	case refusedCanceled:
		if p.srv.killCtx.Err() != nil {
			return ErrTypeShuttingDown, "the server is shutting down and starts no new scripts"
		}
		return runner.ErrTypeCanceled, "the request ended while the script waited for a free slot, so it did not start"
	case refusedQueueFull:
		return ErrTypeBusy, fmt.Sprintf("busy: all %d script slots%s are in use and %d scripts are already waiting for one, which is the queue limit; retry in a few seconds",
			r.slots, whose, r.queueLimit)
	case refusedTimeout:
		return ErrTypeBusy, fmt.Sprintf("busy: all %d script slots%s stayed busy for %s, so the script did not start; retry in a few seconds",
			r.slots, whose, r.wait)
	case refusedBusy:
		fallthrough
	default:
		if r.profileCap {
			return ErrTypeBusy, fmt.Sprintf("busy: %d scripts of this profile are already running, which is its limit; retry in a few seconds", r.slots)
		}
		return ErrTypeBusy, fmt.Sprintf("busy: %d scripts are already running, which is the limit; retry in a few seconds", r.slots)
	}
}

// recordAdmission measures the wait for a slot and counts a refusal as busy.
func (p *profile) recordAdmission(g slotGrant) {
	observer := p.srv.opts.Observer
	if observer == nil {
		return
	}
	if g.queued {
		observer.ObserveQueueWait(p.cfg.Name, queueResult(g), g.waited)
	}
	if g.refusal == nil {
		return
	}
	switch g.refusal.kind {
	case refusedBusy:
		observer.CountBusy(p.cfg.Name, observability.BusyNoQueue)
	case refusedQueueFull:
		observer.CountBusy(p.cfg.Name, observability.BusyQueueFull)
	case refusedTimeout:
		observer.CountBusy(p.cfg.Name, observability.BusyQueueTimeout)
	case refusedCanceled, refusedShutdown:
		// Not a busy refusal: the script's caller or the server ended the wait.
	}
}

// queueResult names how a script's wait in the queue ended, for the metric.
func queueResult(g slotGrant) string {
	if g.refusal == nil {
		return observability.QueueGranted
	}
	switch g.refusal.kind {
	case refusedTimeout:
		return observability.QueueTimeout
	case refusedCanceled:
		return observability.QueueCanceled
	case refusedShutdown:
		return observability.QueueShutdown
	case refusedBusy, refusedQueueFull:
		// These never enter the queue.
	}
	return ""
}

// observeCalls measures calls that reached the broker after the runner's argument checks.
func (p *profile) observeCalls(language string, handler runner.CallHandler) runner.CallHandler {
	observer := p.srv.opts.Observer
	if observer == nil {
		return handler
	}
	return func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		ctx, operation := observer.StartCall(ctx, p.cfg.Name, language)
		value, err := handler(ctx, seq, name, args)
		outcome := callOutcome(err)
		operation.End(outcome)
		if outcome != string(guidance.KindRefused) {
			p.countFunctionCall(name, outcome)
		}
		return value, err
	}
}

// callOutcome names how a call ended, for the metrics: ok, the guidance kind of an upstream failure,
// or canceled when its caller left. A failure of no known kind is "error".
func callOutcome(err error) string {
	switch {
	case err == nil:
		return outcomeOK
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, upstream.ErrTimeout):
		return string(guidance.KindTimeout)
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if info, ok := guidance.Of(err); ok && info.Kind != "" {
		return string(info.Kind)
	}
	if errors.Is(err, upstream.ErrUnavailable) {
		return string(guidance.KindUnavailable)
	}
	return "error"
}

// refuse logs a script that did not start and returns its reply.
func (p *profile) refuse(run scriptRun, began time.Time, errType, message string) ExecuteReply {
	p.logRefusal(run, began, errType)
	// These refusals describe connection, argument schema or configured limits before any script runs.
	if run.private && errType != errTypeHandleUnavailable && errType != errTypeScriptArgs && errType != runner.ErrTypeLimitExceeded {
		message = privateRunFailure
	}
	reply := refusal(errType, message)
	if wait := p.srv.opts.RetryAfter; errType == ErrTypeUnavailable && wait > 0 {
		// The server's own unavailable is a state that passes, like an upstream that is down, so it
		// carries the same wait and a hint that names it.
		reply.Error.RetryAfterMS = wait.Milliseconds()
		reply.Error.Hint = unavailableHint(reply.Error.RetryAfterMS)
	}
	return reply
}

func (p *profile) logRefusal(run scriptRun, began time.Time, errType string) {
	attrs := []any{logKeyRequestID, run.id, logKeyLanguage, run.language, "code_sha256", run.codeHash,
		logKeyDuration, ms(time.Since(began)), logKeyQueued, ms(run.queued), logKeyOutcome, errType, "calls", 0, "result_bytes", 0,
		"result_truncated", false, "logs_truncated", false, "code_bytes", run.written, "error_kind", classifyType(errType)}
	p.logger.Info("script", run.logIdentity(attrs)...)
	p.recordRefusal(run, errType)
}

// callRow is one call summary joined with the origin of its result.
type callRow struct {
	summary runner.CallSummary
	entry   *callEntry
}

// buildReply turns the runner's result into the reply and the rows the call log needs. run says
// what a failed script's error needs to know about the run; buildReply fills in its calls.
func buildReply(res runner.Result, calls *callTracker, run repairRun) (ExecuteReply, []callRow) {
	reply := ExecuteReply{
		OK: res.OK, Result: res.Value, Logs: res.Logs, Calls: make([]CallInfo, 0, len(res.Calls)),
		ResultTruncated: res.ResultTruncated, LogsTruncated: res.LogsTruncated, CallsOmitted: res.OmittedCalls,
	}
	if reply.Logs == nil {
		reply.Logs = []string{}
	}
	rows := make([]callRow, 0, len(res.Calls))
	run.calls, run.omittedCalls, run.textResults = res.Calls, res.OmittedCalls, map[string]bool{}
	for _, c := range res.Calls {
		row := callRow{summary: c}
		// A call the runner refused never reached the handler: it has no sequence number and no origin.
		if c.Seq > 0 {
			row.entry = calls.entry(c.Seq)
		}
		info := CallInfo{Name: c.Name, DurationMS: roundMS(c.DurationMS), Bytes: c.Bytes, Outcome: string(c.Outcome)}
		if row.entry != nil {
			info.Origin = row.entry.origin
			if row.entry.attempts > 1 {
				info.Attempts = row.entry.attempts
			}
			run.textResults[c.Name] = run.textResults[c.Name] || row.entry.text
		}
		reply.Calls = append(reply.Calls, info)
		rows = append(rows, row)
	}
	if res.Error != nil {
		run.writeAttempted = calls.mayHaveAttemptedWrite(res, run.visible)
		reply.Error = explainError(res.Error, run)
	}
	return reply, rows
}

// logScript writes the one line for a finished script. placeholders counts the placeholder text
// found in the result; a stored result is not read, so its count is zero.
func (p *profile) logScript(run scriptRun, began time.Time, res runner.Result, calls, resultBytes, placeholders int, outcome string) {
	attrs := []any{logKeyRequestID, run.id, logKeyLanguage, run.language, "code_sha256", run.codeHash,
		logKeyDuration, ms(time.Since(began)), logKeyQueued, ms(run.queued), logKeyOutcome, outcome, "calls", calls + res.OmittedCalls,
		"result_bytes", resultBytes, "result_truncated", res.ResultTruncated, "logs_truncated", res.LogsTruncated,
		"result_placeholders", placeholders}
	attrs = append(attrs, run.figures.logAttrs(run.written)...)
	if p.srv.opts.DebugPayloads {
		attrs = append(attrs, "code", truncate(run.code, maxDebugBytes))
	}
	level := slog.LevelInfo
	if res.Error != nil && res.Error.Type == runner.ErrTypeRunnerDied {
		level = slog.LevelWarn
	}
	p.logger.Log(context.Background(), level, "script", run.logIdentity(attrs)...)
}

func (r scriptRun) logIdentity(attrs []any) []any {
	if r.saved != "" {
		attrs = append(attrs, "saved_script", r.saved)
	}
	if r.asTool {
		attrs = append(attrs, "script_tool", true)
	}
	return attrs
}

// scriptOutcome names how a script ended, from a fixed vocabulary.
func scriptOutcome(res runner.Result) string {
	if res.OK {
		return outcomeOK
	}
	if res.Error == nil {
		return outcomeScriptError
	}
	switch res.Error.Type {
	case errTypeScriptResult:
		return errTypeScriptResult
	case runner.ErrTypeTimeout, runner.ErrTypeRunnerDied, runner.ErrTypeCodeTooLarge,
		runner.ErrTypeInvalidCode, runner.ErrTypeInvalidResult, runner.ErrTypeCanceled:
		return res.Error.Type
	}
	return outcomeScriptError
}

// logCalls writes one line for each call the script made. A call the runner refused, which is
// what a forged call to a hidden function is, is logged as a warning.
func (p *profile) logCalls(run scriptRun, visible *catalogue.Catalogue, rows []callRow) {
	for _, row := range rows {
		c := row.summary
		function, tool, payloadBytes := c.Name, toolOf(visible, c.Name), c.Bytes
		if p.cfg.ResultHandles {
			switch {
			case function == readHandleFunction:
				payloadBytes = 0 // local JSON was already retained by the server
			case tool == "":
				function = "unavailable" // an arbitrary refused name can contain private data
			}
		}
		attrs := []any{"request_id", run.id, "function", function, "tool", tool,
			logKeyDuration, roundMS(c.DurationMS), "bytes", payloadBytes, logKeyOutcome, string(c.Outcome)}
		if p.cfg.ResultHandles && function == readHandleFunction && c.Outcome == runner.OutcomeOK {
			// This origin joins each local call to the accounting row without revealing its handle ID.
			attrs = append(attrs, "origin", fmt.Sprintf("result-store/%s#%d", readHandleFunction, c.Seq))
		}
		if row.entry != nil {
			attrs = append(attrs, "origin", row.entry.origin, "attempts", row.entry.attempts)
			if p.srv.opts.DebugPayloads {
				attrs = append(attrs, "args", truncate(string(row.entry.args), maxDebugBytes), "result", truncate(string(row.entry.value), maxDebugBytes))
			}
		}
		level := slog.LevelInfo
		if c.Outcome == runner.OutcomeRefused {
			level = slog.LevelWarn
		}
		p.logger.Log(context.Background(), level, "call", attrs...)
	}
}

// toolOf returns the upstream tool behind a function, or "" for a name the view does not hold.
func toolOf(visible *catalogue.Catalogue, function string) string {
	if fn, ok := visible.Lookup(function); ok {
		return fn.Tool
	}
	return ""
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// newRequestID returns a short random id that ties a script's log lines together.
func newRequestID() string {
	var b [8]byte
	// rand.Read does not fail: since Go 1.24 it crashes the program instead of returning an error.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// compactJSON writes v as one line of JSON without HTML escaping, which would turn "->" into
// "->" and cost a model tokens for nothing. A value that cannot be encoded is a bug in this
// package, so it is reported as the text of a failed reply.
func compactJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return `{"ok":false,"result":null,"logs":[],"error":{"type":"unavailable","message":"the reply could not be encoded"},"calls":[]}`
	}
	return string(bytes.TrimRight(buf.Bytes(), "\n"))
}

func ms(d time.Duration) float64 { return roundMS(float64(d.Microseconds()) / 1000) }

// roundMS keeps one decimal, which is enough to tell calls apart and keeps the reply short.
func roundMS(v float64) float64 { return math.Round(v*10) / 10 }

// truncate cuts s to at most n bytes on a rune boundary and marks the cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + "...[cut]"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
