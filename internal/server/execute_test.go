package server_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func TestSearchThenDescribeThenExecuteReturnsAValueJoinedFromTwoUpstreamCalls(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	found := call(t, session, "search", map[string]any{"query": "items owner"})
	described := call(t, session, "describe", map[string]any{"names": []string{"list_items", "get_user"}})
	got := execute(t, session, `const r = await list_items({status: "open"});
const u = await get_user({id: r.items[0].owner_id});
return {title: r.items[0].title, owner: u.name};`)

	if !strings.HasPrefix(text(t, found), "list_items(") {
		t.Errorf("search = %q, want list_items first", text(t, found))
	}
	if !strings.Contains(text(t, described), "declare function list_items(args: ListItemsArgs): Promise<ListItemsResult>;") ||
		!strings.Contains(text(t, described), "declare function get_user(") {
		t.Errorf("describe = %q, want both stubs", text(t, described))
	}
	if !got.OK || string(got.Result) != `{"owner":"Ann","title":"Fix login redirect"}` {
		t.Fatalf("ok=%v result=%s error=%+v, want the joined value", got.OK, got.Result, got.Error)
	}
	if len(got.Calls) != 2 || got.Calls[0].Name != "list_items" || got.Calls[0].Origin != "fake/list_items#1" ||
		got.Calls[1].Name != "get_user" || got.Calls[1].Origin != "fake/get_user#2" || got.Calls[1].Outcome != "ok" {
		t.Fatalf("calls = %+v, want list_items then get_user with their origins", got.Calls)
	}
}

func TestExecuteReturnsConsoleOutputInLogsAndNeverInTheResult(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, `console.log("step one"); console.warn("careful"); return 42;`)

	if !got.OK || string(got.Result) != "42" || strings.Join(got.Logs, "|") != "step one|[warn] careful" {
		t.Fatalf("ok=%v result=%s logs=%q, want 42 and both console lines", got.OK, got.Result, got.Logs)
	}
}

func TestExecuteOmitsOnlyFullCopiesOfTheReturnedResult(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, `const r = await list_items({status: "open"});
const result = {title: r.items[0].title, owner_id: r.items[0].owner_id};
console.log(result);
console.log("looked up the item");
return result;`)

	if !got.OK || string(got.Result) != `{"owner_id":7,"title":"Fix login redirect"}` ||
		strings.Join(got.Logs, "|") != "looked up the item" || len(got.Warnings) != 0 {
		t.Fatalf("ok=%v result=%s logs=%q warnings=%q", got.OK, got.Result, got.Logs, got.Warnings)
	}
}

func TestExecuteKeepsALogPrefixThatMatchesTheReturnedString(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{MaxLogBytes: 4}})
	session := h.connect(t, "")

	got := execute(t, session, `console.log("foobar"); return "foo";`)

	if !got.OK || !got.LogsTruncated || strings.Join(got.Logs, "|") != "foo" {
		t.Fatalf("ok=%v logs truncated=%v logs=%q, want the clipped log kept", got.OK, got.LogsTruncated, got.Logs)
	}
}

func TestExecuteReturnsAScriptErrorWithItsLine(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, "const a = 1;\nconst b = 2;\nthrow new TypeError(\"bad shape\");\n")

	if got.OK || got.Error == nil || got.Error.Type != "TypeError" || got.Error.Message != "bad shape" || got.Error.Line != 3 {
		t.Fatalf("ok=%v error=%+v, want a TypeError on line 3", got.OK, got.Error)
	}
	if string(got.Result) != "null" {
		t.Fatalf("result = %s, want null for a failed script", got.Result)
	}
}

func TestExecuteReportsATimeoutWhenTheScriptOutlivesTheWallTime(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{WallTime: time.Second}})
	session := h.connect(t, "")

	got := execute(t, session, `await slow_tool({ms: 20000}); return "late";`)

	if got.OK || got.Error == nil || got.Error.Type != "timeout" {
		t.Fatalf("ok=%v error=%+v, want a timeout", got.OK, got.Error)
	}
}

