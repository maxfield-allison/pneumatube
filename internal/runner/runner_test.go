package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestReturnsValueComputedFromTwoCalls(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{
		"list_issues": `[{"id":1,"state":"opened"},{"id":2,"state":"closed"},{"id":3,"state":"opened"}]`,
		"get_user":    `{"name":"ann"}`,
	})

	res := execute(t, sup, fx, `
const issues = await list_issues({state: "opened"});
const user = await get_user({id: 7});
return { opened: issues.filter((i) => i.state === "opened").length, who: user.name };
`, runner.Limits{})

	wantOK(t, res, `{"opened":2,"who":"ann"}`)
	if len(res.Calls) != 2 || res.Calls[0].Name != "list_issues" || res.Calls[1].Name != "get_user" {
		t.Fatalf("calls = %+v, want list_issues then get_user", res.Calls)
	}
	if res.Calls[0].Outcome != runner.OutcomeOK || res.Calls[0].Bytes != 79 {
		t.Fatalf("first call = %+v, want ok with 79 bytes", res.Calls[0])
	}
}

func TestPassesArgumentsToTheHandlerUnchanged(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	var got atomic.Value
	req := runner.Request{
		Language:  runner.JavaScript,
		Code:      `return await find({state: "opened", labels: ["a", "b"], page: 2});`,
		Functions: []string{"find"},
		Handler: func(_ context.Context, _ int, _ string, args json.RawMessage) (json.RawMessage, error) {
			got.Store(string(args))
			return json.RawMessage(`"found"`), nil
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"found"`)
	if want := `{"state":"opened","labels":["a","b"],"page":2}`; got.Load() != want {
		t.Fatalf("handler got %v, want %s", got.Load(), want)
	}
}

func TestRunsTypeScriptTypeAnnotations(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `
interface Point { x: number; y: number }
const add = (a: Point, b: Point): Point => ({ x: a.x + b.x, y: a.y + b.y });
const total: Point = add({ x: 1, y: 2 }, { x: 10, y: 20 });
return total as Point;
`, runner.Limits{})

	wantOK(t, res, `{"x":11,"y":22}`)
}

func TestRunsJavaScript(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := executeAs(t, sup, runner.JavaScript, nil, `return [1, 2, 3].map((n) => n * 2);`, runner.Limits{})

	wantOK(t, res, `[2,4,6]`)
}

func TestReturnsTypeMessageAndLineOfAThrownError(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `const a = 1;
const b = 2;
throw new RangeError("value " + (a + b) + " is out of range");
`, runner.Limits{})

	wantError(t, res, "RangeError")
	if res.Error.Message != "value 3 is out of range" || res.Error.Line != 3 {
		t.Fatalf("error = %+v, want message %q on line 3", res.Error, "value 3 is out of range")
	}
}

func TestReturnsLineOfAnErrorThrownInATypeScriptScript(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `type Row = { id: number };
const rows: Row[] = [];
const first: Row = rows[0];
return first.id;
`, runner.Limits{})

	wantError(t, res, "TypeError")
	if res.Error.Line != 4 {
		t.Fatalf("error = %+v, want line 4", res.Error)
	}
}

func TestReturnsSyntaxErrorWithLine(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, "const a = 1;\nconst b = ;\nreturn a;\n", runner.Limits{})

	wantError(t, res, "SyntaxError")
	if res.Error.Line != 2 {
		t.Fatalf("error = %+v, want line 2", res.Error)
	}
}

func TestReturnsAnErrorTheScriptCouldNotCatchFromACallThatFailed(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `return await fetch_page({});`,
		Functions: []string{"fetch_page"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			return nil, errors.New("upstream said 503")
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantError(t, res, "Error")
	if res.Error.Message != "upstream said 503" || len(res.Calls) != 1 || res.Calls[0].Outcome != runner.OutcomeError {
		t.Fatalf("error=%+v calls=%+v, want the upstream message and one failed call", res.Error, res.Calls)
	}
}

func TestLetsTheScriptCatchAFailedCall(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `try { await fetch_page({}); } catch (e) { return "caught: " + e.message; }`,
		Functions: []string{"fetch_page"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			return nil, errors.New("upstream said 503")
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"caught: upstream said 503"`)
}

func TestRunsParallelCallsAndKeepsTheirResultsApart(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `const rows = await Promise.all([1, 2, 3, 4, 5, 6].map((n) => square({n}))); return rows;`,
		Functions: []string{"square"},
		Handler: func(_ context.Context, _ int, _ string, args json.RawMessage) (json.RawMessage, error) {
			var in struct{ N int }
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			return json.Marshal(in.N * in.N)
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `[1,4,9,16,25,36]`)
	if len(res.Calls) != 6 {
		t.Fatalf("calls = %+v, want 6", res.Calls)
	}
}

// gatheredHandler answers every call with 1 once all of want calls have started, so that a script
// that issues them together has them all in flight at once, as a slow upstream would.
func gatheredHandler(want int32) runner.CallHandler {
	var started atomic.Int32
	all := make(chan struct{})
	return func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		if started.Add(1) == want {
			close(all)
		}
		select {
		case <-all:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return json.RawMessage(`1`), nil
	}
}

func rounds(res runner.Result) []int {
	got := make([]int, len(res.Calls))
	for i, c := range res.Calls {
		got[i] = c.Round
	}
	return got
}

func TestPutsCallsThatOverlapInOneRoundAndCallsThatWaitInTheNext(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	tests := []struct {
		name       string
		code       string
		handler    runner.CallHandler
		wantRounds []int
		wantTotal  int
	}{
		{
			name: "a chain of calls is one round each",
			code: `await step({}); await step({}); await step({}); return 1;`,
			handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`1`), nil
			},
			wantRounds: []int{1, 2, 3}, wantTotal: 3,
		},
		{
			name:       "an eight-way fan-out is one round",
			code:       `await Promise.all([1, 2, 3, 4, 5, 6, 7, 8].map(() => step({}))); return 1;`,
			handler:    gatheredHandler(8),
			wantRounds: []int{1, 1, 1, 1, 1, 1, 1, 1}, wantTotal: 1,
		},
		{
			name:       "a call that needs the fan-out's results opens the next round",
			code:       `await Promise.all([1, 2, 3].map(() => step({}))); await step({}); return 1;`,
			handler:    gatheredHandler(3),
			wantRounds: []int{1, 1, 1, 2}, wantTotal: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := sup.Execute(context.Background(), runner.Request{
				Language: runner.TypeScript, Code: tt.code, Functions: []string{"step"}, Handler: tt.handler,
			})

			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			wantOK(t, res, `1`)
			if got := rounds(res); !slices.Equal(got, tt.wantRounds) || res.Rounds != tt.wantTotal {
				t.Errorf("rounds = %v of %d, want %v of %d", got, res.Rounds, tt.wantRounds, tt.wantTotal)
			}
		})
	}
}

