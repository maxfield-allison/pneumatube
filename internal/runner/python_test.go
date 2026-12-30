package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestPythonReturnsValueComputedFromTwoCalls(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{
		"list_issues": `[{"id":1,"state":"opened"},{"id":2,"state":"closed"},{"id":3,"state":"opened"}]`,
		"get_user":    `{"name":"ann"}`,
	})

	res := executePython(t, sup, fx, `
issues = await list_issues(state="opened")
user = await get_user(id=7)
{"opened": len([i for i in issues if i["state"] == "opened"]), "who": user["name"]}
`, runner.Limits{})

	wantOK(t, res, `{"opened":2,"who":"ann"}`)
	if len(res.Calls) != 2 || res.Calls[0].Name != "list_issues" || res.Calls[1].Name != "get_user" {
		t.Fatalf("calls = %+v, want list_issues then get_user", res.Calls)
	}
	if res.Calls[0].Outcome != runner.OutcomeOK || res.Calls[0].Bytes != 79 {
		t.Fatalf("first call = %+v, want ok with 79 bytes", res.Calls[0])
	}
}

func TestPythonPassesKeywordArgumentsToTheHandlerAsOneObject(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	var got atomic.Value
	req := runner.Request{
		Language:  runner.Python,
		Code:      `await find(state="opened", labels=["a", "b"], page=2)`,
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

func TestPythonResultIsTheValueOfTheFinalExpression(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	tests := []struct {
		name string
		code string
		want string
	}{
		{"final expression", "a = 20\nb = 22\na + b", `42`},
		{"top-level return", "a = 20\nreturn a + 22\n", `42`},
		{"a final assignment has no value", "a = 20\nb = a + 22", `null`},
		{"a statement after the expression", "a = 20\na + 22\nb = 1", `null`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantOK(t, res, tt.want)
		})
	}
}

func TestPythonCapturesPrintOutputInLogsAndNotInTheResult(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `
import sys
print("plain", 42, {"a": 1})
print("two\nlines")
print("no break", end="")
print("to stderr", file=sys.stderr)
"value"
`, runner.Limits{})

	wantOK(t, res, `"value"`)
	want := []string{"plain 42 {'a': 1}", "two", "lines", "[error] to stderr", "no break"}
	if strings.Join(res.Logs, "|") != strings.Join(want, "|") {
		t.Fatalf("logs = %q, want %q", res.Logs, want)
	}
	if res.IgnoredLines != 0 {
		t.Fatalf("ignored lines = %d, want 0: print output must not reach stdout", res.IgnoredLines)
	}
}

func TestPythonReturnsTypeMessageAndLineOfARaisedException(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `a = 1
b = 2
raise ValueError(f"value {a + b} is out of range")
`, runner.Limits{})

	wantError(t, res, "ValueError")
	if res.Error.Message != "value 3 is out of range" || res.Error.Line != 3 {
		t.Fatalf("error = %+v, want message %q on line 3", res.Error, "value 3 is out of range")
	}
}

func TestPythonReturnsTheLineInsideTheFunctionThatFailed(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `def ratio(a, b):
    return a / b

rows = [ratio(4, 2), ratio(1, 0)]
rows
`, runner.Limits{})

	wantError(t, res, "ZeroDivisionError")
	if res.Error.Line != 2 {
		t.Fatalf("error = %+v, want line 2", res.Error)
	}
}

func TestPythonReturnsSyntaxErrorWithLine(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	tests := []struct {
		name     string
		code     string
		wantLine int
	}{
		{"bad parameter list", "a = 1\nb = 2\ndef f(:\n    pass\n", 3},
		{"missing operand", "a = 1\nb = a +\nc = 3\n", 2},
		{"unterminated string", "a = 1\nb = 'abc\n", 2},
		{"missing indent", "if True:\nx = 1\n", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantError(t, res, "SyntaxError")
			if res.Error.Line != tt.wantLine {
				t.Fatalf("error = %+v, want line %d", res.Error, tt.wantLine)
			}
		})
	}
}