func TestExecuteFlagsAnOversizedResultAsTruncated(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{MaxResultBytes: 100}})
	session := h.connect(t, "")

	got := execute(t, session, `return "x".repeat(500);`)

	if !got.OK || !got.ResultTruncated || len(got.Result) > 110 {
		t.Fatalf("ok=%v truncated=%v result bytes=%d, want a truncated result of about 100 bytes", got.OK, got.ResultTruncated, len(got.Result))
	}
}

func TestExecuteFlagsOversizedLogsAsTruncated(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{MaxLogBytes: 50}})
	session := h.connect(t, "")

	got := execute(t, session, `for (let i = 0; i < 20; i++) console.log("line number " + i); return 1;`)

	if !got.OK || !got.LogsTruncated {
		t.Fatalf("ok=%v logs truncated=%v, want a flagged cut", got.OK, got.LogsTruncated)
	}
}

func TestExecuteGivesAToolErrorToTheScriptAsAnExceptionItCanCatch(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, `try { await always_fails({}); } catch (e) { return e.message; }`)

	if !got.OK || string(got.Result) != `"backend exploded: code 42"` || len(got.Calls) != 1 || got.Calls[0].Outcome != "error" {
		t.Fatalf("ok=%v result=%s calls=%+v, want the tool's message and one failed call", got.OK, got.Result, got.Calls)
	}
}

func TestExecuteRunsJavaScriptAndRefusesPythonWhenOnlyDenoRuns(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	js := call(t, session, "execute", map[string]any{"code": "return 1", "language": "javascript"})
	py := call(t, session, "execute", map[string]any{"code": "return 1", "language": "python"})
	described := call(t, session, "describe", map[string]any{"names": []string{"get_user"}, "language": "python"})

	if js.IsError || !strings.Contains(text(t, js), `"result":1`) {
		t.Errorf("javascript result = %s, want it to run and return 1", text(t, js))
	}
	if !py.IsError || !strings.Contains(text(t, py), "language") || !strings.Contains(text(t, py), "[typescript javascript]") {
		t.Errorf("python result = %s, want an error that names the language argument and the languages that run", text(t, py))
	}
	if !described.IsError || !strings.Contains(text(t, described), "[typescript javascript]") {
		t.Errorf("describe in python = %s, want the same refusal, since no runner executes python", text(t, described))
	}
}

func TestPythonScriptThroughServeJoinsTwoToolResults(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	got := execute(t, session, "r = await list_items(status='open')\nu = await get_user(id=r['items'][0]['owner_id'])\n{'title': r['items'][0]['title'], 'owner': u['name']}")

	if !got.OK || string(got.Result) != `{"owner":"Ann","title":"Fix login redirect"}` {
		t.Fatalf("ok=%v result=%s error=%+v, want the joined value", got.OK, got.Result, got.Error)
	}
	if len(got.Calls) != 2 || got.Calls[0].Origin != "fake/list_items#1" || got.Calls[1].Origin != "fake/get_user#2" {
		t.Fatalf("calls = %+v, want list_items then get_user with their origins", got.Calls)
	}
}

func TestPythonPrintGoesToLogsAndPythonErrorsKeepTheirLine(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	printed := execute(t, session, "print('step one')\n7")
	failed := execute(t, session, "a = 1\nb = {}['missing']\n")

	if !printed.OK || string(printed.Result) != "7" || strings.Join(printed.Logs, "|") != "step one" {
		t.Errorf("ok=%v result=%s logs=%q, want 7 with the printed line in the logs", printed.OK, printed.Result, printed.Logs)
	}
	if failed.OK || failed.Error == nil || failed.Error.Type != "KeyError" || failed.Error.Line != 2 {
		t.Errorf("ok=%v error=%+v, want a KeyError on line 2", failed.OK, failed.Error)
	}
}

