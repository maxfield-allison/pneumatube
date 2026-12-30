package remote_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestExecuteReturnsTheSameResultLocallyAndThroughTheService(t *testing.T) {
	sup := newSupervisor(t)
	addr := startService(t, sup, remote.ServiceConfig{})
	executors := map[string]runner.Executor{"local process": sup, "runner service": newClient(t, addr)}
	const code = `const a = await first({}); const b = await second({n: 2}); console.log("added"); return a.n + b.n;`
	for name, exec := range executors {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(map[string]string{"first": `{"n":40}`, "second": `{"n":2}`})

			res, err := exec.Execute(t.Context(), request(fx, code, runner.Limits{}))

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if !res.OK || string(res.Value) != "42" {
				t.Fatalf("ok=%v result=%s error=%+v, want ok with result 42", res.OK, res.Value, res.Error)
			}
			if len(res.Logs) != 1 || res.Logs[0] != "added" {
				t.Fatalf("logs = %q, want [added]", res.Logs)
			}
			if len(res.Calls) != 2 || res.Calls[0].Name != "first" || res.Calls[1].Name != "second" || res.Calls[1].Outcome != runner.OutcomeOK {
				t.Fatalf("calls = %+v, want first then second, both ok", res.Calls)
			}
			if fx.calledCount() != 2 {
				t.Fatalf("handler ran %d times, want 2", fx.calledCount())
			}
		})
	}
}

func TestExecuteReportsAScriptErrorThroughTheService(t *testing.T) {
	client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))

	res, err := client.Execute(t.Context(), request(nil, `throw new TypeError("boom");`, runner.Limits{}))

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.OK || res.Error == nil || res.Error.Type != "TypeError" || res.Error.Message != "boom" || res.Value != nil {
		t.Fatalf("ok=%v error=%+v result=%s, want a TypeError boom failure with no value", res.OK, res.Error, res.Value)
	}
}

func TestExecuteReportsATimeoutThroughTheService(t *testing.T) {
	client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))

	res, err := client.Execute(t.Context(), request(nil, `while (true) {}`, runner.Limits{WallTime: 300 * time.Millisecond}))

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.OK || res.Error == nil || res.Error.Type != runner.ErrTypeTimeout {
		t.Fatalf("ok=%v error=%+v, want a timeout failure", res.OK, res.Error)
	}
}

func TestExecuteRefusesCodeOverTheLimitWithoutConnecting(t *testing.T) {
	// Nothing listens here: the refusal must come from the client's own check.
	client := newClient(t, unusedAddress(t))

	res, err := client.Execute(t.Context(), request(nil, strings.Repeat("x", 100), runner.Limits{MaxCodeBytes: 10}))

	if err != nil || res.OK || res.Error == nil || res.Error.Type != runner.ErrTypeCodeTooLarge {
		t.Fatalf("result=%+v error=%v, want a code_too_large result and no error", res.Error, err)
	}
}

func TestExecuteRejectsAnInvalidRequest(t *testing.T) {
	client := newClient(t, unusedAddress(t))
	req := runner.Request{Language: runner.TypeScript, Code: "return 1", Functions: []string{"Bad-Name"}, Handler: newFixture(nil).handle}

	_, err := client.Execute(t.Context(), req)

	if !errors.Is(err, runner.ErrInvalidRequest) {
		t.Fatalf("error = %v, want ErrInvalidRequest", err)
	}
}

func TestExecuteReportsAnUnreachableService(t *testing.T) {
	client := newClient(t, unusedAddress(t))

	_, err := client.Execute(t.Context(), request(nil, "return 1", runner.Limits{}))

	if !errors.Is(err, remote.ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
}

// recordingExecutor wraps an Executor and reports each Result it produces.
type recordingExecutor struct {
	inner   runner.Executor
	results chan runner.Result
}

func (r *recordingExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	res, err := r.inner.Execute(ctx, req)
	r.results <- res
	return res, err
}

func TestDroppingTheConnectionStopsTheRunningScript(t *testing.T) {
	rec := &recordingExecutor{inner: newSupervisor(t), results: make(chan runner.Result, 1)}
	client := newClient(t, startService(t, rec, remote.ServiceConfig{}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inLoop := make(chan struct{})
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"ping"},
		// The call returns only once the script is running, so the loop is what gets stopped.
		Code: `await ping({}); while (true) {}`,
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			close(inLoop)
			return nil, nil
		},
		Limits: runner.Limits{WallTime: time.Minute},
	}
	clientDone := make(chan runner.Result, 1)
	go func() {
		res, _ := client.Execute(ctx, req) // the assertions below cover the outcome
		clientDone <- res
	}()
	waitFor(t, inLoop, "the script to call ping")

	cancel()

	serviceSide := receive(t, rec.results, "the service to finish the execution")
	if serviceSide.OK || serviceSide.Error == nil || serviceSide.Error.Type != runner.ErrTypeCanceled {
		t.Fatalf("service-side result: ok=%v error=%+v, want a canceled failure", serviceSide.OK, serviceSide.Error)
	}
	clientSide := receive(t, clientDone, "the client to return")
	if clientSide.OK || clientSide.Error == nil || clientSide.Error.Type != runner.ErrTypeCanceled {
		t.Fatalf("client-side result: ok=%v error=%+v, want a canceled failure", clientSide.OK, clientSide.Error)
	}
}

