package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"sync"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	// DefaultMaxConcurrent is how many scripts a service runs at once. Each is a runner process
	// that can use the heap limit of its own, so the container's limit must cover this many.
	DefaultMaxConcurrent = 4
	// DefaultMaxConnections counts every open connection, including unauthenticated peers.
	DefaultMaxConnections = 128
	// requestTimeout bounds the wait for the first frame of a connection.
	requestTimeout = 10 * time.Second
	// closeGrace bounds the wait for the caller to close after the final frame.
	closeGrace = 2 * time.Second
	// acceptBackoff is the pause after a failed accept, such as running out of file descriptors.
	acceptBackoff = 100 * time.Millisecond
	// responseSlackBytes covers the call summary and the framing around a final result.
	responseSlackBytes = 512 << 10
	// responseEscapeFactor is the worst-case growth of result and log text when JSON-escaped,
	// plus the per-entry framing of a log line, rounded up.
	responseEscapeFactor = 8
	// maxWireMillis keeps a millisecond count from overflowing a time.Duration.
	maxWireMillis = math.MaxInt64 / int64(time.Millisecond)
)

// ServiceConfig configures a Service. A zero field takes its documented default.
type ServiceConfig struct {
	// MaxConcurrent bounds the executions at once. A request over the bound is refused as busy.
	MaxConcurrent int
	// MaxConnections caps open connections before any reader or handler is allocated.
	MaxConnections int
	// MaxFrameBytes bounds one frame in either direction. It must be at least MinFrameBytes, and
	// a request whose limits could produce a larger final frame is refused.
	MaxFrameBytes int
	// Ceilings are the largest execution limits accepted from a peer. Zero fields take the
	// dispatcher-compatible maxima returned by DefaultCeilings.
	Ceilings runner.Limits
	// Logger receives service events. Nil discards them. Scripts, arguments and results are never logged.
	Logger *slog.Logger
	// Secret enables mutual authentication before accepting probes or execution.
	Secret secret.Value
}

// Service serves a runner.Executor over the protocol in the package comment. It is safe for
// concurrent use.
type Service struct {
	exec        runner.Executor
	slots       chan struct{}
	connections chan struct{}
	maxFrame    int
	ceilings    wireLimits
	log         *slog.Logger
	secret      secret.Value
}

// languages lists what the executor runs when it can say so, as a *runner.Supervisor can.
func (s *Service) languages() []runner.Language {
	if lister, ok := s.exec.(interface{ Languages() []runner.Language }); ok {
		return lister.Languages()
	}
	return nil
}

// NewService returns a Service that runs scripts on exec.
func NewService(exec runner.Executor, cfg ServiceConfig) (*Service, error) {
	if exec == nil {
		return nil, errors.New("a service needs an executor")
	}
	if cfg.MaxConcurrent < 0 {
		return nil, fmt.Errorf("max concurrent executions must not be negative, got %d", cfg.MaxConcurrent)
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrent
	}
	if cfg.MaxConnections < 0 {
		return nil, fmt.Errorf("max connections must not be negative, got %d", cfg.MaxConnections)
	}
	if cfg.MaxConnections == 0 {
		cfg.MaxConnections = DefaultMaxConnections
	}
	if cfg.MaxFrameBytes == 0 {
		cfg.MaxFrameBytes = DefaultMaxFrameBytes
	}
	if cfg.MaxFrameBytes < MinFrameBytes {
		return nil, fmt.Errorf("max frame bytes must be at least %d to carry the largest call result, got %d", MinFrameBytes, cfg.MaxFrameBytes)
	}
	ceilings, err := serviceCeilings(cfg.Ceilings)
	if err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Service{exec: exec, slots: make(chan struct{}, cfg.MaxConcurrent), connections: make(chan struct{}, cfg.MaxConnections), maxFrame: cfg.MaxFrameBytes, ceilings: ceilings, log: logger, secret: cfg.Secret}, nil
}

