package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

// readerDrainTimeout bounds the wait for the stdout reader after the runner has been killed.
const readerDrainTimeout = 2 * time.Second

// ending says why the supervisor stopped waiting for the runner.
type ending int

const (
	endReply    ending = iota // a done or error frame arrived
	endDied                   // stdout closed with no reply
	endNoStart                // the runner never became ready
	endDeadline               // the wall-clock limit passed
	endCanceled               // the caller's context ended
)

// execution is the state of one script run. The loop goroutine owns res, seen and logBytes;
// call goroutines touch only the fields guarded by mu.
type execution struct {
	s       *Supervisor
	l       *launcher
	lim     Limits
	handler CallHandler
	allowed map[string]bool
	nonce   string
	initMsg initFrame

	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdinMu sync.Mutex
	stderr  *tailBuffer

	handlerCtx    context.Context
	cancelHandler context.CancelFunc
	calls         sync.WaitGroup
	gate          *CallGate

	mu                sync.Mutex // guards the call summary and accounting below
	summary           []CallSummary
	omitted           int
	omittedCallErrors map[string]struct{}
	started           int
	// inflight counts the calls that have started and not yet ended, and rounds the groups of calls
	// that overlapped: see beginCall.
	inflight int
	rounds   int

	res             Result
	seen            map[int]bool
	refused         int
	logBytes        int
	ignored         atomic.Int64
	waitErr         error
	workload        string
	createUncertain bool
	// retryAfter is the pause a script is told to take before it repeats a call that failed because its
	// upstream was unreachable or slow; zero tells it nothing.
	retryAfter time.Duration
}

func newExecution(ctx context.Context, s *Supervisor, l *launcher, req Request, lim Limits) (*execution, error) {
	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(req.Functions))
	for _, name := range req.Functions {
		allowed[name] = true
	}
	functions := req.Functions
	if functions == nil {
		functions = []string{}
	}
	e := &execution{
		s:       s,
		l:       l,
		lim:     lim,
		handler: req.Handler,
		allowed: allowed,
		gate:    NewCallGate(lim.MaxParallelCalls),
		nonce:   nonce,
		seen:    map[int]bool{},
		stderr:  &tailBuffer{max: stderrTailBytes},
		res:     Result{Logs: []string{}, Calls: []CallSummary{}},
		initMsg: initFrame{
			Nonce:     nonce,
			Language:  req.Language,
			Code:      req.Code,
			Functions: functions,
			Limits: initLimits{
				WallMS:         lim.WallTime.Milliseconds(),
				MaxResultChars: lim.MaxResultBytes,
				MaxLogChars:    lim.MaxLogBytes,
				MaxArgsChars:   MaxCallArgsBytes,
				MaxHeapMiB:     lim.MaxHeapMiB,
				MaxCalls:       lim.MaxCalls,
			},
		},
		retryAfter: req.RetryAfter,
	}
	// The supervisor owns cancellation and deadlines. Calls retain the execution's trace context.
	e.handlerCtx, e.cancelHandler = context.WithCancel(context.WithoutCancel(ctx))
	return e, nil
}

// run starts the runner, serves it until it replies, dies or is cut off, and builds the Result.
func (e *execution) run(ctx context.Context) (Result, error) {
	e.cancelHandler()
	e.handlerCtx, e.cancelHandler = context.WithCancel(context.WithoutCancel(ctx))
	begin := time.Now()
	stdout, err := e.start(ctx)
	if err != nil {
		e.cancelHandler()
		if cleanupErr := e.cleanupCPython(); cleanupErr != nil {
			return Result{}, errors.Join(err, cleanupErr)
		}
		return Result{}, err
	}
	frames := make(chan frame)
	quit := make(chan struct{})
	readerDone := make(chan struct{})
	// Clamped as well as checked in validateRequest, so that a Limits value that skipped it
	// cannot wrap this product.
	maxLine := jsonEscapeFactor*min(max(e.lim.MaxResultBytes, e.lim.MaxLogBytes, MaxCallArgsBytes), MaxOutputLimitBytes) + frameSlackBytes
	fr := newFrameReader(stdout, e.nonce, maxLine, &e.ignored)
	if e.l.container != nil {
		fr.maxLine = min(fr.maxLine, 32<<20)
		fr.guest = &guestFrameState{maxFrames: min(e.lim.MaxLogBytes+e.lim.MaxCalls+32, 100000)}
	}
	go e.readFrames(fr, frames, quit, readerDone)
	// Best effort: if the runner is already gone the write fails and stdout closing reports it.
	go func() { _ = e.writeLine(e.initMsg) }()

	why, readyAt := e.serve(ctx, frames, begin)

	e.cancelHandler()
	killProcessGroup(e.cmd)
	cleanupErr := e.cleanupCPython()
	close(quit)
	select {
	case <-readerDone:
	case <-time.After(readerDrainTimeout):
	}
	e.waitErr = e.cmd.Wait()
	e.calls.Wait()
	e.finish(why, readyAt)
	if cleanupErr != nil {
		e.res.OK = false
		e.res.Error = &ErrorInfo{Type: ErrTypeRunnerDied, Message: cleanupErr.Error()}
	}
	return e.res, nil
}

