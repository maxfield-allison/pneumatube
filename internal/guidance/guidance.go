// Package guidance holds the words that tell a model what to do about a failure: whether the
// same request is worth repeating, and what kind of upstream failure a script's call met.
//
// Every table of those words is in this file, so that the answer to "can a retry help?" has one
// source. The error type of a failed script maps to a Retry through typeRetry; the kind of a
// failed upstream call maps to one through kindRetry. A call error carries its answer as an Info
// from the dispatcher to the runner and into the script.
package guidance

import (
	"errors"
	"time"
)

// ErrCallDeadline is the cancellation cause of a call's own time limit, set by whoever bounds one
// upstream call (context.WithTimeoutCause). It separates that limit, which counts as a timeout of
// the upstream, from the caller going away, which says nothing about it.
var ErrCallDeadline = errors.New("the call's time limit passed")

// Retry says whether repeating the same request can help.
type Retry string

// The three answers.
const (
	// RetryNow: the request never ran and the cause is already gone, so the same request can be
	// sent again at once. No failure the server reports today is proved to be this case: a call
	// that failed on a dropped connection may have run, and a refused slot is still busy.
	RetryNow Retry = "now"
	// RetryLater: waiting can help, because the cause is a state that passes: a busy server, a
	// restarting upstream, a call that was slow.
	RetryLater Retry = "later"
	// RetryNo: the same request fails again, so change it or give up.
	RetryNo Retry = "no"
)

// Kind names how an upstream call failed, as a fixed word.
type Kind string

// The kinds of a failed call. The first six are upstream failures; KindRefused is a call the
// sandbox or the supervisor turned away before it reached the upstream, and is only seen by a
// script, never in the reply's error.
const (
	// KindUnavailable: the upstream could not be reached or the connection broke.
	KindUnavailable Kind = "unavailable"
	// KindTimeout: the call did not finish within its deadline.
	KindTimeout Kind = "timeout"
	// KindTooLarge: the response was larger than the limit.
	KindTooLarge Kind = "too_large"
	// KindRejected: the upstream refused the request at the protocol level.
	KindRejected Kind = "rejected"
	// KindUnauthorized: the upstream refused the credential.
	KindUnauthorized Kind = "unauthorized"
	// KindToolError: the tool ran and reported an error.
	KindToolError Kind = "tool_error"
	// KindRefused: the call was refused locally: the function is not available, its arguments
	// are too large, or the script reached its call limit.
	KindRefused Kind = "refused"
)

// kindRetry is the retry answer for each kind of failed call.
var kindRetry = map[Kind]Retry{
	KindUnavailable:  RetryLater,
	KindTimeout:      RetryLater,
	KindTooLarge:     RetryNo,
	KindRejected:     RetryNo,
	KindUnauthorized: RetryNo,
	KindToolError:    RetryNo,
	KindRefused:      RetryNo,
}

// typeRetry is the retry answer for each error type the server or the runner reports itself. Any
// other type is the name of an error the script threw, which is a script error: the same script
// fails the same way, so the answer is RetryNo.
//
// A test holds this table complete: every declared error type in the server and runner packages
// must be a key here.
var typeRetry = map[string]Retry{
	// The runner's own types.
	"timeout":             RetryNo, // the script outran its wall time; the same script does it again
	"runner_died":         RetryLater,
	"code_too_large":      RetryNo,
	"invalid_code":        RetryNo,
	"invalid_result":      RetryNo,
	"canceled":            RetryNo,
	"unsupported_feature": RetryNo,
	// The server's types.
	"busy":                     RetryLater,
	"shutting_down":            RetryNo, // this server is stopping; another instance may be up, this one is not
	"unsupported_language":     RetryNo,
	"unavailable":              RetryLater,
	"limit_exceeded":           RetryNo, // the script must make fewer refused calls, or the operator raise the runner's ceiling
	"invalid_execute":          RetryNo,
	"script_unavailable":       RetryNo,
	"invalid_script_arguments": RetryNo,
	"invalid_script_result":    RetryNo,
	"handle_unavailable":       RetryNo,
	"handle_storage":           RetryNo,
}

// ForKind returns whether a call that failed this way is worth repeating. An unknown kind is
// RetryNo.
func ForKind(k Kind) Retry {
	if r, ok := kindRetry[k]; ok {
		return r
	}
	return RetryNo
}

// ForType returns whether a script that ended with this error type is worth running again. A
// type the server and runner do not declare is a script error and is RetryNo.
func ForType(errType string) Retry {
	if r, ok := typeRetry[errType]; ok {
		return r
	}
	return RetryNo
}

// KnownType reports whether the server or runner declares this error type.
func KnownType(errType string) bool {
	_, ok := typeRetry[errType]
	return ok
}

// Info is what a failed call tells a script. A zero Info says nothing.
type Info struct {
	// Kind says how the call failed.
	Kind Kind `json:"kind,omitempty"`
	// Retry says whether the same call is worth repeating.
	Retry Retry `json:"retry,omitempty"`
	// RetryAfterMS is how long to wait before a retry, in milliseconds; zero when unknown.
	RetryAfterMS int64 `json:"retry_after_ms,omitempty"`
}

// IsZero reports whether the Info says nothing.
func (i Info) IsZero() bool { return i == Info{} }

// OfKind returns the Info for a call that failed as k, with the retry answer the table gives.
func OfKind(k Kind) Info { return Info{Kind: k, Retry: ForKind(k)} }

// WaitsBeforeRetry reports whether a pause before the retry is what cures this failure: an
// upstream that could not be reached or did not answer in time, which the answer says is worth
// repeating later. A failure that carries a wait of its own is not changed by WithWait.
func (i Info) WaitsBeforeRetry() bool {
	return i.Retry == RetryLater && (i.Kind == KindUnavailable || i.Kind == KindTimeout)
}

// WithWait returns i with RetryAfterMS set to wait, rounded down to whole milliseconds, when the
// failure is one a pause cures and has no wait of its own. A wait under a millisecond sets none.
func (i Info) WithWait(wait time.Duration) Info {
	if i.RetryAfterMS == 0 && i.WaitsBeforeRetry() {
		i.RetryAfterMS = wait.Milliseconds()
	}
	return i
}

// Error is an error that carries an Info beside its text. The text is unchanged, so a script
// sees the message it always saw.
type Error struct {
	Err  error
	Info Info
}

// Error returns the wrapped error's text.
func (e *Error) Error() string { return e.Err.Error() }

// Unwrap lets errors.Is and errors.As see the wrapped error.
func (e *Error) Unwrap() error { return e.Err }

// Wrap returns err with info attached. A zero info returns err unchanged.
func Wrap(err error, info Info) error {
	if err == nil || info.IsZero() {
		return err
	}
	return &Error{Err: err, Info: info}
}

// Of returns the Info an error carries, and false when it carries none.
func Of(err error) (Info, bool) {
	var carrier *Error
	if errors.As(err, &carrier) {
		return carrier.Info, true
	}
	return Info{}, false
}