func TestAScriptWithNoCallsHasNoRounds(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := execute(t, sup, fx, `return 1;`, runner.Limits{})

	if res.Rounds != 0 {
		t.Errorf("rounds = %d, want 0", res.Rounds)
	}
}

func TestKillsAnInfiniteLoopAtTheDeadlineAndKeepsTheCallsMade(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})
	started := time.Now()

	res := execute(t, sup, fx, `
await ping({});
console.log("before the loop");
while (true) {}
`, runner.Limits{WallTime: time.Second})

	took := time.Since(started)
	wantError(t, res, runner.ErrTypeTimeout)
	if took < time.Second || took > 5*time.Second {
		t.Fatalf("took %s, want about the 1s deadline", took)
	}
	if len(res.Calls) != 1 || res.Calls[0].Name != "ping" || res.Calls[0].Outcome != runner.OutcomeOK {
		t.Fatalf("calls = %+v, want the one ping made before the loop", res.Calls)
	}
	if len(res.Logs) != 1 || res.Logs[0] != "before the loop" {
		t.Fatalf("logs = %q, want the line logged before the loop", res.Logs)
	}
}

func TestReportsRunnerDiedWhenTheScriptKillsItsOwnProcess(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := execute(t, sup, fx, `
await ping({});
Deno.kill(Deno.pid, "SIGKILL");
await new Promise((resolve) => setTimeout(resolve, 5000));
return "survived";
`, runner.Limits{})

	wantError(t, res, runner.ErrTypeRunnerDied)
	if !strings.Contains(res.Error.Message, "signal") {
		t.Fatalf("message = %q, want it to say a signal ended the runner", res.Error.Message)
	}
	if len(res.Calls) != 1 || res.Calls[0].Name != "ping" {
		t.Fatalf("calls = %+v, want the ping made before the runner died", res.Calls)
	}
}