// serve handles frames until the run ends. readyAt is zero if the runner never became ready.
func (e *execution) serve(ctx context.Context, frames <-chan frame, begin time.Time) (ending, time.Time) {
	timer := time.NewTimer(max(time.Millisecond, e.s.startupTimeout-time.Since(begin)))
	defer timer.Stop()
	var readyAt time.Time
	for {
		select {
		case f, open := <-frames:
			switch {
			case !open:
				return endDied, readyAt
			case f.Type == frameReady && readyAt.IsZero():
				readyAt = time.Now()
				e.res.StartupMS = ms(readyAt.Sub(begin))
				timer.Reset(e.lim.WallTime)
			case e.handleFrame(f):
				return endReply, readyAt
			}
		case <-timer.C:
			if readyAt.IsZero() {
				return endNoStart, readyAt
			}
			return endDeadline, readyAt
		case <-ctx.Done():
			return endCanceled, readyAt
		}
	}
}

// start launches the runner process and returns its stdout.
func (e *execution) start(ctx context.Context) (io.Reader, error) {
	s, l := e.s, e.l
	if l.container != nil {
		return e.startCPython(ctx)
	}
	e.cmd = exec.CommandContext(e.handlerCtx, l.program, l.args(e.lim)...) //nolint:gosec // the program is the configured interpreter and the arguments are fixed by the engine
	// The context is canceled when the run ends; take the whole process group down with it.
	e.cmd.Cancel = func() error {
		killProcessGroup(e.cmd)
		return nil
	}
	e.cmd.Dir = s.dir
	e.cmd.Env = l.env
	e.cmd.Stderr = e.stderr
	e.cmd.WaitDelay = readerDrainTimeout // do not hang on a pipe held open by a stray process
	ownProcessGroup(e.cmd)
	stdin, err := e.cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("opening the runner's stdin: %w", err)
	}
	stdout, err := e.cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("opening the runner's stdout: %w", err)
	}
	e.stdin = stdin
	if err := e.cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", l.engine, err)
	}
	return stdout, nil
}

// readFrames forwards authenticated frames to the loop and closes the channel when stdout ends.
func (e *execution) readFrames(fr *frameReader, frames chan<- frame, quit <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	defer close(frames)
	for {
		f, err := fr.next()
		if err != nil {
			if fr.guest != nil && !errors.Is(err, io.EOF) {
				select {
				case frames <- frame{Type: frameError, ErrType: ErrTypeRunnerDied, Message: "invalid CPython guest protocol: " + truncateUTF8(err.Error(), 4096)}:
				case <-quit:
				}
			}
			return
		}
		select {
		case frames <- f:
		case <-quit:
			return
		}
	}
}

// writeLine sends one newline-terminated JSON line to the runner.
func (e *execution) writeLine(v any) error {
	if e.l.container != nil {
		if init, ok := v.(initFrame); ok {
			v = struct {
				Language  Language   `json:"language"`
				Code      string     `json:"code"`
				Functions []string   `json:"functions"`
				Limits    initLimits `json:"limits"`
			}{init.Language, init.Code, init.Functions, init.Limits}
		}
	}
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding a runner message: %w", err)
	}
	e.stdinMu.Lock()
	defer e.stdinMu.Unlock()
	if _, err := e.stdin.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("writing to the runner: %w", err)
	}
	return nil
}