// Serve accepts connections on ln until ctx ends, then closes ln, stops every running script and
// returns nil once they have stopped. It returns an error if the listener fails for another reason.
func (s *Service) Serve(ctx context.Context, ln net.Listener) error {
	var conns sync.WaitGroup
	// Closing the listener is how Accept is interrupted; its error has no use here.
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer conns.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("the listener was closed: %w", err)
			}
			s.log.Warn("accept failed", "error", err)
			select {
			case <-time.After(acceptBackoff):
			case <-ctx.Done():
			}
			continue
		}
		select {
		case s.connections <- struct{}{}:
		default:
			closeQuietly(conn)
			continue
		}
		conns.Add(1)
		go func() {
			defer conns.Done()
			defer func() { <-s.connections }()
			s.handle(ctx, conn)
		}()
	}
}

// handle serves one connection: a ping, or one execution.
func (s *Service) handle(ctx context.Context, conn net.Conn) {
	defer closeQuietly(conn)
	w := &frameWriter{conn: conn, maxBytes: s.maxFrame}
	lr := newLineReader(conn, s.maxFrame)
	if !s.secret.IsEmpty() && !s.authenticate(lr, w) {
		return
	}
	req, ok := s.readRequest(conn, lr, w)
	if !ok {
		return
	}
	switch req.Type {
	case framePing:
		_ = w.write(serviceFrame{Type: framePong, Languages: s.languages()}) // best effort: the caller only wanted to know we are up
	case frameExecute:
		s.execute(ctx, conn, lr, w, req)
	case frameAuthHello:
		if s.secret.IsEmpty() {
			s.refuseAuth(w, codeAuthMissing)
		} else {
			s.refuse(w, codeBadFrame, "the authenticated request must be execute or ping")
		}
	default:
		s.refuse(w, codeBadFrame, "the first frame must be execute or ping")
	}
}

// readRequest reads the first frame within requestTimeout. On failure it has already told the caller.
func (s *Service) readRequest(conn net.Conn, lr *lineReader, w *frameWriter) (clientFrame, bool) {
	if err := conn.SetReadDeadline(time.Now().Add(requestTimeout)); err != nil {
		s.log.Debug("setting the request deadline failed", "error", err)
		return clientFrame{}, false
	}
	line, err := lr.next()
	switch {
	case errors.Is(err, errFrameTooLarge):
		s.refuse(w, codeFrameTooLarge, fmt.Sprintf("a frame is larger than %d bytes", s.maxFrame))
		return clientFrame{}, false
	case err != nil:
		s.log.Debug("no request arrived", "error", err)
		return clientFrame{}, false
	}
	var req clientFrame
	if err := json.Unmarshal(line, &req); err != nil {
		s.refuse(w, codeBadFrame, "the first frame is not a JSON object")
		return clientFrame{}, false
	}
	return req, true
}

// refuse tells the caller why nothing was started.
func (s *Service) refuse(w *frameWriter, code, message string) {
	s.log.Debug("request refused", "code", code)
	_ = w.write(serviceFrame{Type: frameFailed, Code: code, Message: message}) // best effort: the caller may be gone
}

// execute runs one script for the caller and relays its calls.
func (s *Service) execute(ctx context.Context, conn net.Conn, lr *lineReader, w *frameWriter, req clientFrame) {
	b := newBroker(w)
	execReq, err := s.buildRequest(req)
	if err != nil {
		var ceiling *CeilingError
		if errors.As(err, &ceiling) {
			_ = w.write(serviceFrame{Type: frameFailed, Code: codeCeiling, Message: ceiling.Error(), Ceiling: ceiling})
		} else {
			s.refuse(w, codeInvalid, err.Error())
		}
		return
	}
	execReq.Handler = b.call
	// The executor checks too; checking here keeps the refusal the same whatever executor runs.
	if _, _, perr := runner.Precheck(execReq); perr != nil {
		s.refuse(w, codeInvalid, perr.Error())
		return
	}
	// The slot is released as soon as the executor returns, before the caller hears of it, so a
	// caller that starts its next script on the strength of the final frame is never refused.
	var release func()
	select {
	case s.slots <- struct{}{}:
		release = sync.OnceFunc(func() { <-s.slots })
		defer release()
	default:
		s.refuse(w, codeBusy, fmt.Sprintf("all %d execution slots are in use", cap(s.slots)))
		return
	}

	// The caller sends nothing more but call results, so any read error ends the script: a
	// dropped connection must not leave it running.
	if derr := conn.SetReadDeadline(time.Time{}); derr != nil {
		s.log.Warn("clearing the read deadline failed", "error", derr)
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		s.routeResults(lr, b, cancel)
	}()

	res, err := s.exec.Execute(runCtx, execReq)
	release()
	s.finish(w, res, err)

	// Closing our side first lets the caller read the final frame before the connection ends.
	if tcp, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = tcp.CloseWrite() // best effort: Close below ends the connection either way
	}
	select {
	case <-readerDone:
	case <-time.After(closeGrace):
	}
	closeQuietly(conn)
	<-readerDone
}