func TestServerWithBothRunnersRoutesEachLanguageToItsOwn(t *testing.T) {
	h := start(t, setup{withDeno: true, withPython: true})
	session := h.connect(t, "")

	ts := call(t, session, "execute", map[string]any{"code": "return 1 + 1", "language": "typescript"})
	py := call(t, session, "execute", map[string]any{"code": "1 + 2", "language": "python"})

	if ts.IsError || !strings.Contains(text(t, ts), `"result":2`) || py.IsError || !strings.Contains(text(t, py), `"result":3`) {
		t.Fatalf("typescript = %s, python = %s, want 2 and 3", text(t, ts), text(t, py))
	}
}

func TestHiddenWriteFunctionIsAbsentFromSearchAndDescribeAndUndefinedInTheScript(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	searched := call(t, session, "search", map[string]any{"query": "create"})
	described := call(t, session, "describe", map[string]any{"names": []string{"create_item"}})
	got := execute(t, session, `return typeof create_item;`)

	if strings.Contains(text(t, searched), "create_item") {
		t.Errorf("search = %q, want create_item absent", text(t, searched))
	}
	if !strings.Contains(text(t, described), `unknown function "create_item"`) {
		t.Errorf("describe = %q, want create_item unknown", text(t, described))
	}
	if !got.OK || string(got.Result) != `"undefined"` {
		t.Errorf("typeof create_item = %s, want undefined", got.Result)
	}
}

func TestForgedCallToAHiddenFunctionIsRefusedAndLogged(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, `
const answered = new Promise((resolve) => self.addEventListener("message", (e) => { if (e.data.id === 99) resolve(e.data); }));
self.postMessage({ t: "call", id: 99, name: "create_item", args: JSON.stringify({ title: "forged" }) });
const reply = await answered;
return { ok: reply.ok, error: reply.error };`)

	if !got.OK || string(got.Result) != `{"error":"function create_item is not available to this script","ok":false}` {
		t.Fatalf("ok=%v result=%s error=%+v, want the forged call refused", got.OK, got.Result, got.Error)
	}
	if len(got.Calls) != 1 || got.Calls[0].Name != "create_item" || got.Calls[0].Outcome != "refused" || got.Calls[0].Origin != "" {
		t.Fatalf("calls = %+v, want one refused call with no origin", got.Calls)
	}
	refused := h.logs.linesWithMsg(t, "call")
	if len(refused) != 1 || refused[0]["function"] != "create_item" || refused[0]["outcome"] != "refused" || refused[0]["level"] != "WARN" {
		t.Fatalf("call log lines = %v, want one WARN line for the refused create_item", refused)
	}
	if strings.Contains(h.logs.String(), "forged") {
		t.Fatalf("the logs carry the forged call's arguments:\n%s", h.logs.String())
	}
}

func TestAllowWritesExposesAWriteFunctionToSearchDescribeAndTheScript(t *testing.T) {
	h := start(t, setup{withDeno: true, policy: policy.Config{AllowWrites: []string{"create_item"}}})
	session := h.connect(t, "")

	searched := call(t, session, "search", map[string]any{"query": "create"})
	got := execute(t, session, `return await create_item({title: "From a script"});`)

	if !strings.HasPrefix(text(t, searched), "create_item(") {
		t.Errorf("search = %q, want create_item listed", text(t, searched))
	}
	if !got.OK || string(got.Result) != `"created item 4: From a script"` {
		t.Errorf("ok=%v result=%s error=%+v, want the created item", got.OK, got.Result, got.Error)
	}
}