func TestServiceCancelsACallThatTimedOut(t *testing.T) {
	client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))
	handlerCanceled := make(chan struct{})
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"slow"},
		Code: `try { await slow({}); return "finished"; } catch (e) { return e.message; }`,
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			close(handlerCanceled)
			return nil, ctx.Err()
		},
		Limits: runner.Limits{CallTimeout: 200 * time.Millisecond},
	}

	res, err := client.Execute(t.Context(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	waitFor(t, handlerCanceled, "the handler's context to end")
	if !res.OK || !strings.Contains(string(res.Value), "timed out") {
		t.Fatalf("ok=%v result=%s error=%+v, want the script to see the call time out", res.OK, res.Value, res.Error)
	}
	if len(res.Calls) != 1 || res.Calls[0].Outcome != runner.OutcomeTimeout {
		t.Fatalf("calls = %+v, want one timed-out call", res.Calls)
	}
}

func TestServiceSendsNoMoreCallsAtOnceThanTheParallelLimitAndDoesNotChargeTheWait(t *testing.T) {
	client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))
	var mu sync.Mutex
	inFlight, peak := 0, 0
	req := runner.Request{
		Language: runner.TypeScript, Functions: []string{"work"},
		Code: `return (await Promise.all([work({}), work({}), work({}), work({})])).length;`,
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			mu.Lock()
			inFlight++
			peak = max(peak, inFlight)
			mu.Unlock()
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
			select {
			case <-time.After(200 * time.Millisecond):
				return json.RawMessage("1"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		// Four calls take two rounds of 200 ms when two run at once, which is more than the call
		// timeout; each call alone is well within it.
		Limits: runner.Limits{CallTimeout: 350 * time.Millisecond, MaxParallelCalls: 2},
	}

	res, err := client.Execute(t.Context(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.OK || string(res.Value) != "4" {
		t.Fatalf("ok=%v result=%s error=%+v, want all four calls to answer", res.OK, res.Value, res.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak != 2 {
		t.Errorf("the client served %d calls at once, want exactly 2", peak)
	}
}

// blockingExecutor holds each execution until released and says when one has started.
type blockingExecutor struct {
	started chan struct{}
	release chan struct{}
}

func newBlockingExecutor() *blockingExecutor {
	return &blockingExecutor{started: make(chan struct{}, 16), release: make(chan struct{})}
}

func (b *blockingExecutor) Execute(ctx context.Context, _ runner.Request) (runner.Result, error) {
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return runner.Result{OK: true, Value: json.RawMessage("1"), Logs: []string{}, Calls: []runner.CallSummary{}}, nil
}

func TestServiceRefusesAnExecutionOverTheConcurrencyLimit(t *testing.T) {
	exec := newBlockingExecutor()
	client := newClient(t, startService(t, exec, remote.ServiceConfig{MaxConcurrent: 2}))
	var running sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		running.Add(1)
		go func() {
			defer running.Done()
			_, err := client.Execute(t.Context(), request(nil, "return 1", runner.Limits{}))
			results <- err
		}()
	}
	for range 2 {
		receive(t, exec.started, "an execution to start")
	}

	_, err := client.Execute(t.Context(), request(nil, "return 1", runner.Limits{}))

	if !errors.Is(err, remote.ErrBusy) {
		t.Fatalf("third execution error = %v, want ErrBusy", err)
	}
	close(exec.release)
	running.Wait()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("an admitted execution failed: %v", err)
		}
	}
	if _, err := client.Execute(t.Context(), request(nil, "return 1", runner.Limits{})); err != nil {
		t.Fatalf("execution after the others finished: %v", err)
	}
}

// dial opens a raw connection to the service.
func dial(t *testing.T, addr string) (net.Conn, error) {
	t.Helper()
	d := net.Dialer{Timeout: waitLimit}
	return d.DialContext(t.Context(), "tcp", addr)
}

// exchange opens a raw connection, sends line, and returns the first frame the service answers.
func exchange(t *testing.T, addr, line string) map[string]any {
	t.Helper()
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}
	// An oversized frame is refused before it is all read, so the write may fail once the service answers.
	_, _ = fmt.Fprintf(conn, "%s\n", line)
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("reading the answer: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(answer, &frame); err != nil {
		t.Fatalf("the answer %q is not JSON: %v", answer, err)
	}
	return frame
}

func TestServiceRefusesAnOversizedFrame(t *testing.T) {
	addr := startService(t, newBlockingExecutor(), remote.ServiceConfig{MaxFrameBytes: remote.MinFrameBytes})
	huge := `{"t":"execute","v":1,"language":"typescript","code":"` + strings.Repeat("x", remote.MinFrameBytes+1) + `"}`

	frame := exchange(t, addr, huge)

	if frame["t"] != "failed" || frame["code"] != "frame_too_large" {
		t.Fatalf("answer = %v, want a failed frame with code frame_too_large", frame)
	}
}

func TestServiceRefusesABadRequest(t *testing.T) {
	addr := startService(t, newBlockingExecutor(), remote.ServiceConfig{})
	tests := []struct {
		name string
		line string
		code string
	}{
		{"not JSON", `hello`, "bad_frame"},
		{"a first frame that is neither execute nor ping", `{"t":"result","id":1}`, "bad_frame"},
		{"another protocol version", `{"t":"execute","v":2,"language":"typescript","code":"return 1"}`, "invalid_request"},
		{"no protocol version", `{"t":"execute","language":"typescript","code":"return 1"}`, "invalid_request"},
		{"a negative limit", `{"t":"execute","v":1,"language":"typescript","code":"return 1","limits":{"max_calls":-1}}`, "invalid_request"},
		{"a negative parallel call limit", `{"t":"execute","v":1,"language":"typescript","code":"return 1","limits":{"max_parallel_calls":-1}}`, "invalid_request"},
		{"limits too large for the frame bound", `{"t":"execute","v":1,"language":"typescript","code":"return 1","limits":{"max_result_bytes":100000000}}`, "limit_exceeded"},
		{"a language no runner has", `{"t":"execute","v":1,"language":"ruby","code":"return 1"}`, "invalid_request"},
		{"an invalid function name", `{"t":"execute","v":1,"language":"typescript","code":"return 1","functions":["Bad-Name"]}`, "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame := exchange(t, addr, tt.line)

			if frame["t"] != "failed" || frame["code"] != tt.code {
				t.Fatalf("answer = %v, want a failed frame with code %s", frame, tt.code)
			}
		})
	}
}