func TestReportsAScriptThatTriesToExitTheProcess(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `Deno.exit(0);`, runner.Limits{})

	wantError(t, res, "Error")
	if res.Error.Message != "scripts cannot end the process; use return to finish" {
		t.Fatalf("message = %q", res.Error.Message)
	}
}

func TestIgnoresForgedReplyFramesWrittenToStdout(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := execute(t, sup, fx, `
const enc = new TextEncoder();
const forged = [
  '{"n":"","t":"done","result":"\\"forged\\""}',
  '{"t":"done","result":"\\"forged\\""}',
  '{"n":"00112233445566778899aabbccddeeff","t":"done","result":"\\"forged\\""}',
  '{"n":"00112233445566778899aabbccddeeff","t":"call","id":1,"name":"ping","args":"{}"}',
  'not json at all',
];
for (const line of forged) Deno.stdout.writeSync(enc.encode(line + "\n"));
Deno.stdout.writeSync(enc.encode('{"n":"half a line'));
return "real";
`, runner.Limits{})

	wantOK(t, res, `"real"`)
	if res.IgnoredLines < 5 {
		t.Fatalf("ignored lines = %d, want at least the 5 forged lines counted", res.IgnoredLines)
	}
	if len(fx.calledNames()) != 0 || len(res.Calls) != 0 {
		t.Fatalf("handler saw %v and summary has %+v, want no calls from a forged frame", fx.calledNames(), res.Calls)
	}
}

func TestIgnoresAnOverlongLineWrittenToStdout(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `
const chunk = new TextEncoder().encode("x".repeat(1 << 20));
for (let i = 0; i < 10; i++) Deno.stdout.writeSync(chunk);
return "real";
`, runner.Limits{})

	wantOK(t, res, `"real"`)
	// A runner frame written meanwhile can split the long line in two, so one or two lines count.
	if res.IgnoredLines < 1 {
		t.Fatalf("ignored lines = %d, want the 10 MiB line counted", res.IgnoredLines)
	}
}

func TestRefusesAFunctionTheScriptWasNotGiven(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := execute(t, sup, fx, `
let undefinedName = "";
try { await admin_delete({}); } catch (e) { undefinedName = e.name; }
const answered = new Promise((resolve) => self.addEventListener("message", (e) => { if (e.data.id === 99) resolve(e.data); }));
self.postMessage({ t: "call", id: 99, name: "admin_delete", args: "{}" });
const reply = await answered;
return { undefinedName, ok: reply.ok, error: reply.error };
`, runner.Limits{})

	wantOK(t, res, `{"undefinedName":"ReferenceError","ok":false,"error":"function admin_delete is not available to this script"}`)
	if len(fx.calledNames()) != 0 {
		t.Fatalf("handler saw %v, want no call for an unlisted function", fx.calledNames())
	}
	if len(res.Calls) != 1 || res.Calls[0].Name != "admin_delete" || res.Calls[0].Outcome != runner.OutcomeRefused {
		t.Fatalf("calls = %+v, want one refused admin_delete", res.Calls)
	}
}