// handleFrame applies one authenticated frame and reports whether it ended the run.
func (e *execution) handleFrame(f frame) bool {
	switch f.Type {
	case frameLog:
		e.addLog(f.Text)
	case frameCall:
		e.handleCall(f)
		if e.res.Error != nil {
			return true
		}
	case frameDone:
		e.setResult(f)
		return true
	case frameError:
		e.res.Error = &ErrorInfo{Type: f.ErrType, Message: f.Message, Line: max(f.Line, 0)}
		return true
	default:
		e.ignored.Add(1) // right nonce, unknown type: not a frame the runner sends
	}
	return false
}

// addLog records one console line within the log budget.
func (e *execution) addLog(text string) {
	room := e.lim.MaxLogBytes - e.logBytes - 1 // one byte for the line break
	if room < 0 {
		e.res.LogsTruncated = true
		return
	}
	if len(text) > room {
		text = truncateUTF8(text, room)
		e.res.LogsTruncated = true
	}
	e.logBytes += len(text) + 1
	e.res.Logs = append(e.res.Logs, text)
}

// setResult stores the script's return value, truncating it to the result limit.
func (e *execution) setResult(f frame) {
	text, cut := f.Result, f.Cut
	if len(text) > e.lim.MaxResultBytes {
		text, cut = truncateUTF8(text, e.lim.MaxResultBytes), true
	}
	if cut {
		encoded, err := json.Marshal(text)
		if err != nil {
			e.res.Error = &ErrorInfo{Type: ErrTypeInvalidResult, Message: "the result could not be encoded"}
			return
		}
		e.res.Value, e.res.ResultTruncated = encoded, true
		e.res.OK = true
		return
	}
	if !json.Valid([]byte(text)) {
		e.res.Error = &ErrorInfo{Type: ErrTypeInvalidResult, Message: "the script's return value is not valid JSON"}
		return
	}
	e.res.Value = json.RawMessage(text)
	e.res.OK = true
}

// handleCall validates one call and either refuses it or runs the handler in a goroutine.
func (e *execution) handleCall(f frame) {
	if f.ID <= 0 || e.seen[f.ID] {
		e.ignored.Add(1)
		return
	}
	if reason := e.refusal(f); reason != "" {
		if e.refused >= MaxRefusedCalls {
			e.res.Error = RefusedCallLimit(reason)
			return
		}
		e.refused++
		e.seen[f.ID] = true
		e.recordRefused(f.Name, reason)
		e.replyAsync(f.ID, nil, guidance.Wrap(errors.New(reason), guidance.OfKind(guidance.KindRefused)))
		return
	}
	e.seen[f.ID] = true
	idx, seq := e.beginCall(f.Name)
	e.calls.Add(1)
	// The place in line is taken here, on the loop that reads the calls, so it follows the order
	// the script started them and not the order the goroutines happen to be scheduled.
	go e.runCall(idx, seq, f.ID, f.Name, json.RawMessage(f.Args), e.gate.Enter())
}

// refusal returns why a call must not run, or "" when it may.
func (e *execution) refusal(f frame) string {
	e.mu.Lock()
	started := e.started
	e.mu.Unlock()
	switch {
	case !e.allowed[f.Name]:
		return UnavailableFunctionReason(f.Name)
	case f.Big || len(f.Args) > MaxCallArgsBytes:
		return fmt.Sprintf("the arguments of %s are larger than %d bytes", f.Name, MaxCallArgsBytes)
	case started >= e.lim.MaxCalls:
		return fmt.Sprintf("this script has reached its limit of %d function calls", e.lim.MaxCalls)
	case !isJSONObject(f.Args):
		return fmt.Sprintf("%s takes one object argument", f.Name)
	}
	return ""
}

// UnavailableFunctionReason describes a refused call without echoing an unbounded name.
func UnavailableFunctionReason(name string) string {
	return fmt.Sprintf("function %s is not available to this script", sanitizeName(name))
}

// sanitizeName makes a script-supplied name safe to echo back in an error.
func sanitizeName(name string) string {
	if ValidateFunctionName(name) == nil {
		return name
	}
	return strconv.Quote(truncateUTF8(name, 40))
}