func TestPythonReturnsTheCallsErrorWhenTheScriptDoesNotCatchIt(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      "x = 1\nawait fetch_page()\n",
		Functions: []string{"fetch_page"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			return nil, errors.New("upstream said 503")
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantError(t, res, "RuntimeError")
	if res.Error.Message != "upstream said 503" || res.Error.Line != 2 || len(res.Calls) != 1 || res.Calls[0].Outcome != runner.OutcomeError {
		t.Fatalf("error=%+v calls=%+v, want the upstream message on line 2 and one failed call", res.Error, res.Calls)
	}
}

func TestPythonLetsTheScriptCatchAFailedCall(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      "try:\n    await fetch_page()\nexcept Exception as e:\n    result = 'caught: ' + str(e)\nresult",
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

func TestPythonRunsParallelCallsAndKeepsTheirResultsApart(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      "import asyncio\nawait asyncio.gather(*[square(n=n) for n in [1, 2, 3, 4, 5, 6]])",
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

func TestPythonRunsCallsAtTheSameTimeWhenGathered(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	var inFlight, peak atomic.Int64
	req := runner.Request{
		Language:  runner.Python,
		Code:      "import asyncio\nawait asyncio.gather(*[slow() for _ in range(4)])\n'done'",
		Functions: []string{"slow"},
		Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			now := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				seen := peak.Load()
				if now <= seen || peak.CompareAndSwap(seen, now) {
					break
				}
			}
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
			}
			return json.RawMessage(`1`), nil
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `"done"`)
	if peak.Load() != 4 {
		t.Fatalf("at most %d calls were in flight at once, want all 4", peak.Load())
	}
}

func TestPythonGivesTheKeywordArgumentsMessageForAPositionalArgument(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"list_items": `[]`})

	res := executePython(t, sup, fx, "x = 1\nawait list_items(\"open\")\n", runner.Limits{})

	wantError(t, res, "TypeError")
	want := `list_items() takes keyword arguments only, for example list_items(status="open"); got 1 positional argument`
	if res.Error.Message != want || res.Error.Line != 2 {
		t.Fatalf("error = %+v, want %q on line 2", res.Error, want)
	}
	if len(fx.calledNames()) != 0 || len(res.Calls) != 0 {
		t.Fatalf("handler saw %v and summary has %+v, want no call", fx.calledNames(), res.Calls)
	}
}