// finish sends the final frame for an execution.
func (s *Service) finish(w *frameWriter, res runner.Result, err error) {
	switch {
	case errors.Is(err, runner.ErrInvalidRequest):
		s.refuse(w, codeInvalid, err.Error())
	case err != nil:
		s.log.Warn("the executor could not run the script", "error", err)
		s.refuse(w, codeUnavailable, "the runner could not run the script")
	default:
		s.log.Debug("execution finished", "ok", res.OK, "duration_ms", res.DurationMS, "calls", len(res.Calls))
		if err := w.write(serviceFrame{Type: frameDone, Result: &res}); err != nil {
			s.log.Debug("the final frame was not delivered", "error", err)
			// Once execution has started a failed frame would incorrectly say it was safe to retry.
		}
	}
}

// buildRequest checks an execute frame and turns it into a runner request without a handler.
func (s *Service) buildRequest(req clientFrame) (runner.Request, error) {
	if req.Version != ProtocolVersion {
		return runner.Request{}, fmt.Errorf("protocol version %d is not supported; this service speaks version %d", req.Version, ProtocolVersion)
	}
	var limits runner.Limits
	if req.Limits != nil {
		if err := checkWireLimits(*req.Limits); err != nil {
			return runner.Request{}, err
		}
		limits = req.Limits.toLimits()
	}
	lim := limits.WithDefaults()
	if err := checkCeilings(toWire(lim), s.ceilings); err != nil {
		return runner.Request{}, err
	}
	if !fitsFrame(lim.MaxResultBytes, lim.MaxLogBytes, s.maxFrame) {
		return runner.Request{}, &CeilingError{Limit: limitFrameBytes, Requested: int64(responseEscapeFactor)*(int64(lim.MaxResultBytes)+int64(lim.MaxLogBytes)) + responseSlackBytes, Maximum: int64(s.maxFrame)}
	}
	if req.RetryAfterMS < 0 || req.RetryAfterMS > runner.MaxRetryAfter.Milliseconds() {
		return runner.Request{}, fmt.Errorf("retry_after_ms must be between 0 and %d", runner.MaxRetryAfter.Milliseconds())
	}
	return runner.Request{
		Language: req.Language, Code: req.Code, Functions: req.Functions, Limits: limits,
		RetryAfter: time.Duration(req.RetryAfterMS) * time.Millisecond,
	}, nil
}

// fitsFrame reports whether the largest final frame that result and log limits could produce,
// responseEscapeFactor*(resultBytes+logBytes)+responseSlackBytes, is within maxFrame. It compares
// against the budget instead of computing that sum, because limits from the wire can be large
// enough to wrap an int and make the frame look small.
func fitsFrame(resultBytes, logBytes, maxFrame int) bool {
	if maxFrame < responseSlackBytes {
		return false
	}
	budget := (maxFrame - responseSlackBytes) / responseEscapeFactor
	return resultBytes <= budget && logBytes <= budget && resultBytes+logBytes <= budget
}