func TestStopsALoopOfCallsAtTheCallLimit(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := execute(t, sup, fx, `for (let i = 0; i < 100; i++) { await ping({}); } return "done";`,
		runner.Limits{MaxCalls: 3})

	wantError(t, res, "Error")
	if res.Error.Message != "this script has reached its limit of 3 function calls" {
		t.Fatalf("message = %q", res.Error.Message)
	}
	if got := len(fx.calledNames()); got != 3 {
		t.Fatalf("handler ran %d times, want 3", got)
	}
	if len(res.Calls) != 4 || res.Calls[3].Outcome != runner.OutcomeRefused {
		t.Fatalf("calls = %+v, want three ok calls and one refused", res.Calls)
	}
}

func TestStopsALoopOfCallsAtTheDefaultCallLimit(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `1`})

	res := execute(t, sup, fx, `for (let i = 0; i < 1000; i++) { await ping({}); } return "done";`, runner.Limits{})

	wantError(t, res, "Error")
	if got := len(fx.calledNames()); got != 50 {
		t.Fatalf("handler ran %d times, want the default limit of 50", got)
	}
}

func TestTruncatesAnOversizedResultAndFlagsIt(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `return "y".repeat(1000);`, runner.Limits{MaxResultBytes: 100})

	if !res.OK || !res.ResultTruncated {
		t.Fatalf("ok=%v truncated=%v error=%+v, want ok and truncated", res.OK, res.ResultTruncated, res.Error)
	}
	var text string
	if err := json.Unmarshal(res.Value, &text); err != nil {
		t.Fatalf("result %s is not a JSON string: %v", res.Value, err)
	}
	if want := `"` + strings.Repeat("y", 99); text != want {
		t.Fatalf("result text = %q, want the first 100 bytes of the serialized value", text)
	}
}

func TestTruncatesAResultAtTheDefaultLimitWithoutSplittingACharacter(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `return "é".repeat(20000);`, runner.Limits{})

	var text string
	if !res.OK || !res.ResultTruncated || json.Unmarshal(res.Value, &text) != nil {
		t.Fatalf("ok=%v truncated=%v value=%.40s, want a truncated JSON string", res.OK, res.ResultTruncated, res.Value)
	}
	if want := `"` + strings.Repeat("é", 16383); text != want {
		t.Fatalf("result text is %d bytes, want %d: the limit is 32768 and a character may not be split", len(text), len(want))
	}
}

func TestKeepsAResultThatFitsTheLimitExactly(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `return "z".repeat(8);`, runner.Limits{MaxResultBytes: 10})

	wantOK(t, res, `"zzzzzzzz"`)
	if res.ResultTruncated {
		t.Fatalf("a 10-byte result was flagged as truncated at a 10-byte limit")
	}
}

func TestCapturesConsoleOutputInLogsAndNotInTheResult(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `
console.log("plain", 42, {a: 1});
console.info("info line");
console.warn("careful");
console.error(new Error("bad"));
console.table([{a: 1}]);
return "value";
`, runner.Limits{})

	wantOK(t, res, `"value"`)
	want := []string{`plain 42 {"a":1}`, "info line", "[warn] careful", "[error] Error: bad", `[{"a":1}]`}
	if strings.Join(res.Logs, "|") != strings.Join(want, "|") {
		t.Fatalf("logs = %q, want %q", res.Logs, want)
	}
	if res.IgnoredLines != 0 {
		t.Fatalf("ignored lines = %d, want 0: console output must not reach stdout", res.IgnoredLines)
	}
}

func TestTruncatesLogsAtTheLimitAndFlagsThem(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `for (let i = 0; i < 10; i++) console.log("a".repeat(20)); return 1;`,
		runner.Limits{MaxLogBytes: 50})

	wantOK(t, res, `1`)
	want := []string{strings.Repeat("a", 20), strings.Repeat("a", 20), strings.Repeat("a", 7)}
	if strings.Join(res.Logs, "|") != strings.Join(want, "|") || !res.LogsTruncated {
		t.Fatalf("logs = %q truncated=%v, want %q truncated", res.Logs, res.LogsTruncated, want)
	}
}

