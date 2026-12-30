package runner

import (
	"fmt"
	"time"
)

// Default limits. Each applies when the matching Limits field is zero.
const (
	// DefaultWallTime bounds how long a script may run, from the moment the runner is ready.
	DefaultWallTime = 10 * time.Second
	// DefaultCallTimeout bounds one function call.
	DefaultCallTimeout = 5 * time.Second
	// DefaultMaxCalls bounds the function calls one script may make.
	DefaultMaxCalls = 50
	// DefaultMaxParallelCalls bounds the function calls of one script that are with the upstream
	// at once. A script that starts more has the rest wait their turn, and the wait does not count
	// against DefaultCallTimeout.
	DefaultMaxParallelCalls = 8
	// DefaultMaxCodeBytes bounds the size of the script text.
	DefaultMaxCodeBytes = 64 << 10
	// DefaultMaxResultBytes bounds the serialized return value; more is truncated and flagged.
	DefaultMaxResultBytes = 32 << 10
	// DefaultMaxLogBytes bounds the captured console output; more is dropped and flagged.
	DefaultMaxLogBytes = 16 << 10
	// DefaultMaxHeapMiB is the cap on the interpreter's heap. For Deno it is the V8 old-space
	// cap, which is best effort: it does not cover memory outside the V8 heap, and a breach
	// ends the runner. For Python it is Monty's memory limit, which ends the script with a
	// MemoryError. The container is the real memory bound either way.
	DefaultMaxHeapMiB = 256
)

// MaxRetryAfter is the longest wait a request may tell a script to take before it retries a call.
const MaxRetryAfter = 5 * time.Minute

// Fixed bounds that a caller serving calls over a network must size its frames for.
const (
	// MaxCallArgsBytes bounds the JSON arguments of one call.
	MaxCallArgsBytes = 1 << 20
	// MaxCallResultBytes bounds the result of one call before it is handed to the script.
	MaxCallResultBytes = 4 << 20
	// MaxOutputLimitBytes is the largest value Limits.MaxResultBytes and Limits.MaxLogBytes may
	// take. The supervisor sizes the line bound of the runner's stdout from them, so an unbounded
	// value could wrap that arithmetic or make a line buffer unreasonably large.
	MaxOutputLimitBytes = 16 << 20
	// MaxParallelCallsLimit is the largest per-script parallel call limit accepted by the dispatcher.
	MaxParallelCallsLimit = 1000
	// MaxRefusedCalls bounds the number of refused calls answered before a run is stopped.
	MaxRefusedCalls = 1000
)

const (
	// startupTimeout bounds the time from starting the process to the runner being ready.
	startupTimeout = 15 * time.Second
	// CPython starts a fresh Docker and gVisor workload before any Python code can run.
	cpythonStartupTimeout = 45 * time.Second
	// maxFunctionNameBytes bounds a function name.
	maxFunctionNameBytes = 128
	// maxCallErrorBytes bounds the error text of one failed call shown to the script.
	maxCallErrorBytes = 2000
	// maxSummaryCalls bounds the call summary; further calls are counted in OmittedCalls.
	maxSummaryCalls = 1000
	// stderrTailBytes is how much of the runner's stderr is kept for the debug log.
	stderrTailBytes = 2048
)

// RefusedCallLimit returns the terminal error after the refusal budget has been spent.
func RefusedCallLimit(reason string) *ErrorInfo {
	return &ErrorInfo{
		Type: ErrTypeLimitExceeded,
		Message: fmt.Sprintf("stopped after answering %d refused calls; the next call was refused because %s; fix the call or reduce the number of calls",
			MaxRefusedCalls, reason),
	}
}

// Limits bounds one script run. A zero field means "use the default".
type Limits struct {
	WallTime         time.Duration
	CallTimeout      time.Duration
	MaxCalls         int
	MaxParallelCalls int
	MaxCodeBytes     int
	MaxResultBytes   int
	MaxLogBytes      int
	MaxHeapMiB       int
}

// WithDefaults returns l with every zero or negative field replaced by its default.
func (l Limits) WithDefaults() Limits {
	if l.WallTime <= 0 {
		l.WallTime = DefaultWallTime
	}
	if l.CallTimeout <= 0 {
		l.CallTimeout = DefaultCallTimeout
	}
	if l.MaxCalls <= 0 {
		l.MaxCalls = DefaultMaxCalls
	}
	if l.MaxParallelCalls <= 0 {
		l.MaxParallelCalls = DefaultMaxParallelCalls
	}
	if l.MaxCodeBytes <= 0 {
		l.MaxCodeBytes = DefaultMaxCodeBytes
	}
	if l.MaxResultBytes <= 0 {
		l.MaxResultBytes = DefaultMaxResultBytes
	}
	if l.MaxLogBytes <= 0 {
		l.MaxLogBytes = DefaultMaxLogBytes
	}
	if l.MaxHeapMiB <= 0 {
		l.MaxHeapMiB = DefaultMaxHeapMiB
	}
	return l
}