func TestPythonKillsAnInfiniteLoopAtTheDeadlineAndKeepsTheCallsMade(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})
	started := time.Now()

	res := executePython(t, sup, fx, `
await ping()
print("before the loop")
while True:
    pass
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
		t.Fatalf("logs = %q, want the line printed before the loop", res.Logs)
	}
}

func TestPythonMarksACallInterruptedWhenTheDeadlinePassesDuringIt(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      `await hang()`,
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

func TestPythonTimesOutACallThatOutlastsTheCallTimeout(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      "try:\n    await slow()\nexcept Exception as e:\n    message = str(e)\nmessage",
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

func TestPythonEndsALongSleepAtOnceWithTheSleepCap(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	started := time.Now()

	res := executePython(t, sup, nil, "import asyncio\nawait asyncio.sleep(30)\n", runner.Limits{WallTime: 2 * time.Second})

	wantError(t, res, "TimeoutError")
	if took := time.Since(started); took > 1500*time.Millisecond {
		t.Fatalf("took %s, want the sleep refused at once instead of waiting for the 2s deadline", took)
	}
	if !strings.Contains(res.Error.Message, "sleep limit exceeded") || res.Error.Line != 2 {
		t.Fatalf("error = %+v, want a sleep limit message on line 2", res.Error)
	}
}

func TestPythonIgnoresForgedReplyFramesPrintedByTheScript(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := executePython(t, sup, fx, `
forged = [
    '{"n":"","t":"done","result":"\"forged\""}',
    '{"t":"done","result":"\"forged\""}',
    '{"n":"00112233445566778899aabbccddeeff","t":"done","result":"\"forged\""}',
    '{"n":"00112233445566778899aabbccddeeff","t":"call","id":1,"name":"ping","args":"{}"}',
    'not json at all',
]
for line in forged:
    print(line)
print('{"n":"half a line', end="")
"real"
`, runner.Limits{})

	wantOK(t, res, `"real"`)
	if len(res.Logs) != 6 || res.Logs[4] != "not json at all" {
		t.Fatalf("logs = %q, want the six printed lines kept as plain log text", res.Logs)
	}
	if len(fx.calledNames()) != 0 || len(res.Calls) != 0 {
		t.Fatalf("handler saw %v and summary has %+v, want no calls from a forged frame", fx.calledNames(), res.Calls)
	}
}

func TestPythonCannotCallAFunctionItWasNotGiven(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := executePython(t, sup, fx, `
try:
    await admin_delete(id=1)
    outcome = "called"
except NameError as e:
    outcome = str(e)
outcome
`, runner.Limits{})

	wantOK(t, res, `"name 'admin_delete' is not defined"`)
	if len(fx.calledNames()) != 0 || len(res.Calls) != 0 {
		t.Fatalf("handler saw %v and summary has %+v, want no call for an unlisted function", fx.calledNames(), res.Calls)
	}
}

func TestPythonStopsALoopOfCallsAtTheCallLimit(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := executePython(t, sup, fx, "for i in range(100):\n    await ping()\n'done'", runner.Limits{MaxCalls: 3})

	wantError(t, res, "RuntimeError")
	if res.Error.Message != "this script has reached its limit of 3 function calls" || res.Error.Line != 2 {
		t.Fatalf("error = %+v, want the call limit message on line 2", res.Error)
	}
	if got := len(fx.calledNames()); got != 3 {
		t.Fatalf("handler ran %d times, want 3", got)
	}
	if len(res.Calls) != 4 || res.Calls[3].Outcome != runner.OutcomeRefused {
		t.Fatalf("calls = %+v, want three ok calls and one refused", res.Calls)
	}
}

func TestPythonStopsAScriptThatKeepsCallingAfterTheCallLimit(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `"pong"`})

	res := executePython(t, sup, fx, `
for i in range(5000):
    try:
        await ping()
    except RuntimeError:
        pass
"done"
`, runner.Limits{MaxCalls: 3})

	wantError(t, res, "RuntimeError")
	if !strings.Contains(res.Error.Message, "suspension limit") {
		t.Fatalf("error = %+v, want Monty's suspension limit to end the loop", res.Error)
	}
	if got := len(fx.calledNames()); got != 3 {
		t.Fatalf("handler ran %d times, want 3", got)
	}
}

func TestPythonTruncatesAnOversizedResultAndFlagsIt(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `"y" * 1000`, runner.Limits{MaxResultBytes: 100})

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

func TestPythonTruncatesAResultWithoutSplittingACharacter(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `"é" * 20000`, runner.Limits{})

	var text string
	if !res.OK || !res.ResultTruncated || json.Unmarshal(res.Value, &text) != nil {
		t.Fatalf("ok=%v truncated=%v value=%.40s, want a truncated JSON string", res.OK, res.ResultTruncated, res.Value)
	}
	if want := `"` + strings.Repeat("é", 16383); text != want {
		t.Fatalf("result text is %d bytes, want %d: the limit is 32768 and a character may not be split", len(text), len(want))
	}
}

func TestPythonKeepsAResultThatFitsTheLimitExactly(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `"z" * 8`, runner.Limits{MaxResultBytes: 10})

	wantOK(t, res, `"zzzzzzzz"`)
	if res.ResultTruncated {
		t.Fatalf("a 10-byte result was flagged as truncated at a 10-byte limit")
	}
}