func TestTruncatesLogsAtTheDefaultLimit(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `console.log("b".repeat(100000)); return 1;`, runner.Limits{})

	wantOK(t, res, `1`)
	if len(res.Logs) != 1 || len(res.Logs[0]) != runner.DefaultMaxLogBytes-1 || !res.LogsTruncated {
		t.Fatalf("logs = %d entries, first %d bytes, truncated=%v; want one entry of %d bytes", len(res.Logs), len(res.Logs[0]), res.LogsTruncated, runner.DefaultMaxLogBytes-1)
	}
}

func TestRefusesCodeOverTheSizeLimitWithoutRunningIt(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `return 1; // `+strings.Repeat("x", 100), runner.Limits{MaxCodeBytes: 100})

	wantError(t, res, runner.ErrTypeCodeTooLarge)
	if res.StartupMS != 0 {
		t.Fatalf("startup = %v ms, want no process started", res.StartupMS)
	}
}

func TestRefusesCodeOverTheDefaultSizeLimitAndAcceptsCodeAtIt(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	atLimit := "return 1; //" + strings.Repeat("x", runner.DefaultMaxCodeBytes-len("return 1; //"))

	over := execute(t, sup, nil, atLimit+"x", runner.Limits{})
	at := execute(t, sup, nil, atLimit, runner.Limits{})

	wantError(t, over, runner.ErrTypeCodeTooLarge)
	wantOK(t, at, `1`)
}