// checkWireLimits rejects limits that are negative or too large to convert.
func checkWireLimits(l wireLimits) error {
	for name, v := range map[string]int64{
		limitWallTime: l.WallTimeMS, limitCallTimeout: l.CallTimeoutMS, limitCalls: int64(l.MaxCalls),
		limitCodeBytes: int64(l.MaxCodeBytes), limitResultBytes: int64(l.MaxResultBytes),
		limitLogBytes: int64(l.MaxLogBytes), limitHeapMiB: int64(l.MaxHeapMiB), limitParallelCalls: int64(l.MaxParallelCalls),
	} {
		if v < 0 {
			return fmt.Errorf("limit %s must not be negative", name)
		}
	}
	if l.WallTimeMS > maxWireMillis || l.CallTimeoutMS > maxWireMillis {
		return errors.New("a time limit is too large")
	}
	return nil
}

// routeResults delivers the caller's result frames to the waiting calls. It ends when the caller
// disconnects or sends something that is not a result frame, and cancels the execution then.
func (s *Service) routeResults(lr *lineReader, b *broker, cancel context.CancelFunc) {
	defer cancel()
	for {
		line, err := lr.next()
		if err != nil {
			s.logReadEnd(err)
			return
		}
		var f clientFrame
		if err := json.Unmarshal(line, &f); err != nil || f.Type != frameResult {
			s.log.Warn("the caller sent a frame that is not a result; stopping the script")
			return
		}
		b.deliver(f)
	}
}

func (s *Service) logReadEnd(err error) {
	if errors.Is(err, errFrameTooLarge) {
		s.log.Warn("the caller sent an oversized frame; stopping the script", "max_bytes", s.maxFrame)
		return
	}
	s.log.Debug("the caller's connection ended", "error", err)
}

// callAnswer is the client's answer to one call. info is the client's guidance for a failure, and
// is zero when the client omits it.
type callAnswer struct {
	value json.RawMessage
	err   string
	info  guidance.Info
}

// broker turns the script's function calls into call frames and matches the result frames back.
type broker struct {
	w       *frameWriter
	mu      sync.Mutex
	nextID  int
	pending map[int]chan callAnswer
}

func newBroker(w *frameWriter) *broker {
	return &broker{w: w, pending: map[int]chan callAnswer{}}
}

// call is the runner.CallHandler of a remote execution. It sends the call to the client and
// waits for the answer or for ctx to end, and then tells the client to stop the work.
func (b *broker) call(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
	id, answers := b.register()
	defer b.forget(id)
	if err := b.w.write(serviceFrame{Type: frameCall, ID: id, Seq: seq, Name: name, Args: args}); err != nil {
		return nil, errors.New("the connection to the caller was lost")
	}
	select {
	case a := <-answers:
		if a.err != "" {
			return nil, guidance.Wrap(errors.New(a.err), a.info)
		}
		return a.value, nil
	case <-ctx.Done():
		stop := serviceFrame{Type: frameCancel, ID: id}
		if errors.Is(context.Cause(ctx), guidance.ErrCallDeadline) {
			stop.Reason = reasonCallDeadline
		}
		_ = b.w.write(stop) // best effort: the caller may be gone
		return nil, ctx.Err()
	}
}

func (b *broker) register() (int, chan callAnswer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	answers := make(chan callAnswer, 1)
	b.pending[b.nextID] = answers
	return b.nextID, answers
}

func (b *broker) forget(id int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pending, id)
}

// deliver hands a result frame to its call. A result for a call that already ended, or a second
// result for the same call, is dropped.
func (b *broker) deliver(f clientFrame) {
	b.mu.Lock()
	answers, ok := b.pending[f.ID]
	b.mu.Unlock()
	if !ok {
		return
	}
	a := callAnswer{value: f.Value}
	if !f.OK {
		a.err, a.info = f.Error, guidance.Info{Kind: f.Kind, Retry: f.Retry, RetryAfterMS: f.RetryAfterMS}
		if a.err == "" {
			a.err = "the call failed"
		}
	}
	select {
	case answers <- a:
	default: // already answered
	}
}

// closeQuietly closes a connection that is already finished with; there is nothing to do about a failure.
func closeQuietly(c io.Closer) { _ = c.Close() }