func TestServiceStopsAScriptWhenTheCallerSendsSomethingElse(t *testing.T) {
	exec := newBlockingExecutor()
	addr := startService(t, exec, remote.ServiceConfig{})
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}
	_, _ = fmt.Fprintln(conn, `{"t":"execute","v":1,"language":"typescript","code":"return 1"}`)
	receive(t, exec.started, "the execution to start")

	_, _ = fmt.Fprintln(conn, `{"t":"execute"}`)

	// The blocking executor only returns once its context ends, so a final frame means the script was stopped.
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil || !strings.Contains(string(answer), `"t":"done"`) {
		t.Fatalf("answer = %q, error = %v, want the final frame after the script was stopped", answer, err)
	}
}

func TestPing(t *testing.T) {
	client := newClient(t, startService(t, newBlockingExecutor(), remote.ServiceConfig{}))
	if err := client.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	err := newClient(t, unusedAddress(t)).Ping(t.Context())

	if !errors.Is(err, remote.ErrUnavailable) {
		t.Fatalf("Ping of a missing service: %v, want ErrUnavailable", err)
	}
}

// scriptedService accepts one connection, reads the request line and runs steps against it.
func scriptedService(t *testing.T, steps func(conn net.Conn, r *bufio.Reader)) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(waitLimit))
		r := bufio.NewReader(conn)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		steps(conn, r)
	}()
	return ln.Addr().String()
}