func TestTimesOutACallThatOutlastsTheCallTimeout(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `try { await slow({}); } catch (e) { return e.message; }`,
		Functions: []string{"slow"},
		Limits:    runner.Limits{CallTimeout: 200 * time.Millisecond},
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"slow timed out after 200ms"`)
	if len(res.Calls) != 1 || res.Calls[0].Outcome != runner.OutcomeTimeout {
		t.Fatalf("calls = %+v, want one timed-out call", res.Calls)
	}
}

func TestMarksACallInterruptedWhenTheDeadlinePassesDuringIt(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `await hang({});`,
		Functions: []string{"hang"},
		Limits:    runner.Limits{WallTime: 500 * time.Millisecond, CallTimeout: time.Minute},
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantError(t, res, runner.ErrTypeTimeout)
	if len(res.Calls) != 1 || res.Calls[0].Outcome != runner.OutcomeInterrupted {
		t.Fatalf("calls = %+v, want one interrupted call", res.Calls)
	}
}

func TestKeepsFailuresAndInterruptionsBeyondTheCallSummary(t *testing.T) {
	t.Parallel()
	req := runner.Request{
		Language: runner.TypeScript,
		Code: `
for (let i = 0; i < 1001; i++) await clean({});
for (let i = 0; i < 2; i++) {
  try { await broken({}); } catch (_) {}
}
pending({});
return 1;`,
		Functions: []string{"clean", "broken", "pending"},
		Limits:    runner.Limits{MaxCalls: 1004},
		Handler: func(ctx context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
			switch name {
			case "broken":
				return nil, errors.New("upstream failure")
			case "pending":
				<-ctx.Done()
				return nil, ctx.Err()
			default:
				return json.RawMessage("1"), nil
			}
		},
	}

	res, err := newSupervisor(t).Execute(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	wantOK(t, res, "1")
	if !res.OmittedCallErrorsComplete {
		t.Error("the runner did not confirm it checked for failures beyond the summary cap")
	}
	if res.OmittedCalls != 4 || !slices.Equal(res.OmittedCallErrorFunctions, []string{"broken", "pending"}) {
		t.Fatalf("omitted %d calls with failures in %v, want four calls with failures in broken and pending",
			res.OmittedCalls, res.OmittedCallErrorFunctions)
	}
}

func TestReportsCanceledWhenTheCallerGivesUp(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	res, err := sup.Execute(ctx, runner.Request{Language: runner.TypeScript, Code: `while (true) {}`})

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantError(t, res, runner.ErrTypeCanceled)
}

func TestFailsRemoteImports(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(`export default "remote code ran";`))
	}))
	t.Cleanup(server.Close)
	tests := []struct {
		name        string
		specifier   string
		wantMessage string
	}{
		{"local server", server.URL + "/mod.js", "Requires import access"},
		// Deno's default import allowlist includes this host; only --no-remote stops it.
		{"allowlisted host", "https://deno.land/std@0.224.0/path/mod.ts", "--no-remote is specified"},
		{"jsr package", "jsr:@std/path", "--no-remote is specified"},
		{"npm package", "npm:left-pad", "--no-npm is specified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := execute(t, sup, nil, `const m = await import("`+tt.specifier+`"); return typeof m;`, runner.Limits{})

			wantError(t, res, "TypeError")
			if !strings.Contains(res.Error.Message, tt.wantMessage) {
				t.Fatalf("message = %q, want it to contain %q", res.Error.Message, tt.wantMessage)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("an import reached the server %d times, want 0", hits.Load())
	}
}

func TestDeniesTheScriptEnvironmentFilesNetworkAndSubprocesses(t *testing.T) {
	t.Setenv("PNEUMATUBE_TEST_SECRET", "hunter2")
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(server.Close)
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("splitting the server address: %v", err)
	}
	tests := []struct {
		name string
		code string
		want string
	}{
		{"environment variable", `return Deno.env.get("PNEUMATUBE_TEST_SECRET");`, `Requires env access to "PNEUMATUBE_TEST_SECRET"`},
		{"whole environment", `return Deno.env.toObject();`, "Requires env access"},
		{"file read", `return await Deno.readTextFile("/etc/hostname");`, `Requires read access to "/etc/hostname"`},
		{"file write", `await Deno.writeTextFile("pneumatube-escape.txt", "x"); return "written";`, `Requires write access to "pneumatube-escape.txt"`},
		{"file URL fetch", `return await (await fetch("file:///etc/hostname")).text();`, `Requires read access to "/etc/hostname"`},
		{"network fetch", `return await (await fetch("` + server.URL + `/x")).text();`, "Requires net access"},
		{"raw socket", `return await Deno.connect({hostname: "127.0.0.1", port: ` + port + `});`, "Requires net access"},
		{"subprocess", `return await new Deno.Command("/usr/bin/id").output();`, `Requires run access to "/usr/bin/id"`},
		{"signal to another process", `return Deno.kill(1, "SIGTERM");`, "Requires run access"},
		{"node child_process", `const cp = await import("node:child_process"); return cp.execSync("id").toString();`, "Requires env access"},
	}
	sup := newSupervisor(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := execute(t, sup, nil, tt.code, runner.Limits{})

			wantError(t, res, "NotCapable")
			if !strings.Contains(res.Error.Message, tt.want) {
				t.Fatalf("message = %q, want it to contain %q", res.Error.Message, tt.want)
			}
		})
	}
	t.Run("permission prompt", func(t *testing.T) {
		t.Parallel()

		res := execute(t, sup, nil, `return (await Deno.permissions.request({name: "read", path: "/etc"})).state;`, runner.Limits{})

		wantOK(t, res, `"denied"`)
	})
	t.Cleanup(func() {
		if hits.Load() != 0 {
			t.Errorf("the script reached the network %d times, want 0", hits.Load())
		}
	})
}

func TestRejectsAnInvalidRequestWithoutStartingAnything(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	handler := func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) { return nil, nil }
	tests := []struct {
		name string
		req  runner.Request
	}{
		{"unknown language", runner.Request{Language: "ruby", Code: "1"}},
		{"upper-case function name", runner.Request{Language: runner.TypeScript, Functions: []string{"List"}, Handler: handler}},
		{"reserved function name", runner.Request{Language: runner.TypeScript, Functions: []string{"return"}, Handler: handler}},
		{"internal function name", runner.Request{Language: runner.TypeScript, Functions: []string{"__call"}, Handler: handler}},
		{"duplicate function name", runner.Request{Language: runner.TypeScript, Functions: []string{"a", "a"}, Handler: handler}},
		{"functions without a handler", runner.Request{Language: runner.TypeScript, Functions: []string{"a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := sup.Execute(context.Background(), tt.req)

			if !errors.Is(err, runner.ErrInvalidRequest) {
				t.Fatalf("error = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func TestRefusesCallArgumentsThatAreNotAnObject(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `1`})

	res := execute(t, sup, fx, `
const out = [];
for (const bad of [[1, 2], "text", 7, null]) {
  try { await ping(bad); out.push("accepted"); } catch (e) { out.push(e.name + ": " + e.message); }
}
return out;
`, runner.Limits{})

	wantOK(t, res, `["TypeError: ping takes one object argument","TypeError: ping takes one object argument","TypeError: ping takes one object argument","TypeError: ping takes one object argument"]`)
	if len(fx.calledNames()) != 0 {
		t.Fatalf("handler saw %v, want no calls", fx.calledNames())
	}
}

func TestRefusesCallArgumentsOverTheSizeLimit(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	fx := newFixture(map[string]string{"ping": `1`})

	res := execute(t, sup, fx, `
const errors = [];
for (const text of ["x".repeat(2 << 20), "é".repeat(600000)]) {
  try { await ping({text}); } catch (e) { errors.push(e.message); }
}
return errors;
`, runner.Limits{})

	wantOK(t, res, `["the arguments of ping are larger than 1048576 bytes","the arguments of ping are larger than 1048576 bytes"]`)
	if len(fx.calledNames()) != 0 {
		t.Fatalf("handler saw %v, want no calls", fx.calledNames())
	}
}

func TestRefusesACallResultOverTheSizeLimit(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `try { await big({}); } catch (e) { return e.message; }`,
		Functions: []string{"big"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`"` + strings.Repeat("x", 5<<20) + `"`), nil
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"the result of big is larger than 4194304 bytes"`)
}