func TestPythonTruncatesLogsAtTheLimitAndFlagsThem(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "for i in range(10):\n    print('a' * 20)\n1", runner.Limits{MaxLogBytes: 50})

	wantOK(t, res, `1`)
	want := []string{strings.Repeat("a", 20), strings.Repeat("a", 20), strings.Repeat("a", 7)}
	if strings.Join(res.Logs, "|") != strings.Join(want, "|") || !res.LogsTruncated {
		t.Fatalf("logs = %q truncated=%v, want %q truncated", res.Logs, res.LogsTruncated, want)
	}
}

func TestPythonRefusesCallArgumentsOverTheSizeLimit(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"ping": `1`})

	res := executePython(t, sup, fx, "try:\n    await ping(text='x' * (2 << 20))\nexcept Exception as e:\n    message = str(e)\nmessage", runner.Limits{})

	wantOK(t, res, `"the arguments of ping are larger than 1048576 bytes"`)
	if len(fx.calledNames()) != 0 {
		t.Fatalf("handler saw %v, want no calls", fx.calledNames())
	}
}

func TestPythonRefusesACallResultOverTheSizeLimit(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	req := runner.Request{
		Language:  runner.Python,
		Code:      "try:\n    await big()\nexcept Exception as e:\n    message = str(e)\nmessage",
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

func TestPythonStartsADifferentProcessForEachScript(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	first := executePython(t, sup, nil, "leftover = 'set'\nleftover", runner.Limits{})
	second := executePython(t, sup, nil, "try:\n    leftover\n    seen = 'leaked'\nexcept NameError:\n    seen = 'none'\nseen", runner.Limits{})

	wantOK(t, first, `"set"`)
	wantOK(t, second, `"none"`)
}

func TestPythonEndsAMemoryHogAsAMemoryError(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "rows = []\nwhile True:\n    rows.append('x' * 1000)\n", runner.Limits{MaxHeapMiB: 32})

	wantError(t, res, "MemoryError")
	if !strings.Contains(res.Error.Message, "memory limit exceeded") {
		t.Fatalf("error = %+v, want a memory limit message", res.Error)
	}
}

func TestPythonEndsOneHugeAllocationAsAMemoryError(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "big = 'a' * (10 ** 10)\nlen(big)", runner.Limits{})

	wantError(t, res, "MemoryError")
	if res.Error.Line != 1 {
		t.Fatalf("error = %+v, want line 1", res.Error)
	}
}

func TestPythonEndsDeepRecursionAsARecursionError(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "def descend(n):\n    return descend(n + 1)\ndescend(0)", runner.Limits{})

	wantError(t, res, "RecursionError")
	if res.Error.Message != "maximum recursion depth exceeded" || res.Error.Line != 2 {
		t.Fatalf("error = %+v, want the recursion message on line 2", res.Error)
	}
}