func TestClientAnswersOnlyTheCallsTheRequestAllows(t *testing.T) {
	answers := make(chan map[string]any, 4)
	addr := scriptedService(t, func(conn net.Conn, r *bufio.Reader) {
		// An allowed call, one for a function the request never named, then two more allowed
		// calls against a limit of two: the refused call does not count.
		for i, name := range []string{"allowed", "secret", "allowed", "allowed"} {
			_, _ = fmt.Fprintf(conn, `{"t":"call","id":%d,"name":%q,"args":{}}`+"\n", i+1, name)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var answer map[string]any
			_ = json.Unmarshal(line, &answer)
			answers <- answer
		}
		_, _ = fmt.Fprintln(conn, `{"t":"done","result":{"ok":true,"result":1}}`)
	})
	var calls []string
	req := runner.Request{
		Language: runner.TypeScript, Code: "return 1", Functions: []string{"allowed"},
		Handler: func(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
			calls = append(calls, name)
			return json.RawMessage(`"fine"`), nil
		},
		Limits: runner.Limits{MaxCalls: 2},
	}

	res, err := newClient(t, addr).Execute(t.Context(), req)

	if err != nil || !res.OK {
		t.Fatalf("Execute: ok=%v error=%v", res.OK, err)
	}
	first, second, third, fourth := <-answers, <-answers, <-answers, <-answers
	if first["ok"] != true || second["ok"] == true || third["ok"] != true || fourth["ok"] == true {
		t.Fatalf("answers = %v, %v, %v, %v, want ok, refused, ok, refused", first, second, third, fourth)
	}
	if len(calls) != 2 || calls[0] != "allowed" || calls[1] != "allowed" {
		t.Fatalf("handler saw %v, want only the two calls of allowed", calls)
	}
}

func TestClientStopsAfterAnsweringTheRefusalBudget(t *testing.T) {
	replies := make(chan int, 1)
	addr := scriptedService(t, func(conn net.Conn, r *bufio.Reader) {
		n := 0
		defer func() { replies <- n }()
		for attempt := 1; attempt <= 1001; attempt++ {
			if _, err := fmt.Fprintf(conn, "{\"t\":\"call\",\"id\":%d,\"name\":\"unlisted\",\"args\":{}}\n", attempt); err != nil {
				return
			}
			line, err := r.ReadBytes('\n')
			if err != nil || !strings.Contains(string(line), "\"kind\":\"refused\"") {
				return
			}
			n++
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	res, err := newClient(t, addr).Execute(ctx, runner.Request{Language: runner.TypeScript, Code: "return 1"})
	if err != nil || res.Error == nil || res.Error.Type != "limit_exceeded" {
		t.Fatalf("execution = %+v, %v, want limit_exceeded", res, err)
	}
	if got := <-replies; got != 1000 {
		t.Errorf("received %d refused replies, want 1000", got)
	}
}

func TestClientHoldsOnlyItsParallelCallsForAServiceThatReadsNoAnswers(t *testing.T) {
	const calls = 20
	addr := scriptedService(t, func(conn net.Conn, _ *bufio.Reader) {
		for id := 1; id <= calls; id++ {
			_, _ = fmt.Fprintf(conn, "{\"t\":\"call\",\"id\":%d,\"seq\":%d,\"name\":\"big\",\"args\":{}}\n", id, id)
		}
		<-t.Context().Done()
	})
	big := json.RawMessage(`"` + strings.Repeat("x", 4<<20-2) + `"`)
	var started atomic.Int64
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	_, err := newClient(t, addr).Execute(ctx, runner.Request{
		Language: runner.TypeScript, Code: "return 1", Functions: []string{"big"},
		Limits: runner.Limits{MaxCalls: calls, MaxParallelCalls: 2},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			started.Add(1)
			return big, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// The socket's buffers take the first answers; after that each one holds its slot.
	if got := started.Load(); got >= calls/2 {
		t.Errorf("ran %d of %d calls for a service that reads nothing, want most of them held back", got, calls)
	}
}

func TestClientEndsTheRunWhenTheServiceBreaksTheCallOrder(t *testing.T) {
	const call = `{"t":"call","id":1,"seq":1,"name":"work","args":{}}` + "\n"
	for _, tc := range []struct{ name, second, want string }{
		{"a call ID used twice", call, "reused call ID"},
		{"a call ID of zero", `{"t":"call","id":0,"seq":2,"name":"work","args":{}}` + "\n", "invalid or reused call ID"},
		{"a refusal after a call", `{"t":"failed","code":"busy","message":"busy"}` + "\n", "refusal after asking for a call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := scriptedService(t, func(conn net.Conn, r *bufio.Reader) {
				_, _ = io.WriteString(conn, call)
				_, _ = r.ReadBytes('\n') // the answer, so that the ID is no longer in use
				_, _ = io.WriteString(conn, tc.second)
				_, _ = r.ReadBytes('\n')
			})
			res, err := newClient(t, addr).Execute(t.Context(), runner.Request{
				Language: runner.TypeScript, Code: "return 1", Functions: []string{"work"},
				Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
					return json.RawMessage("1"), nil
				},
			})
			if err != nil || res.Error == nil || res.Error.Type != runner.ErrTypeRunnerDied || !strings.Contains(res.Error.Message, tc.want) {
				t.Errorf("result = %+v, %v, want runner_died naming %q", res.Error, err, tc.want)
			}
		})
	}
}

func TestClientRefusesCallArgumentsOverTheBoundWithoutCallingTheHandler(t *testing.T) {
	// One byte over the bound, then exactly the bound, then a small call against a limit of two
	// calls: the refused call does not count.
	const bound = runner.MaxCallArgsBytes
	argsOf := func(n int) string { return `{"k":"` + strings.Repeat("x", n-len(`{"k":""}`)) + `"}` }
	answers := make(chan map[string]any, 3)
	addr := scriptedService(t, func(conn net.Conn, r *bufio.Reader) {
		for i, args := range []string{argsOf(bound + 1), argsOf(bound), `{}`} {
			_, _ = fmt.Fprintf(conn, `{"t":"call","id":%d,"name":"allowed","args":%s}`+"\n", i+1, args)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var answer map[string]any
			_ = json.Unmarshal(line, &answer)
			answers <- answer
		}
		_, _ = fmt.Fprintln(conn, `{"t":"done","result":{"ok":true,"result":1}}`)
	})
	var sizes []int
	var mu sync.Mutex
	req := runner.Request{
		Language: runner.TypeScript, Code: "return 1", Functions: []string{"allowed"},
		Handler: func(_ context.Context, _ int, _ string, args json.RawMessage) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			sizes = append(sizes, len(args))
			return json.RawMessage(`"fine"`), nil
		},
		Limits: runner.Limits{MaxCalls: 2},
	}

	res, err := newClient(t, addr).Execute(t.Context(), req)

	if err != nil || !res.OK {
		t.Fatalf("Execute: ok=%v error=%v", res.OK, err)
	}
	first, second, third := <-answers, <-answers, <-answers
	if want := fmt.Sprintf("the arguments of allowed are larger than %d bytes", bound); first["ok"] == true || first["error"] != want {
		t.Errorf("answer to the oversized call = %v, want the error %q", first, want)
	}
	if second["ok"] != true || third["ok"] != true {
		t.Errorf("answers at the bound and after it = %v and %v, want both ok", second, third)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) != 2 || sizes[0] != bound || sizes[1] != 2 {
		t.Fatalf("handler saw argument sizes %v, want [%d 2]", sizes, bound)
	}
}

