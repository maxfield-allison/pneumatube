package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	// DefaultDialTimeout bounds opening a connection to the service.
	DefaultDialTimeout = 5 * time.Second
	// connGrace is added to a script's wall-clock limit to bound the whole exchange: it covers
	// the service starting the runner and reporting back. It guards against a service that has
	// stopped answering; the service enforces the script's own limit.
	connGrace = 30 * time.Second
	// A Python service may launch full CPython in a new gVisor container.
	pythonConnGrace = 60 * time.Second
	// probeTimeout bounds a Ping.
	probeTimeout = 3 * time.Second
)

// Errors that mean nothing was attempted, as the Executor contract requires.
var (
	// ErrUnavailable means the service could not be reached or could not run the script.
	ErrUnavailable = errors.New("runner service unavailable")
	// ErrBusy means the service is running as many scripts as it allows. The request is unchanged
	// and safe to send again later.
	ErrBusy = errors.New("runner service busy")
)

// ClientConfig configures a Client.
type ClientConfig struct {
	// Addr is the service's host:port.
	Addr string
	// MaxFrameBytes bounds one frame in either direction; it must match the service's bound or be
	// smaller. Zero means DefaultMaxFrameBytes.
	MaxFrameBytes int
	// DialTimeout bounds opening a connection. Zero means DefaultDialTimeout.
	DialTimeout time.Duration
	// Secret enables mutual authentication before probes and execution.
	Secret secret.Value
}

// Client runs scripts in a Service. It implements runner.Executor and is safe for concurrent use;
// each Execute opens its own connection.
type Client struct {
	addr        string
	maxFrame    int
	dialTimeout time.Duration
	secret      secret.Value
}

var _ runner.Executor = (*Client)(nil)

// NewClient checks cfg and returns a Client. It does not connect.
func NewClient(cfg ClientConfig) (*Client, error) {
	if _, _, err := net.SplitHostPort(cfg.Addr); err != nil {
		return nil, fmt.Errorf("the runner address %q must be host:port: %w", cfg.Addr, err)
	}
	if cfg.MaxFrameBytes == 0 {
		cfg.MaxFrameBytes = DefaultMaxFrameBytes
	}
	if cfg.MaxFrameBytes < MinFrameBytes {
		return nil, fmt.Errorf("max frame bytes must be at least %d, got %d", MinFrameBytes, cfg.MaxFrameBytes)
	}
	if cfg.DialTimeout < 0 {
		return nil, fmt.Errorf("the dial timeout must not be negative, got %s", cfg.DialTimeout)
	}
	if cfg.DialTimeout == 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	return &Client{addr: cfg.Addr, maxFrame: cfg.MaxFrameBytes, dialTimeout: cfg.DialTimeout, secret: cfg.Secret}, nil
}

// Ping reports whether the service answers.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Probe(ctx)
	return err
}

// Probe asks the service whether it answers and which languages it runs. A service that does not
// say, such as one built before the pong carried languages, yields an empty list.
func (c *Client) Probe(ctx context.Context) ([]runner.Language, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer closeQuietly(conn)
	// A canceled ctx ends the wait for the answer as it ends the dial, so a caller that bounds the
	// probe is not held for probeTimeout by a service that accepts and stays silent.
	stop := context.AfterFunc(ctx, func() { closeQuietly(conn) })
	defer stop()
	deadline := time.Now().Add(probeTimeout)
	w := &frameWriter{conn: conn}
	lr := newLineReader(conn, c.maxFrame)
	if authErr := c.authenticate(lr, w, deadline); authErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, authErr)
	}
	if derr := conn.SetDeadline(deadline); derr != nil {
		return nil, fmt.Errorf("setting the probe deadline: %w", derr)
	}
	if werr := w.write(clientFrame{Type: framePing}); werr != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, werr)
	}
	line, err := lr.next()
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr // the closed connection is how the cancellation arrived, not the cause
		}
		return nil, fmt.Errorf("%w: reading the answer: %w", ErrUnavailable, err)
	}
	var f serviceFrame
	if json.Unmarshal(line, &f) == nil {
		switch f.Type {
		case framePong:
			return f.Languages, nil
		case frameFailed:
			if refusal := authenticationRefusal(f.Code); refusal != nil {
				return nil, refusal
			}
		}
	}
	return nil, fmt.Errorf("%w: the answer to a ping was not a pong", ErrUnavailable)
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: c.dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return nil, fmt.Errorf("%w: connecting to %s: %w", ErrUnavailable, c.addr, err)
	}
	return conn, nil
}

