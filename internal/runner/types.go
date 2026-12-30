// Package runner executes one model-written script per call in a fresh, short-lived process
// and brokers the script's function calls back to the caller.
//
// Two engines run scripts. Deno runs TypeScript and JavaScript; Monty, hosted by a small Python
// program, runs Python. They differ only in how the process is started: the Supervisor, the
// limits, the frame protocol and the accounting are shared.
//
// The script contract is stable. Functions have sanitized names ([a-z0-9_], starting with a
// letter or underscore). In TypeScript and JavaScript they are bare async globals taking one
// object argument; the script body runs as the body of an async function, so top-level await and
// return work, and the returned value is the result; console output is captured as logs. In
// Python they are bare async functions called with keyword arguments, which arrive as that one
// object; the script is a sequence of statements with top-level await, its result is the value of
// its final expression (a top-level return also works), and print output is captured as logs.
// Either way the logs never mix with the result.
//
// The Supervisor owns every limit. The runner process is untrusted once the script starts: the
// supervisor enforces its own wall-clock deadline, kills the whole process group, and treats
// everything on the runner's stdout as data that must prove itself with a per-execution nonce.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

// Language names a script language. TypeScript and JavaScript run on Deno, Python on Monty.
type Language string

// Supported script languages.
const (
	TypeScript Language = "typescript"
	JavaScript Language = "javascript"
	Python     Language = "python"
)

// Error types the supervisor itself reports. Any other ErrorInfo.Type is the name of an error
// the script threw (TypeError, SyntaxError, a custom name).
const (
	// ErrTypeTimeout: the script outlived the wall-clock limit.
	ErrTypeTimeout = "timeout"
	// ErrTypeRunnerDied: the runner exited, crashed or was killed without a valid reply.
	ErrTypeRunnerDied = "runner_died"
	// ErrTypeCodeTooLarge: the code exceeds the size limit; nothing was run.
	ErrTypeCodeTooLarge = "code_too_large"
	// ErrTypeInvalidCode: the code is not valid UTF-8 text; nothing was run.
	ErrTypeInvalidCode = "invalid_code"
	// ErrTypeInvalidResult: the script's return value could not be read as JSON.
	ErrTypeInvalidResult = "invalid_result"
	// ErrTypeLimitExceeded: the script had too many calls refused, or asked for more than its runner
	// service allows.
	ErrTypeLimitExceeded = "limit_exceeded"
	// ErrTypeCanceled: the caller's context ended before the script did.
	ErrTypeCanceled = "canceled"
	// ErrTypeUnsupportedFeature: a Python script used something the Monty interpreter does not
	// have (a statement, a builtin, a library module). The message names it and, where known,
	// says what to write instead.
	ErrTypeUnsupportedFeature = "unsupported_feature"
)

// CallOutcome says how one function call ended.
type CallOutcome string

// Call outcomes.
const (
	// OutcomeOK: the handler returned a result.
	OutcomeOK CallOutcome = "ok"
	// OutcomeError: the handler returned an error.
	OutcomeError CallOutcome = "error"
	// OutcomeTimeout: the call exceeded the per-call timeout.
	OutcomeTimeout CallOutcome = "timeout"
	// OutcomeRefused: the supervisor refused the call without running the handler.
	OutcomeRefused CallOutcome = "refused"
	// OutcomeInterrupted: the script ended or was killed while the call was in flight.
	OutcomeInterrupted CallOutcome = "interrupted"
)

// ErrInvalidRequest marks a request the caller must fix before anything can run.
var ErrInvalidRequest = errors.New("invalid request")

// CallHandler performs one function call on the script's behalf. It must return when ctx ends:
// the supervisor cancels ctx at the per-call timeout and when the script finishes, and waits for
// the handler before it returns. The result must be a JSON value; nil is sent as null. An error's
// text is shown to the script, so it must be written for the model and carry no secret. An error
// made with guidance.Wrap also gives the script its kind and whether a retry can help; the
// summary of the call records the same.
//
// seq numbers the calls of one run in the order they started, from 1, and counts only calls the
// supervisor let through: a refused call has none. The same number is CallSummary.Seq, so a
// caller that records something per call can join its records to the summary exactly, however
// the handlers happen to be scheduled.
type CallHandler func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error)

// Request describes one script to run.
type Request struct {
	Language Language
	Code     string
	// Functions are the names the script may call. Each becomes a global async function.
	Functions []string
	// Limits holds the per-run limits; a zero field takes its documented default.
	Limits Limits
	// Handler serves the calls. It may be nil only when Functions is empty.
	Handler CallHandler
	// RetryAfter is the wait a script is told when a call failed because its upstream could not
	// be reached or did not answer in time and a retry can help. Zero tells it nothing; the most
	// is MaxRetryAfter. A failure that carries a wait of its own keeps it.
	RetryAfter time.Duration
}