func TestPythonKeepsTheScriptInsideTheSandbox(t *testing.T) {
	t.Setenv("PNEUMATUBE_TEST_SECRET", "hunter2")
	sup := newPythonSupervisor(t)
	tests := []struct {
		name        string
		code        string
		wantType    string
		wantMessage string
	}{
		{"environment variable", "import os\nos.getenv('PNEUMATUBE_TEST_SECRET')", "RuntimeError", "'os.getenv' is not supported in this environment"},
		{"whole environment", "import os\nos.environ['PNEUMATUBE_TEST_SECRET']", "RuntimeError", "'os.environ' is not supported in this environment"},
		{"shell command", "import os\nos.system('id')", "unsupported_feature", "os.system is not available in this sandbox"},
		{"file read", "open('/etc/hostname').read()", "PermissionError", "Permission denied: '/etc/hostname'"},
		{"file read through pathlib", "import pathlib\npathlib.Path('/etc/passwd').read_text()", "PermissionError", "Permission denied: '/etc/passwd'"},
		{"directory listing", "import os\nos.listdir('/')", "PermissionError", "Permission denied: '/'"},
		{"dynamic import", "__import__('os')", "unsupported_feature", "the Python builtin __import__ is not available in this sandbox"},
		{"subprocess module", "import subprocess\nsubprocess.run(['id'])", "unsupported_feature", "the standard-library module subprocess is not available in this sandbox"},
		{"socket module", "import socket\nsocket.socket()", "unsupported_feature", "the standard-library module socket is not available in this sandbox"},
		{"ctypes module", "import ctypes\nctypes.CDLL(None)", "unsupported_feature", "the standard-library module ctypes is not available in this sandbox"},
		{"class walk", "().__class__.__bases__", "AttributeError", "'tuple' object has no attribute '__class__'"},
		{"subclass walk", "object.__subclasses__()", "AttributeError", "type object 'object' has no attribute '__subclasses__'"},
		{"function globals", "(lambda: 0).__globals__", "AttributeError", "'function' object has no attribute '__globals__'"},
		{"builtins object", "__builtins__", "NameError", "name '__builtins__' is not defined"},
		{"eval of a dynamic import", "eval(\"__import__('os')\")", "unsupported_feature", "the Python builtin __import__ is not available in this sandbox"},
		{"exec of an environment read", "exec(\"import os\\nr = os.getenv('PNEUMATUBE_TEST_SECRET')\")", "RuntimeError", "'os.getenv' is not supported in this environment"},
		{"eval of a file read", "eval(\"open('/etc/hostname').read()\")", "PermissionError", "Permission denied: '/etc/hostname'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantError(t, res, tt.wantType)
			if res.Error.Message != tt.wantMessage {
				t.Fatalf("message = %q, want %q", res.Error.Message, tt.wantMessage)
			}
			if strings.Contains(string(res.Value), "hunter2") {
				t.Fatalf("the secret reached the result: %s", res.Value)
			}
		})
	}
}

func TestPythonRunsEvalAndExecOnlyInsideTheSandbox(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "exec('total = 40')\neval('total + 2')", runner.Limits{})

	wantOK(t, res, `42`)
}

func TestPythonReportsWhatIsMissingFromTheInterpreterAsAnUnsupportedFeature(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	tests := []struct {
		name        string
		code        string
		wantMessage string
	}{
		{"generator function", "def numbers():\n    yield 1\nlist(numbers())", "generators and `yield` are not supported in this sandbox; rewrite: build a list and return it, or use a list comprehension"},
		{"del statement", "rows = [1, 2]\ndel rows[0]\nrows", "the `del` statement is not supported in this sandbox; rewrite: use list.pop(index) or dict.pop(key), or build a new container without the item"},
		{"next on a generator expression", "first = next(n for n in [1, 2, 3])\nfirst", "next() on a generator expression is not supported; generator expressions are evaluated as lists in this sandbox, so rewrite it as next(iter(...)) or index the list"},
		{"gather keyword argument", "import asyncio\nawait asyncio.gather(return_exceptions=True)", "asyncio.gather with keyword arguments such as return_exceptions=True is not supported in this sandbox; rewrite: wrap each call in a small async function that catches its own exception, and gather those"},
		{"missing builtin", "ascii('x')", "the Python builtin ascii is not available in this sandbox"},
		{"missing standard-library module", "import textwrap\ntextwrap.dedent('x')", "the standard-library module textwrap is not available in this sandbox"},
		{"missing asyncio function", "import asyncio\nawait asyncio.wait_for(asyncio.sleep(0), 1)", "asyncio.wait_for is not available in this sandbox; await the call directly, since the script's wall-clock limit already bounds it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantError(t, res, runner.ErrTypeUnsupportedFeature)
			if res.Error.Message != tt.wantMessage || res.Error.Line < 1 {
				t.Fatalf("error = %+v, want message %q with a line", res.Error, tt.wantMessage)
			}
		})
	}
}