func TestDenyBeatsAllowAndAllowWritesForSearchAndTheScript(t *testing.T) {
	h := start(t, setup{withDeno: true, policy: policy.Config{
		Allow: []string{"list_*", "create_item"}, AllowWrites: []string{"create_item"}, Deny: []string{"create_*", "list_items"},
	}})
	session := h.connect(t, "")

	searched := call(t, session, "search", map[string]any{"query": ""})
	got := execute(t, session, `return [typeof create_item, typeof list_items];`)

	if strings.Contains(text(t, searched), "create_item") || strings.Contains(text(t, searched), "list_items") {
		t.Errorf("search = %q, want both denied functions absent", text(t, searched))
	}
	if !got.OK || string(got.Result) != `["undefined","undefined"]` {
		t.Errorf("result = %s, want both undefined", got.Result)
	}
}

func TestExecuteDoesNotChargeTheWaitForASlotToTheScriptsWallTime(t *testing.T) {
	// One hold leaves over two seconds of wall time for a slow engine start.
	const wallTime, hold = 5 * time.Second, 2800
	started := make(chan struct{}, 4)
	h := start(t, setup{withDeno: true, maxConcurrent: 1, queueWait: 30 * time.Second, maxQueued: 4,
		limits: runner.Limits{WallTime: wallTime}, wrapExecutor: func(inner server.Executor) server.Executor {
			return startSignal{inner: inner, started: started}
		}})
	session := h.connect(t, "")
	holdCode := fmt.Sprintf(`await slow_tool({ms: %d}); return "done";`, hold)
	running := executeInBackground(session, holdCode)
	within(t, waitTimeout, "the first script to start", started)

	// Each of these two runs for 2.8s, so the last waits behind two for about 5.6s: longer than
	// the 5s wall_time it would have under a wall clock that started at arrival.
	behind := []<-chan outcome{executeInBackground(session, holdCode), executeInBackground(session, holdCode)}
	var replies []reply
	for _, done := range append([]<-chan outcome{running}, behind...) {
		got := within(t, waitTimeout, "a script's reply", done)
		if got.err != nil {
			t.Fatalf("a call failed: %v", got.err)
		}
		replies = append(replies, got.reply)
	}

	for i, got := range replies {
		if !got.OK || string(got.Result) != `"done"` {
			t.Errorf("script %d = %+v error=%+v, want it to finish after its wait", i, got, got.Error)
		}
	}
	longest := 0.0
	for _, row := range h.logs.linesWithMsg(t, "script") {
		queued, _ := row["queued_ms"].(float64)
		longest = max(longest, queued)
	}
	if longest < float64(wallTime.Milliseconds()) {
		t.Errorf("the longest wait was %.0f ms, want more than the %s wall_time so that the test shows the wait is not charged", longest, wallTime)
	}
}

func TestExecuteAnswersBusyInsteadOfQueueingWhenQueueingIsOffAndEverySlotIsInUse(t *testing.T) {
	started := make(chan struct{}, 4)
	h := start(t, setup{withDeno: true, maxConcurrent: 1, wrapExecutor: func(inner server.Executor) server.Executor {
		return startSignal{inner: inner, started: started}
	}})
	session := h.connect(t, "")
	slow := executeInBackground(session, `await slow_tool({ms: 2000}); return "slow done";`)
	within(t, waitTimeout, "the slow script to start", started)

	busy := execute(t, session, `return 1;`)
	slowOut := within(t, waitTimeout, "the slow script's reply", slow)
	first := slowOut.reply
	if slowOut.err != nil {
		t.Fatalf("the slow script's call failed: %v", slowOut.err)
	}
	again := execute(t, session, `return 2;`)

	if busy.OK || busy.Error == nil || busy.Error.Type != "busy" || !strings.Contains(busy.Error.Message, "retry") {
		t.Fatalf("reply = %+v error=%+v, want a busy error that says to retry", busy, busy.Error)
	}
	if !first.OK || string(first.Result) != `"slow done"` {
		t.Fatalf("the running script ended with %+v, want it to finish normally", first)
	}
	if !again.OK {
		t.Fatalf("a script after the slot freed = %+v, want it to run", again)
	}
}