// Result is the outcome of one script, shaped for the model. A failed script is an ordinary
// result with OK false; Execute returns a Go error only when nothing could be attempted.
type Result struct {
	OK bool `json:"ok"`
	// Value is the script's return value as JSON. When ResultTruncated is set it is instead a
	// JSON string holding the first bytes of the serialized value, because a cut-off JSON
	// document would not parse.
	Value           json.RawMessage `json:"result"`
	ResultTruncated bool            `json:"result_truncated"`
	// Logs holds one entry per console call (TypeScript, JavaScript) or per printed line
	// (Python). Warnings and errors carry a "[warn] " or "[error] " prefix; Python's stderr
	// carries "[error] ".
	Logs          []string `json:"logs"`
	LogsTruncated bool     `json:"logs_truncated"`
	// Error is set when OK is false.
	Error *ErrorInfo `json:"error"`
	// Calls lists the function calls in the order they started. A call attempted after the
	// summary reached its size cap is counted in OmittedCalls instead.
	Calls        []CallSummary `json:"calls"`
	OmittedCalls int           `json:"omitted_calls,omitempty"`
	// OmittedCallErrorFunctions lists the distinct allowed functions with at least one failed
	// or interrupted call beyond the summary cap. It travels with results from a remote runner.
	OmittedCallErrorFunctions []string `json:"omitted_call_error_functions,omitempty"`
	// OmittedCallErrorsComplete confirms coverage beyond the summary cap even when there were
	// no failures to list. Without the field, omitted calls have unknown outcomes.
	OmittedCallErrorsComplete bool `json:"omitted_call_errors_complete,omitempty"`
	// Rounds is how many groups of calls the script made: calls that overlapped in time share a
	// round, and a call that started after every earlier one had ended opens the next. A model
	// using plain tool calling would have needed one turn per round. It counts omitted calls too,
	// and is 0 when there were no calls or the service omitted the field.
	Rounds int `json:"rounds,omitempty"`
	// IgnoredLines counts runner output lines that were not valid frames with the right nonce,
	// which means the script wrote to the process's stdout.
	IgnoredLines int `json:"ignored_output_lines"`
	// StartupMS is the time from starting the process to the runner being ready; DurationMS is
	// the time the script ran after that.
	StartupMS  float64 `json:"startup_ms"`
	DurationMS float64 `json:"duration_ms"`
	// canceledByCaller is local supervisor state. Script errors and wire replies cannot set it.
	canceledByCaller bool
}

// CanceledByCaller reports whether the local supervisor ended the run on its caller's context.
func (r Result) CanceledByCaller() bool { return r.canceledByCaller }

// ErrorInfo describes why a script failed.
type ErrorInfo struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	// Line is the 1-based line in the script, or 0 when it is not known.
	Line int `json:"line,omitempty"`
}

// CallSummary records one function call. Bytes is the size of the result handed to the script.
// Seq is the number the handler received for the call; it is 0 for a call that was refused.
type CallSummary struct {
	Name string `json:"name"`
	Seq  int    `json:"seq,omitempty"`
	// Round is the round the call belongs to, from 1; see Result.Rounds. It is 0 for a refused call
	// or when the service omitted the field.
	Round      int         `json:"round,omitempty"`
	DurationMS float64     `json:"duration_ms"`
	Bytes      int         `json:"bytes"`
	Outcome    CallOutcome `json:"outcome"`
	// Error is the text the script received as the call's exception, cut to the size the script
	// saw. It is empty for a call that succeeded or was interrupted. A caller can match it against
	// a script's error message to learn which call the script's failure came from. It is
	// upstream-controlled text: treat it as data and never put it in a reply unfiltered.
	Error string `json:"error,omitempty"`
	// Info is how the call failed and whether a retry can help, as the script was told. It is zero
	// for successful calls and for failures with no guidance in the summary.
	guidance.Info
}

var functionNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// reservedNames cannot be declared as a constant inside a strict-mode function, or would clash
// with the runner's own names. Names starting with two underscores are reserved separately.
var reservedNames = map[string]bool{
	"arguments": true, "await": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "debugger": true, "default": true, "delete": true, "do": true,
	"else": true, "enum": true, "eval": true, "export": true, "extends": true, "false": true,
	"finally": true, "for": true, "function": true, "if": true, "implements": true, "import": true,
	"in": true, "instanceof": true, "interface": true, "let": true, "new": true, "null": true,
	"package": true, "private": true, "protected": true, "public": true, "return": true,
	"static": true, "super": true, "switch": true, "this": true, "throw": true, "true": true,
	"try": true, "typeof": true, "var": true, "void": true, "while": true, "with": true, "yield": true,
}

// ValidateFunctionName reports why name cannot be a callable function, or nil.
func ValidateFunctionName(name string) error {
	switch {
	case !functionNamePattern.MatchString(name):
		return fmt.Errorf("function name %q must match [a-z_][a-z0-9_]*", name)
	case len(name) > maxFunctionNameBytes:
		return fmt.Errorf("function name %q is longer than %d bytes", name, maxFunctionNameBytes)
	case len(name) >= 2 && name[:2] == "__":
		return fmt.Errorf("function name %q must not start with two underscores", name)
	case reservedNames[name]:
		return fmt.Errorf("function name %q is a reserved word", name)
	}
	return nil
}
