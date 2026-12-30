package remote_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// unavailableCall is the failure of a call whose upstream cannot be reached, with its guidance.
func unavailableCall() error {
	return guidance.Wrap(errors.New("echo: the upstream is unavailable"),
		guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250})
}

func TestAScriptSeesTheSameKindAndRetryAnswerLocallyAndThroughTheService(t *testing.T) {
	sup := newSupervisor(t)
	addr := startService(t, sup, remote.ServiceConfig{})
	executors := map[string]runner.Executor{"local process": sup, "runner service": newClient(t, addr)}
	for name, exec := range executors {
		t.Run(name, func(t *testing.T) {
			req := runner.Request{
				Language: runner.TypeScript, Functions: []string{"echo"},
				Code: `try { await echo({}); } catch (e) { return [e.message, e.kind, e.retry, e.retryAfterMs]; }`,
				Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
					return nil, unavailableCall()
				},
			}

			res, err := exec.Execute(t.Context(), req)

			if err != nil || !res.OK {
				t.Fatalf("Execute: ok=%v err=%v error=%+v", res.OK, err, res.Error)
			}
			if want := `["echo: the upstream is unavailable","unavailable","later",250]`; string(res.Value) != want {
				t.Errorf("result = %s, want %s", res.Value, want)
			}
			if got := res.Calls[0].Info; got != (guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250}) {
				t.Errorf("summary info = %+v, want the call's guidance", got)
			}
		})
	}
}

func TestAScriptIsToldTheSameWaitLocallyAndThroughTheServiceForAFailureAPauseCures(t *testing.T) {
	sup := newSupervisor(t)
	addr := startService(t, sup, remote.ServiceConfig{})
	executors := map[string]runner.Executor{"local process": sup, "runner service": newClient(t, addr)}
	stuck := func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	down := func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
		return nil, guidance.Wrap(errors.New("echo: the upstream is unavailable"), guidance.OfKind(guidance.KindUnavailable))
	}
	tests := []struct {
		name       string
		handler    runner.CallHandler
		retryAfter time.Duration
		want       string
	}{
		{"an upstream that is down", down, 1500 * time.Millisecond, `["unavailable","later",1500]`},
		{"a call that timed out in the service", stuck, 1500 * time.Millisecond, `["timeout","later",1500]`},
		{"no wait configured", down, 0, `["unavailable","later",null]`},
	}
	for name, exec := range executors {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				req := runner.Request{
					Language: runner.TypeScript, Functions: []string{"echo"}, Handler: tt.handler, RetryAfter: tt.retryAfter,
					Limits: runner.Limits{CallTimeout: 100 * time.Millisecond},
					Code:   `try { await echo({}); } catch (e) { return [e.kind, e.retry, e.retryAfterMs ?? null]; }`,
				}

				res, err := exec.Execute(t.Context(), req)

				if err != nil || !res.OK {
					t.Fatalf("Execute: ok=%v err=%v error=%+v", res.OK, err, res.Error)
				}
				if string(res.Value) != tt.want {
					t.Errorf("result = %s, want %s", res.Value, tt.want)
				}
			})
		}
	}
}

func TestServiceRefusesAWaitOutOfRange(t *testing.T) {
	addr := startService(t, newBlockingExecutor(), remote.ServiceConfig{})
	for name, line := range map[string]string{
		"negative":      `{"t":"execute","v":1,"language":"typescript","code":"return 1","retry_after_ms":-1}`,
		"over the most": `{"t":"execute","v":1,"language":"typescript","code":"return 1","retry_after_ms":300001}`,
	} {
		t.Run(name, func(t *testing.T) {
			frame := exchange(t, addr, line)

			if frame["t"] != "failed" || frame["code"] != "invalid_request" {
				t.Fatalf("answer = %v, want a failed frame with code invalid_request", frame)
			}
		})
	}
}

func TestClientSendsTheGuidanceOfAFailedCallInItsResultFrame(t *testing.T) {
	answers := make(chan map[string]any, 3)
	addr := scriptedService(t, func(conn net.Conn, r *bufio.Reader) {
		// A call whose handler fails with guidance, one that fails with none, and one for a
		// function the request never named.
		for i, name := range []string{"echo", "plain", "secret"} {
			_, _ = fmt.Fprintf(conn, `{"t":"call","id":%d,"seq":%d,"name":%q,"args":{}}`+"\n", i+1, i+1, name)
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
	req := runner.Request{
		Language: runner.TypeScript, Code: "return 1", Functions: []string{"echo", "plain"},
		Handler: func(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
			if name == "echo" {
				return nil, unavailableCall()
			}
			return nil, errors.New("no guidance for this one")
		},
	}

	res, err := newClient(t, addr).Execute(t.Context(), req)

	if err != nil || !res.OK {
		t.Fatalf("Execute: ok=%v error=%v", res.OK, err)
	}
	withGuidance, without, refused := <-answers, <-answers, <-answers
	if withGuidance["kind"] != "unavailable" || withGuidance["retry"] != "later" || withGuidance["retry_after_ms"] != float64(250) {
		t.Errorf("result frame = %v, want kind unavailable, retry later and retry_after_ms 250", withGuidance)
	}
	if _, has := without["kind"]; has || without["error"] != "no guidance for this one" {
		t.Errorf("result frame = %v, want the message and no kind", without)
	}
	if refused["kind"] != "refused" || refused["retry"] != "no" {
		t.Errorf("result frame = %v, want a local refusal of kind refused", refused)
	}
}

// When a result frame has no guidance, the service keeps working and the
// script sees the message alone.
func TestServiceAcceptsAResultFrameWithNoGuidanceFromAnOlderClient(t *testing.T) {
	addr := startService(t, newSupervisor(t), remote.ServiceConfig{})
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(waitLimit)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}
	code := `try { await echo({}); } catch (e) { return [e.message, e.kind === undefined, e.retry === undefined]; }`
	request, err := json.Marshal(map[string]any{"t": "execute", "v": 1, "language": "typescript", "code": code, "functions": []string{"echo"}})
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	_, _ = fmt.Fprintf(conn, "%s\n", request)
	if _, err := r.ReadBytes('\n'); err != nil { // the call frame
		t.Fatalf("reading the call: %v", err)
	}

	_, _ = fmt.Fprintln(conn, `{"t":"result","id":1,"ok":false,"error":"echo is down"}`)

	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("reading the final frame: %v", err)
	}
	var final struct {
		T      string `json:"t"`
		Result struct {
			OK     bool            `json:"ok"`
			Result json.RawMessage `json:"result"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &final); err != nil {
		t.Fatal(err)
	}
	if want := `["echo is down",true,true]`; !final.Result.OK || string(final.Result.Result) != want {
		t.Fatalf("final frame = %s, want the script to return %s", line, want)
	}
}