// Execute runs one script in the service. It makes the same checks as a local Supervisor before
// sending anything, serves the script's calls with req.Handler, and returns the Result the service
// reports. A connection that drops mid-run is a Result with a runner_died error, since the script
// may already have made calls; it is a Go error only when nothing was attempted: an invalid
// request, ErrUnavailable or ErrBusy. Canceling ctx drops the connection, which stops the script.
func (c *Client) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	if failed, rejected, err := runner.Precheck(req); err != nil {
		return runner.Result{}, err
	} else if rejected {
		return failed, nil
	}
	lim := req.Limits.WithDefaults()
	conn, err := c.dial(ctx)
	if err != nil {
		return runner.Result{}, err
	}
	defer closeQuietly(conn)
	// Ending the connection is how a script is stopped: the service kills it when the caller goes.
	stop := context.AfterFunc(ctx, func() { closeQuietly(conn) })
	defer stop()
	grace := connGrace
	if req.Language == runner.Python {
		grace = pythonConnGrace
	}
	w := &frameWriter{conn: conn}
	lr := newLineReader(conn, c.maxFrame)
	deadline := time.Now().Add(lim.WallTime).Add(grace)
	if authErr := c.authenticate(lr, w, deadline); authErr != nil {
		return runner.Result{}, fmt.Errorf("%w: %w", ErrUnavailable, authErr)
	}
	if derr := conn.SetDeadline(deadline); derr != nil {
		return runner.Result{}, fmt.Errorf("setting the connection deadline: %w", derr)
	}

	wire := toWire(lim)
	err = w.write(clientFrame{
		Type: frameExecute, Version: ProtocolVersion, Language: req.Language, Code: req.Code,
		Functions: req.Functions, Limits: &wire, RetryAfterMS: req.RetryAfter.Milliseconds(),
	})
	if err != nil {
		return runner.Result{}, fmt.Errorf("%w: sending the request: %w", ErrUnavailable, err)
	}
	s := newClientSession(ctx, w, req, lim)
	defer s.cancelAll()
	res, err := s.read(ctx, lr)
	s.cancelAll()
	closeQuietly(conn) // unblock writes and stop the service as soon as the run ends
	s.calls.Wait()     // the handler contract: Execute returns after the handlers have
	return res, err
}

// clientSession is the client's side of one execution. The runner service is not trusted with
// the dispatcher's tools: the session serves only the functions the request named, and no more
// calls than the request's total and parallel limits allow, whatever the service asks for.
type clientSession struct {
	w        *frameWriter
	handler  runner.CallHandler
	allowed  map[string]bool
	maxCalls int
	gate     *runner.CallGate // lets max_parallel_calls handlers run at once
	// ctx is the context of every handler call; it ends when the execution does.
	ctx       context.Context
	cancelAll context.CancelFunc
	calls     sync.WaitGroup
	seen      map[int]bool // owned by the read loop, bounded by maxCalls and the refusal budget
	refused   int

	mu      sync.Mutex
	started int
	cancels map[int]context.CancelCauseFunc
}

func newClientSession(ctx context.Context, w *frameWriter, req runner.Request, lim runner.Limits) *clientSession {
	s := &clientSession{w: w, handler: req.Handler, allowed: map[string]bool{}, maxCalls: lim.MaxCalls, gate: runner.NewCallGate(lim.MaxParallelCalls), cancels: map[int]context.CancelCauseFunc{}}
	s.seen = make(map[int]bool)
	for _, name := range req.Functions {
		s.allowed[name] = true
	}
	s.ctx, s.cancelAll = context.WithCancel(ctx)
	return s
}