func TestStartsADifferentProcessForEachScript(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	code := `const before = globalThis.leftover ?? "none"; globalThis.leftover = "set"; return before;`

	first := execute(t, sup, nil, code, runner.Limits{})
	second := execute(t, sup, nil, code, runner.Limits{})

	wantOK(t, first, `"none"`)
	wantOK(t, second, `"none"`)
}

func TestEndsARunawayAllocationAsRunnerDied(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)

	res := execute(t, sup, nil, `const a = []; for (;;) { a.push("x".repeat(1000000) + Math.random()); }`,
		runner.Limits{MaxHeapMiB: 64})

	wantError(t, res, runner.ErrTypeRunnerDied)
}

func TestTurnsAPanickingHandlerIntoACatchableError(t *testing.T) {
	t.Parallel()
	sup := newSupervisor(t)
	req := runner.Request{
		Language:  runner.TypeScript,
		Code:      `try { await boom({}); } catch (e) { return e.message; }`,
		Functions: []string{"boom"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			panic("secret internal detail")
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"boom failed unexpectedly"`)
}

func BenchmarkExecuteTrivialScript(b *testing.B) {
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: denotest.Require(b)})
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	b.Cleanup(func() { _ = sup.Close() })
	var startup, duration float64
	b.ResetTimer()
	for range b.N {
		res, err := sup.Execute(context.Background(), runner.Request{Language: runner.TypeScript, Code: `return 1;`})
		if err != nil || !res.OK {
			b.Fatalf("res=%+v err=%v", res, err)
		}
		startup += res.StartupMS
		duration += res.DurationMS
	}
	b.ReportMetric(startup/float64(b.N), "startup-ms/op")
	b.ReportMetric(duration/float64(b.N), "script-ms/op")
}