func TestPythonRewritesTheUnsupportedFeaturesItSuggests(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, `
first = next(iter(n for n in [1, 2, 3]))
rows = [1, 2, 3]
rows.pop(0)
squares = [n * n for n in rows]
(first, squares)
`, runner.Limits{})

	wantOK(t, res, `[1,[4,9]]`)
}

func TestPythonKeepsAMissingThirdPartyModuleAsAModuleNotFoundError(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)

	res := executePython(t, sup, nil, "import requests\nrequests.get('x')", runner.Limits{})

	wantError(t, res, "ModuleNotFoundError")
	if want := "No module named 'requests'; the sandbox has part of the standard library and no installed packages"; res.Error.Message != want {
		t.Fatalf("message = %q, want %q", res.Error.Message, want)
	}
}

func TestPythonConvertsValuesJSONCannotSpell(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	tests := []struct {
		name string
		code string
		want string
	}{
		{"tuple", `(1, "a", (2, 3))`, `[1,"a",[2,3]]`},
		{"set", `{3, 1, 2}`, `[1,2,3]`},
		{"frozenset", `frozenset(["b", "a"])`, `["a","b"]`},
		{"set of mixed types is ordered by repr", `{2, "a", 1}`, `["a",1,2]`},
		{"datetime", "import datetime\ndatetime.datetime(2026, 11, 25, 10, 30, 5)", `"2026-11-25T10:30:05"`},
		{"datetime with a zone", "import datetime\ndatetime.datetime(2026, 11, 25, 10, 30, tzinfo=datetime.timezone.utc)", `"2026-11-25T10:30:00+00:00"`},
		{"date", "import datetime\ndatetime.date(2026, 11, 25)", `"2026-11-25"`},
		{"dictionary with integer keys", `{1: "x", 2: "y"}`, `{"1":"x","2":"y"}`},
		{"large integer", `2 ** 70`, `1180591620717411303424`},
		{"float", `[1.5, 2.0]`, `[1.5,2.0]`},
		{"non-ASCII text", `"é☃"`, `"é☃"`},
		{"nested structure", `{"a": [{"b": None}, True]}`, `{"a":[{"b":null},true]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantOK(t, res, tt.want)
		})
	}
}

func TestPythonRefusesAResultJSONCannotSpell(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	tests := []struct {
		name        string
		code        string
		wantMessage string
	}{
		{"bytes", `b"ab"`, "the script's return value is not JSON: bytes values cannot be sent as JSON; call .decode() on them first"},
		{"timedelta", "import datetime\ndatetime.timedelta(hours=3)", "the script's return value is not JSON: timedelta values cannot be sent as JSON; use .total_seconds()"},
		{"not a number", `float("nan")`, "the script's return value is not JSON: Out of range float values are not JSON compliant: nan"},
		{"tuple key", `{(1, 2): "x"}`, "the script's return value is not JSON: keys must be str, int, float, bool or None, not tuple"},
		{"class instance", "class Point:\n    pass\nPoint()", "the script's return value is not JSON: a value of type MontyClassProxy cannot be sent as JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			res := executePython(t, sup, nil, tt.code, runner.Limits{})

			wantError(t, res, runner.ErrTypeInvalidResult)
			if res.Error.Message != tt.wantMessage {
				t.Fatalf("message = %q, want %q", res.Error.Message, tt.wantMessage)
			}
		})
	}
}

func TestPythonConvertsArgumentsJSONCannotSpellBeforeTheCall(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	var got atomic.Value
	req := runner.Request{
		Language:  runner.Python,
		Code:      "import datetime\nawait echo(items=(1, 2), tags={'b', 'a'}, when=datetime.datetime(2026, 11, 25, 10, 0), table={1: 'x'})",
		Functions: []string{"echo"},
		Handler: func(_ context.Context, _ int, _ string, args json.RawMessage) (json.RawMessage, error) {
			got.Store(string(args))
			return json.RawMessage(`null`), nil
		},
	}

	res, err := sup.Execute(context.Background(), req)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantOK(t, res, `null`)
	if want := `{"items":[1,2],"tags":["a","b"],"when":"2026-11-25T10:00:00","table":{"1":"x"}}`; got.Load() != want {
		t.Fatalf("handler got %v, want %s", got.Load(), want)
	}
}

func TestPythonRaisesATypeErrorAtTheCallForAnArgumentJSONCannotSpell(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"echo": `null`})

	res := executePython(t, sup, fx, "try:\n    await echo(raw=b'ab')\nexcept TypeError as e:\n    message = str(e)\nmessage", runner.Limits{})

	wantOK(t, res, `"echo: the arguments are not JSON-serializable: bytes values cannot be sent as JSON; call .decode() on them first"`)
	if len(fx.calledNames()) != 0 {
		t.Fatalf("handler saw %v, want no call", fx.calledNames())
	}
}

func TestPythonReceivesResultsAsPlainValues(t *testing.T) {
	t.Parallel()
	sup := newPythonSupervisor(t)
	fx := newFixture(map[string]string{"get_row": `{"id": 7, "tags": ["a"], "score": 1.5, "gone": null, "ok": true}`})

	res := executePython(t, sup, fx, "row = await get_row()\n[type(row['id']).__name__, type(row['score']).__name__, row['gone'], row['ok'], row['tags'][0]]", runner.Limits{})

	wantOK(t, res, `["int","float",null,true,"a"]`)
}

func TestOneSupervisorRunsBothEngines(t *testing.T) {
	t.Parallel()
	both, err := runner.New(runner.Config{
		Engines: runner.AllEngines(), DenoPath: denotest.Require(t), PythonPath: pythontest.Require(t),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := both.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	py := executeAs(t, both, runner.Python, nil, `"from python"`, runner.Limits{})
	ts := executeAs(t, both, runner.TypeScript, nil, `return "from typescript";`, runner.Limits{})

	wantOK(t, py, `"from python"`)
	wantOK(t, ts, `"from typescript"`)
	if got := both.Languages(); len(got) != 3 || got[0] != runner.TypeScript || got[1] != runner.JavaScript || got[2] != runner.Python {
		t.Fatalf("languages = %v, want typescript, javascript, python", got)
	}
}

func TestSupervisorRefusesALanguageItDoesNotServe(t *testing.T) {
	t.Parallel()
	denoOnly := newSupervisor(t)
	pythonOnly := newPythonSupervisor(t)
	tests := []struct {
		name string
		sup  *runner.Supervisor
		lang runner.Language
		want string
	}{
		{"python on a Deno supervisor", denoOnly, runner.Python, `this runner does not serve "python"; it serves typescript, javascript`},
		{"typescript on a Python supervisor", pythonOnly, runner.TypeScript, `this runner does not serve "typescript"; it serves python`},
		{"javascript on a Python supervisor", pythonOnly, runner.JavaScript, `this runner does not serve "javascript"; it serves python`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := tt.sup.Execute(context.Background(), runner.Request{Language: tt.lang, Code: "1"})

			if !errors.Is(err, runner.ErrInvalidRequest) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want ErrInvalidRequest saying %q", err, tt.want)
			}
		})
	}
}

func BenchmarkExecuteTrivialPythonScript(b *testing.B) {
	sup, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EnginePython}, PythonPath: pythontest.Require(b)})
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	b.Cleanup(func() { _ = sup.Close() })
	var startup, duration float64
	b.ResetTimer()
	for range b.N {
		res, err := sup.Execute(context.Background(), runner.Request{Language: runner.Python, Code: `1`})
		if err != nil || !res.OK {
			b.Fatalf("res=%+v err=%v", res, err)
		}
		startup += res.StartupMS
		duration += res.DurationMS
	}
	b.ReportMetric(startup/float64(b.N), "startup-ms/op")
	b.ReportMetric(duration/float64(b.N), "script-ms/op")
}