// read serves the service's frames until the final one.
func (s *clientSession) read(ctx context.Context, lr *lineReader) (runner.Result, error) {
	for {
		line, err := lr.next()
		if err != nil {
			return lostResult(ctx, err), nil
		}
		var f serviceFrame
		if json.Unmarshal(line, &f) != nil {
			return failedResult("the runner service sent a frame that is not valid JSON"), nil //nolint:nilerr // by the Executor contract a script that fails mid-run is a Result, not an error
		}
		switch f.Type {
		case frameCall:
			if failure := s.startCall(f); failure != nil {
				return failedBeforeAnswer(failure.Type, failure.Message), nil
			}
		case frameCancel:
			s.cancelCall(f.ID, f.Reason)
		case frameDone:
			if f.Result == nil {
				return failedResult("the runner service sent a final frame without a result"), nil
			}
			return normalize(*f.Result), nil
		case frameFailed:
			if len(s.seen) != 0 {
				// A request cannot be refused after the service has already asked for calls.
				return failedResult("the runner service reported a refusal after asking for a call"), nil
			}
			return runner.Result{}, refusalError(f)
		default:
			return failedResult("the runner service sent a frame of an unknown type"), nil
		}
	}
}

// startCall admits work within the dispatcher's budgets, or reports a terminal failure.
func (s *clientSession) startCall(f serviceFrame) *runner.ErrorInfo {
	if f.ID <= 0 || s.seen[f.ID] {
		return &runner.ErrorInfo{Type: runner.ErrTypeRunnerDied, Message: "the runner service sent an invalid or reused call ID"}
	}
	s.mu.Lock()
	if message := s.callRefusal(f); message != "" {
		s.mu.Unlock()
		if s.refused >= runner.MaxRefusedCalls {
			return runner.RefusedCallLimit(message)
		}
		s.refused++
		s.seen[f.ID] = true
		answer := failedResultFrame(f.ID, message, guidance.OfKind(guidance.KindRefused))
		if err := s.w.write(answer); err != nil {
			return lostResult(s.ctx, err).Error
		}
		return nil
	}
	s.seen[f.ID] = true
	callCtx, cancel := context.WithCancelCause(s.ctx)
	s.started++
	s.cancels[f.ID] = cancel
	s.mu.Unlock()
	// Retain only call fields while the handler is working.
	f = serviceFrame{ID: f.ID, Seq: f.Seq, Name: f.Name, Args: f.Args}
	// The service holds calls back too, but it frees a slot as soon as a call times out, while the
	// handler here may need a moment to stop. The next call then waits its turn instead of failing.
	turn := s.gate.Enter()
	s.calls.Add(1)
	go func() {
		defer s.calls.Done()
		defer cancel(nil)
		select {
		case <-turn:
		case <-s.ctx.Done():
			return // the run ended; nothing uses the gate after that
		}
		// Held until the answer is written, so that a service that reads no answers cannot make the
		// dispatcher keep more results than it may have calls in flight.
		defer s.gate.Leave()
		var answer clientFrame
		if callCtx.Err() == nil { // a call canceled while it waited only passes its turn on
			answer = s.answer(callCtx, f)
		}
		s.mu.Lock()
		delete(s.cancels, f.ID)
		s.mu.Unlock()
		if callCtx.Err() != nil {
			return // the service canceled the call or the execution ended; nobody wants the answer
		}
		_ = s.w.write(answer) // best effort: if the connection is gone the read loop ends the execution
	}()
	return nil
}

// callRefusal checks the budgets while the caller holds s.mu.
func (s *clientSession) callRefusal(f serviceFrame) string {
	switch {
	case !s.allowed[f.Name]:
		return runner.UnavailableFunctionReason(f.Name)
	case len(f.Args) > runner.MaxCallArgsBytes:
		return fmt.Sprintf("the arguments of %s are larger than %d bytes", f.Name, runner.MaxCallArgsBytes)
	case s.started >= s.maxCalls:
		return fmt.Sprintf("this script has reached its limit of %d function calls", s.maxCalls)
	default:
		return ""
	}
}