func TestExecuteReportsAConnectionThatEndsBeforeTheResult(t *testing.T) {
	addr := scriptedService(t, func(conn net.Conn, _ *bufio.Reader) { _ = conn.Close() })

	res, err := newClient(t, addr).Execute(t.Context(), request(nil, "return 1", runner.Limits{}))

	if err != nil || res.OK || res.Error == nil || res.Error.Type != runner.ErrTypeRunnerDied {
		t.Fatalf("result ok=%v error=%+v, err=%v, want a runner_died failure and no Go error", res.OK, res.Error, err)
	}
}

func TestNewServiceAndClientRejectBadConfiguration(t *testing.T) {
	if _, err := remote.NewService(nil, remote.ServiceConfig{}); err == nil {
		t.Error("NewService accepted a nil executor")
	}
	if _, err := remote.NewService(newBlockingExecutor(), remote.ServiceConfig{MaxConcurrent: -1}); err == nil {
		t.Error("NewService accepted a negative concurrency")
	}
	if _, err := remote.NewService(newBlockingExecutor(), remote.ServiceConfig{MaxFrameBytes: 1024}); err == nil {
		t.Error("NewService accepted a frame bound below the largest call result")
	}
	if _, err := remote.NewClient(remote.ClientConfig{Addr: "no-port"}); err == nil {
		t.Error("NewClient accepted an address without a port")
	}
}

// unusedAddress returns a loopback address that nothing listens on.
func unusedAddress(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return addr
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestConnectionCapClosesExcessPeersAndReusesFreedSlots(t *testing.T) {
	addr := startService(t, newBlockingExecutor(), remote.ServiceConfig{MaxConnections: 2})
	open := func() net.Conn {
		t.Helper()
		conn, err := dial(t, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	first, _ := open(), open()
	excess := open()
	if err := excess.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := excess.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("excess connection read %d bytes, %v, want EOF", n, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if err := newClient(t, addr).Ping(t.Context()); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("freed connection slot did not admit a probe: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
