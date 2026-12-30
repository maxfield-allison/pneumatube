// Package remote runs scripts in a runner service reached over TCP.
//
// A Service wraps a runner.Executor (in practice the local Supervisor) and serves it to one
// caller at a time per connection. A Client implements runner.Executor by talking to a Service,
// so the dispatcher can run scripts in a local process or in a separate, network-less container
// without any other change.
//
// # Protocol
//
// Newline-delimited JSON over TCP, one connection per execution. Every frame is one JSON object
// on one line, at most MaxFrameBytes long, with a type in "t".
//
// The client opens a connection and sends one request:
//
//	{"t":"execute","v":1,"language":"typescript","code":"...","functions":["a","b"],"limits":{...}}
//
// The language is typescript, javascript or python. A service runs the languages of the engines
// it was started with, and refuses any other with an invalid_request frame that names what it
// does serve.
//
// The service then sends call frames as the script calls functions, and the client answers each
// with a result frame carrying the same id. Calls may overlap, and results may arrive in any order:
//
//	{"t":"call","id":1,"seq":1,"name":"a","args":{...}}
//	{"t":"result","id":1,"ok":true,"value":...}      or   {"t":"result","id":1,"ok":false,"error":"..."}
//
// A failed result may also carry "kind", "retry" and "retry_after_ms", which say how the call
// failed and whether repeating it can help. They are optional and additive, so the protocol
// version stays 1: a service that does not know them ignores them, and a client that does not
// send them leaves the script with the message alone.
//
// The id pairs a call with its result on this connection. The seq is the call's number within the
// execution, from 1 in the order the calls started; the final result's call summary carries the
// same number, so a caller can match what it recorded for a call to the summary exactly.
//
// When a call ends before its result arrives (per-call timeout, or the script finished), the
// service sends {"t":"cancel","id":1} so the client can stop the work. A late result is ignored.
// When the call's own time limit ran out the frame also carries "reason":"call_deadline", so that
// the client can count it against the upstream; any other reason, or none, is a plain stop.
//
// The service ends the exchange with the final result object, then closes the connection:
//
//	{"t":"done","result":{...runner.Result...}}
//
// A request the service cannot start gets {"t":"failed","code":"...","message":"..."} instead,
// with a code of busy, invalid_request, frame_too_large, bad_frame or unavailable.
// A connection that carries {"t":"ping"} is answered with {"t":"pong","languages":[...]}, which
// names the languages the service runs, and closed.
//
// The caller keeps its end of the connection open until it has read the final frame. A
// connection that drops, or a frame that is too long or not valid, kills the running script.
//
// The service holds no upstream credentials and opens no outbound connection. Optional mutual
// authentication precedes the request. The remaining stream is plaintext.
package remote

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// ProtocolVersion is the version a request must carry in "v".
const ProtocolVersion = 1

// Frame types.
const (
	frameExecute = "execute"
	frameCall    = "call"
	frameResult  = "result"
	frameCancel  = "cancel"
	frameDone    = "done"
	frameFailed  = "failed"
	framePing    = "ping"
	framePong    = "pong"
)

// reasonCallDeadline is the reason of a cancel frame sent because the call ran out of time.
const reasonCallDeadline = "call_deadline"

// Codes of a failed frame.
const (
	codeBusy          = "busy"
	codeCeiling       = "limit_exceeded"
	codeInvalid       = "invalid_request"
	codeFrameTooLarge = "frame_too_large"
	codeBadFrame      = "bad_frame"
	codeUnavailable   = "unavailable"
)

const (
	// DefaultMaxFrameBytes bounds one frame in either direction.
	DefaultMaxFrameBytes = 8 << 20
	// frameSlackBytes covers the envelope around the largest value a frame carries.
	frameSlackBytes = 64 << 10
	// MinFrameBytes is the smallest frame bound that still carries the largest call result.
	MinFrameBytes = runner.MaxCallResultBytes + frameSlackBytes
	// writeTimeout bounds one frame write, so a peer that stops reading cannot hold a goroutine.
	writeTimeout = 10 * time.Second
	// lineBufferBytes is the read buffer of a frame reader.
	lineBufferBytes = 64 << 10
)

// errFrameTooLarge means a frame was longer than the bound.
var errFrameTooLarge = errors.New("frame too large")

// wireLimits is runner.Limits on the wire. Durations are milliseconds.
type wireLimits struct {
	WallTimeMS       int64 `json:"wall_time_ms"`
	CallTimeoutMS    int64 `json:"call_timeout_ms"`
	MaxCalls         int   `json:"max_calls"`
	MaxParallelCalls int   `json:"max_parallel_calls"`
	MaxCodeBytes     int   `json:"max_code_bytes"`
	MaxResultBytes   int   `json:"max_result_bytes"`
	MaxLogBytes      int   `json:"max_log_bytes"`
	MaxHeapMiB       int   `json:"max_heap_mib"`
}