// cancelCall stops the work of a call the service no longer waits for. reason is why the service
// stopped waiting, so that the handler can tell a call that ran out of time from a script that
// ended.
func (s *clientSession) cancelCall(id int, reason string) {
	s.mu.Lock()
	cancel := s.cancels[id]
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	if reason == reasonCallDeadline {
		cancel(guidance.ErrCallDeadline)
		return
	}
	cancel(nil)
}

// answer calls the handler and shapes its outcome into a result frame. A panic in a handler is
// an error for the script, as it is in a local Supervisor. The size and JSON checks repeat the
// Supervisor's so that a result the Supervisor would refuse never has to cross the wire.
func (s *clientSession) answer(ctx context.Context, f serviceFrame) (out clientFrame) {
	defer func() {
		if r := recover(); r != nil {
			out = failedResultFrame(f.ID, fmt.Sprintf("%s failed unexpectedly", f.Name), guidance.Info{})
		}
	}()
	value, err := s.handler(ctx, f.Seq, f.Name, f.Args)
	switch {
	case err != nil:
		info, _ := guidance.Of(err) // zero when the handler gave no guidance
		return failedResultFrame(f.ID, err.Error(), info)
	case len(value) > runner.MaxCallResultBytes:
		return failedResultFrame(f.ID, fmt.Sprintf("the result of %s is larger than %d bytes", f.Name, runner.MaxCallResultBytes), guidance.OfKind(guidance.KindTooLarge))
	case len(value) > 0 && !json.Valid(value):
		return failedResultFrame(f.ID, fmt.Sprintf("%s returned something that is not JSON", f.Name), guidance.OfKind(guidance.KindRejected))
	}
	return clientFrame{Type: frameResult, ID: f.ID, OK: true, Value: value}
}

// failedResultFrame is the result frame of a call that failed, with the guidance for it, if any.
func failedResultFrame(id int, message string, info guidance.Info) clientFrame {
	return clientFrame{
		Type: frameResult, ID: id, Error: message,
		Kind: info.Kind, Retry: info.Retry, RetryAfterMS: info.RetryAfterMS,
	}
}

// normalize makes a result that crossed the wire match one from a local Supervisor.
func normalize(res runner.Result) runner.Result {
	if !res.OK {
		res.Value = nil // the wire carries null where a local failed result has no value
	}
	if res.Logs == nil {
		res.Logs = []string{}
	}
	if res.Calls == nil {
		res.Calls = []runner.CallSummary{}
	}
	return res
}

// lostResult reports a connection that ended before the final frame.
func lostResult(ctx context.Context, err error) runner.Result {
	switch {
	case ctx.Err() != nil:
		return failedBeforeAnswer(runner.ErrTypeCanceled, "the request was canceled before the script finished")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return failedBeforeAnswer(runner.ErrTypeTimeout, "the runner service did not answer in time; the script was stopped")
	case errors.Is(err, errFrameTooLarge):
		return failedBeforeAnswer(runner.ErrTypeRunnerDied, "the runner service sent a frame larger than the frame bound")
	}
	return failedBeforeAnswer(runner.ErrTypeRunnerDied, "the connection to the runner service ended before it sent a result")
}

func failedResult(message string) runner.Result {
	return failedBeforeAnswer(runner.ErrTypeRunnerDied, message)
}

func failedBeforeAnswer(errType, message string) runner.Result {
	return runner.Result{Logs: []string{}, Calls: []runner.CallSummary{}, Error: &runner.ErrorInfo{Type: errType, Message: message}}
}

// refusalError maps a failed frame to the error Execute returns.
func refusalError(f serviceFrame) error {
	if refusal := authenticationRefusal(f.Code); refusal != nil {
		return refusal
	}
	switch f.Code {
	case codeCeiling:
		if f.Ceiling != nil && f.Ceiling.flag() != "" {
			return f.Ceiling
		}
		return ErrUnavailable
	case codeBusy:
		return fmt.Errorf("%w: %s", ErrBusy, f.Message)
	case codeInvalid:
		return fmt.Errorf("%w: %s", runner.ErrInvalidRequest, f.Message)
	default:
		return fmt.Errorf("%w: %s (%s)", ErrUnavailable, f.Message, f.Code)
	}
}