func isJSONObject(text string) bool {
	trimmed := strings.TrimSpace(text)
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

// beginCall reserves a summary entry, initially "interrupted" until the call ends, and counts
// the call against the limit. It returns the entry's index, which is -1 when the summary is full,
// and the call's sequence number.
//
// It also places the call in a round. A call that starts while another call is unfinished joins
// the round that call is in, because a model using plain tool calling would have issued the two
// together, and a call that starts when none is unfinished opens the next round, because the
// script needed an earlier result first or simply waited. endCall releases the call before the
// script can see its result, so the next call of a chain always opens a new round.
func (e *execution) beginCall(name string) (idx, seq int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.started++
	if e.inflight == 0 {
		e.rounds++
	}
	e.inflight++
	if len(e.summary) >= maxSummaryCalls {
		e.omitted++
		return -1, e.started
	}
	e.summary = append(e.summary, CallSummary{Name: name, Seq: e.started, Round: e.rounds, Outcome: OutcomeInterrupted})
	return len(e.summary) - 1, e.started
}

// recordRefused notes a call the supervisor refused, with the reason the script was told.
func (e *execution) recordRefused(name, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.summary) >= maxSummaryCalls {
		e.omitted++
		return
	}
	e.summary = append(e.summary, CallSummary{
		Name: sanitizeName(name), Outcome: OutcomeRefused, Error: truncateUTF8(reason, maxCallErrorBytes),
		Info: guidance.OfKind(guidance.KindRefused),
	})
}

func (e *execution) endCall(idx int, outcome CallOutcome, size int, took time.Duration, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inflight--
	if idx < 0 {
		return
	}
	done := CallSummary{Name: e.summary[idx].Name, Seq: e.summary[idx].Seq, Round: e.summary[idx].Round, DurationMS: ms(took), Bytes: size, Outcome: outcome}
	if err != nil {
		done.Error = truncateUTF8(err.Error(), maxCallErrorBytes)
		done.Info, _ = guidance.Of(err) // a failure with no guidance leaves the Info zero
	}
	e.summary[idx] = done
}

// runCall retains failures and interruptions even when the call did not fit in the summary.
func (e *execution) runCall(idx, seq, id int, name string, args json.RawMessage, turn <-chan struct{}) {
	defer e.calls.Done()
	if outcome := e.answerCall(idx, seq, id, name, args, turn); idx < 0 && outcome != OutcomeOK {
		e.noteOmittedCallFailure(name)
	}
}

func (e *execution) noteOmittedCallFailure(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.omittedCallErrors == nil {
		e.omittedCallErrors = make(map[string]struct{})
	}
	e.omittedCallErrors[name] = struct{}{}
}

// answerCall times the call from before its wait for a turn, as the script experiences it.
// The call timeout starts after that wait.
func (e *execution) answerCall(idx, seq, id int, name string, args json.RawMessage, turn <-chan struct{}) CallOutcome {
	began := time.Now()
	select {
	case <-turn:
	case <-e.handlerCtx.Done():
		return OutcomeInterrupted
	}
	// The slot is held until the answer is written, so that a script that reads no answers cannot
	// make the server keep more results than it may have calls in flight.
	defer e.gate.Leave()
	if e.handlerCtx.Err() != nil {
		return OutcomeInterrupted // the run ended as the turn came
	}
	// The cause tells the handler that this is the call's own limit. The end of the script, its
	// wall_time included, cancels handlerCtx instead and carries no such cause.
	ctx, cancel := context.WithTimeoutCause(e.handlerCtx, e.lim.CallTimeout, guidance.ErrCallDeadline)
	value, err := e.invoke(ctx, seq, name, args)
	timedOut := err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
	cancel()

	outcome := OutcomeOK
	switch {
	case timedOut:
		outcome = OutcomeTimeout
		err = guidance.Wrap(fmt.Errorf("%s timed out after %s", name, e.lim.CallTimeout), guidance.OfKind(guidance.KindTimeout))
	case err != nil:
		outcome = OutcomeError
	case len(value) > MaxCallResultBytes:
		outcome = OutcomeError
		err = guidance.Wrap(fmt.Errorf("the result of %s is larger than %d bytes", name, MaxCallResultBytes), guidance.OfKind(guidance.KindTooLarge))
	case len(value) > 0 && !json.Valid(value):
		outcome = OutcomeError
		err = guidance.Wrap(fmt.Errorf("%s returned something that is not JSON", name), guidance.OfKind(guidance.KindRejected))
	}
	if e.handlerCtx.Err() != nil {
		return OutcomeInterrupted // the run is over, so nobody is waiting for the answer
	}
	if err != nil {
		value, err = nil, e.withWait(err)
	}
	e.endCall(idx, outcome, len(value), time.Since(began), err)
	_ = e.writeLine(newRet(id, value, err)) // best effort: a dead runner ends the run on its own
	return outcome
}