func toWire(l runner.Limits) wireLimits {
	return wireLimits{
		WallTimeMS: l.WallTime.Milliseconds(), CallTimeoutMS: l.CallTimeout.Milliseconds(),
		MaxCalls: l.MaxCalls, MaxParallelCalls: l.MaxParallelCalls, MaxCodeBytes: l.MaxCodeBytes,
		MaxResultBytes: l.MaxResultBytes, MaxLogBytes: l.MaxLogBytes, MaxHeapMiB: l.MaxHeapMiB,
	}
}

func (w wireLimits) toLimits() runner.Limits {
	return runner.Limits{
		WallTime: time.Duration(w.WallTimeMS) * time.Millisecond, CallTimeout: time.Duration(w.CallTimeoutMS) * time.Millisecond,
		MaxCalls: w.MaxCalls, MaxParallelCalls: w.MaxParallelCalls, MaxCodeBytes: w.MaxCodeBytes,
		MaxResultBytes: w.MaxResultBytes, MaxLogBytes: w.MaxLogBytes, MaxHeapMiB: w.MaxHeapMiB,
	}
}

// clientFrame is a frame the client sends. Only the fields of its type are meaningful.
type clientFrame struct {
	Type      string          `json:"t"`
	Version   int             `json:"v,omitempty"`
	Language  runner.Language `json:"language,omitempty"`
	Code      string          `json:"code,omitempty"`
	Functions []string        `json:"functions,omitempty"`
	Limits    *wireLimits     `json:"limits,omitempty"`
	ID        int             `json:"id,omitempty"`
	OK        bool            `json:"ok,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	Error     string          `json:"error,omitempty"`
	// Kind, Retry and RetryAfterMS accompany an Error, when the dispatcher has guidance for it.
	// On an execute frame RetryAfterMS is the wait the script is told to take before it repeats a
	// call that failed because its upstream was unreachable or slow; absent tells it nothing.
	Kind         guidance.Kind  `json:"kind,omitempty"`
	Retry        guidance.Retry `json:"retry,omitempty"`
	RetryAfterMS int64          `json:"retry_after_ms,omitempty"`
}

// serviceFrame is a frame the service sends. Only the fields of its type are meaningful.
type serviceFrame struct {
	Type    string          `json:"t"`
	ID      int             `json:"id,omitempty"`
	Seq     int             `json:"seq,omitempty"`
	Name    string          `json:"name,omitempty"`
	Args    json.RawMessage `json:"args,omitempty"`
	Result  *runner.Result  `json:"result,omitempty"`
	Code    string          `json:"code,omitempty"`
	Message string          `json:"message,omitempty"`
	Ceiling *CeilingError   `json:"ceiling,omitempty"`
	// Reason is set on a cancel: why the service stopped waiting for the call.
	Reason string `json:"reason,omitempty"`
	// Languages is set on a pong: the languages the service runs.
	Languages []runner.Language `json:"languages,omitempty"`
}

// lineReader reads newline-terminated frames and never holds more than max bytes of one.
type lineReader struct {
	r   *bufio.Reader
	max int
}

func newLineReader(r io.Reader, maxBytes int) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, lineBufferBytes), max: maxBytes}
}

// next returns the next line without its newline. It returns errFrameTooLarge as soon as a line
// passes the bound, without reading the rest of it, and io.EOF when the stream ends between lines.
func (lr *lineReader) next() ([]byte, error) {
	return lr.nextWithin(lr.max)
}

func (lr *lineReader) nextWithin(maxBytes int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := lr.r.ReadSlice('\n')
		if len(line)+len(chunk)-1 > maxBytes { // allow for the newline without overflowing maxBytes
			return nil, errFrameTooLarge
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return bytes.TrimRight(line, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return nil, io.ErrUnexpectedEOF // a frame was cut off
		default:
			return nil, err
		}
	}
}

// frameWriter writes frames to a connection. It is safe for concurrent use.
type frameWriter struct {
	mu   sync.Mutex
	conn net.Conn
	// Set before the exchange becomes concurrent and cleared after the handshake.
	deadline time.Time
	maxBytes int
}

// write sends one frame as a line. A write that does not finish within writeTimeout fails. A failed
// write closes the connection: part of the frame may be out, so no later frame could be read, and
// the writes that wait behind it would each spend their own timeout.
func (w *frameWriter) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding a frame: %w", err)
	}
	if w.maxBytes != 0 && len(line) > w.maxBytes {
		return errFrameTooLarge
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.conn.SetWriteDeadline(minDeadline(w.deadline, time.Now().Add(writeTimeout))); err != nil {
		return fmt.Errorf("setting the write deadline: %w", err)
	}
	if _, err := w.conn.Write(append(line, '\n')); err != nil {
		closeQuietly(w.conn)
		return fmt.Errorf("writing a frame: %w", err)
	}
	return nil
}