// withWait adds the configured wait to a failed call's guidance when a pause cures the failure. An
// error without guidance, and one that already carries a wait, are returned as they are.
func (e *execution) withWait(err error) error {
	info, ok := guidance.Of(err)
	if !ok || e.retryAfter <= 0 {
		return err
	}
	if waited := info.WithWait(e.retryAfter); waited != info {
		return guidance.Wrap(err, waited)
	}
	return err
}

// invoke calls the handler and turns a panic into an error so one bad tool cannot take the server down.
func (e *execution) invoke(ctx context.Context, seq int, name string, args json.RawMessage) (value json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			value, err = nil, fmt.Errorf("%s failed unexpectedly", name)
		}
	}()
	return e.handler(ctx, seq, name, args)
}

// replyAsync answers a refused call without blocking the loop on a full pipe.
func (e *execution) replyAsync(id int, value json.RawMessage, err error) {
	e.calls.Add(1)
	go func() {
		defer e.calls.Done()
		_ = e.writeLine(newRet(id, value, err)) // best effort, as in runCall
	}()
}

func newRet(id int, value json.RawMessage, err error) retFrame {
	if err != nil {
		info, _ := guidance.Of(err) // zero when the handler gave no guidance
		return retFrame{
			Type: "ret", ID: id, Error: truncateUTF8(err.Error(), maxCallErrorBytes),
			Kind: info.Kind, Retry: info.Retry, RetryAfterMS: info.RetryAfterMS,
		}
	}
	if len(value) == 0 {
		value = json.RawMessage("null")
	}
	return retFrame{Type: "ret", ID: id, OK: true, Value: value}
}

// finish fills the Result fields that depend on how the run ended.
func (e *execution) finish(why ending, readyAt time.Time) {
	e.mu.Lock()
	e.res.Calls = append(e.res.Calls, e.summary...)
	e.res.OmittedCalls = e.omitted
	e.res.OmittedCallErrorFunctions = slices.Sorted(maps.Keys(e.omittedCallErrors))
	e.res.OmittedCallErrorsComplete = e.omitted > 0
	e.res.Rounds = e.rounds
	e.mu.Unlock()
	e.res.IgnoredLines = int(e.ignored.Load())
	if !readyAt.IsZero() {
		e.res.DurationMS = ms(time.Since(readyAt))
	}
	switch why {
	case endReply:
		// the frame already set the value or the error
	case endDied:
		e.res.Error = &ErrorInfo{Type: ErrTypeRunnerDied, Message: describeExit(e.waitErr) + " before it sent a result; a script that exhausts memory or ends its own process ends the runner this way"}
		e.s.log.Debug("runner died", "exit", describeExit(e.waitErr), "stderr_tail", e.stderr.String())
	case endNoStart:
		e.res.Error = &ErrorInfo{Type: ErrTypeRunnerDied, Message: fmt.Sprintf("the runner did not start within %s", e.s.startupTimeout)}
		e.s.log.Debug("runner did not start", "stderr_tail", e.stderr.String())
	case endDeadline:
		e.res.Error = &ErrorInfo{Type: ErrTypeTimeout, Message: fmt.Sprintf("the script ran longer than the %s limit and was stopped", e.lim.WallTime)}
	case endCanceled:
		e.res.canceledByCaller = true
		e.res.Error = &ErrorInfo{Type: ErrTypeCanceled, Message: "the request was canceled before the script finished"}
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu   sync.Mutex
	max  int
	data []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if len(t.data) > t.max {
		t.data = t.data[len(t.data)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
