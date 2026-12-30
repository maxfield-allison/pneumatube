package server_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// executeText runs a script and returns the text content the model reads.
func executeText(t *testing.T, session *mcp.ClientSession, code string) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: server.ToolExecute, Arguments: map[string]any{"code": code}})
	if err != nil {
		t.Fatal(err)
	}
	return text(t, res)
}

func TestValueMetricsFollowTheBytesAScriptKeptInTheSandbox(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	got := execute(t, session, `const r = await list_items({status: "open"}); const u = await get_user({id: r.items[0].owner_id}); return u.name;`)

	if !got.OK || len(got.Calls) != 2 {
		t.Fatalf("reply = %+v, want a script that succeeded with two calls", got)
	}
	first, second, returned := float64(got.Calls[0].Bytes), float64(got.Calls[1].Bytes), float64(len(got.Result))
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="ok"}`, first+second)
	wantSample(t, body, `pneumatube_returned_bytes_total{outcome="ok"}`, returned)
	wantSample(t, body, `pneumatube_withheld_bytes_total{outcome="ok"}`, first+second-returned)
	// Two chained calls: the first result is read in two later rounds and the second in one.
	wantSample(t, body, `pneumatube_compounded_withheld_bytes_total{outcome="ok"}`, first*2+second-returned)
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 1)
	wantSample(t, body, `pneumatube_calls_per_script_count`, 1)
	wantSample(t, body, `pneumatube_calls_per_script_sum`, 2)
	wantSample(t, body, `pneumatube_function_calls_total{function="list_items",outcome="ok"}`, 1)
	wantSample(t, body, `pneumatube_function_calls_total{function="get_user",outcome="ok"}`, 1)
}

func TestValueMetricsCountCallsThatOverlapAsOneRound(t *testing.T) {
	observer := newObserver(t)
	// Promise.all starts three calls, but a fast reply can arrive before the third
	// request reaches the dispatcher. Hold the fan-out until the calls really overlap.
	var arrivals atomic.Int32
	ready := make(chan struct{})
	h := start(t, setup{withDeno: true, observer: observer, wrapCaller: func(inner dispatch.Caller) dispatch.Caller {
		return callerFunc(func(ctx context.Context, tool string, args json.RawMessage) (upstream.Result, error) {
			if arrivals.Add(1) == 3 {
				close(ready)
			}
			select {
			case <-ready:
				return inner.CallTool(ctx, tool, args)
			case <-ctx.Done():
				return upstream.Result{}, ctx.Err()
			}
		})
	}})
	session := h.connect(t, "")

	fanOut := execute(t, session, `const r = await Promise.all([echo({text: "a"}), echo({text: "b"}), echo({text: "c"})]); return r.length;`)
	chained := execute(t, session, `await echo({text: "a"}); await echo({text: "b"}); return 1;`)

	if !fanOut.OK || len(fanOut.Calls) != 3 || !chained.OK || len(chained.Calls) != 2 {
		t.Fatalf("replies = %+v and %+v, want a fan-out of three calls and a chain of two", fanOut, chained)
	}
	body := scrape(t, observer)
	// The fan-out is one round and avoids no turn; the chain is two rounds and avoids one.
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 1)
	var fan, chain float64
	for _, c := range fanOut.Calls {
		fan += float64(c.Bytes)
	}
	first, second := float64(chained.Calls[0].Bytes), float64(chained.Calls[1].Bytes)
	chain = first*2 + second
	wantSample(t, body, `pneumatube_compounded_withheld_bytes_total{outcome="ok"}`, fan+chain-float64(len(fanOut.Result))-float64(len(chained.Result)))
}

func TestValueMetricsKeepAFailedScriptOutOfTheSavings(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")
	code := `const r = await list_items({status: "open"}); return nope(r);`

	got := execute(t, session, code)

	if got.OK || got.Error == nil || got.Error.Type != "ReferenceError" {
		t.Fatalf("reply = %+v, want a ReferenceError", got)
	}
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="ok"}`, 0)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="error"}`, float64(got.Calls[0].Bytes))
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 0)
	wantSample(t, body, `pneumatube_script_errors_total{kind="reference"}`, 1)
	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="error"}`, float64(len(code)))
	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="ok"}`, 0)
}

func TestScriptErrorsAreCountedByKind(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	execute(t, session, `return nope();`)
	execute(t, session, `return (;`)
	execute(t, session, `const x = 1; return x.y.z;`)
	execute(t, session, `return await always_fails({});`)
	execute(t, session, `throw new Error("my own words");`)

	body := scrape(t, observer)
	for kind, want := range map[string]float64{"reference": 1, "syntax": 1, "type": 1, "upstream": 1, "runtime": 1} {
		wantSample(t, body, `pneumatube_script_errors_total{kind="`+kind+`"}`, want)
	}
	if strings.Contains(body, "my own words") || strings.Contains(body, "nope") {
		t.Errorf("script text reached the metrics:\n%s", body)
	}
}

func TestAScriptTheServerCannotRunStillCountsItsCodeAndItsKind(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{observer: observer}) // no runner: every script fails as unavailable
	session := h.connect(t, "")
	code := `return 1 + 1;`

	got := execute(t, session, code)

	if got.OK || got.Error == nil || got.Error.Type != "unavailable" {
		t.Fatalf("reply = %+v, want unavailable", got)
	}
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_script_errors_total{kind="server"}`, 1)
	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="error"}`, float64(len(code)))
	wantSample(t, body, `pneumatube_calls_per_script_count`, 0)
}

func TestWarningsAreCountedByKind(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	noReturn := execute(t, session, `await echo({text: "x"});`)
	placeholder := execute(t, session, `return {"key undefined": "total=" + (0 / 0)};`)

	if len(noReturn.Warnings) != 1 || len(placeholder.Warnings) == 0 {
		t.Fatalf("warnings = %v and %v, want one of each kind", noReturn.Warnings, placeholder.Warnings)
	}
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_warnings_total{kind="no_return"}`, 1)
	wantSample(t, body, `pneumatube_warnings_total{kind="placeholder"}`, 1)
}

func TestReplyBytesAreTheTextTheModelReads(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	reply := executeText(t, session, `return {a: 1};`)

	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_reply_bytes_count{outcome="ok"}`, 1)
	wantSample(t, body, `pneumatube_reply_bytes_sum{outcome="ok"}`, float64(len(reply)))
}

func TestSearchAndDescribeAreCountedByResult(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	found := call(t, session, server.ToolSearch, map[string]any{"query": "list items"})
	call(t, session, server.ToolSearch, map[string]any{"query": "zzzqqqxxx"})
	described := call(t, session, server.ToolDescribe, map[string]any{"names": []string{"list_items", "no_such_function"}})

	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_search_total{result="hit"}`, 1)
	wantSample(t, body, `pneumatube_search_total{result="empty"}`, 1)
	wantSample(t, body, `pneumatube_describe_total{result="found"}`, 1)
	wantSample(t, body, `pneumatube_describe_total{result="unknown"}`, 1)
	if got, _ := sample(body, `pneumatube_discovery_bytes_total{tool="describe"}`); got != float64(len(text(t, described))) {
		t.Errorf("discovery bytes of describe = %v, want %d", got, len(text(t, described)))
	}
	if got, _ := sample(body, `pneumatube_discovery_bytes_total{tool="search"}`); got < float64(len(text(t, found))) {
		t.Errorf("discovery bytes of search = %v, want at least the %d bytes of the first reply", got, len(text(t, found)))
	}
}

func TestToolListGaugeMatchesTheListAClientReceives(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, observer: observer})
	session := h.connect(t, "")

	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	received, err := json.Marshal(listed.Tools)
	if err != nil {
		t.Fatal(err)
	}

	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_tool_list_bytes{profile="default",surface="pneumatube"}`, float64(len(received)))
	direct, ok := sample(body, `pneumatube_tool_list_bytes{profile="default",surface="upstream_direct"}`)
	if !ok || direct <= float64(len(received)) {
		t.Errorf("upstream_direct = %v (present %v), want more than the %d bytes of the three tools, because the fake has %d tools",
			direct, ok, len(received), len(h.tools))
	}
}

func TestUsageRecordingNeedsNoObserver(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, `return await echo({text: "x"});`)
	call(t, session, server.ToolSearch, map[string]any{"query": "echo"})

	if !got.OK {
		t.Fatalf("reply = %+v, want a script that succeeded with no observer", got)
	}
}

func TestScriptLogLineCarriesSizesAndKindsAndNoContent(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")
	code := `const r = await list_items({status: "open"}); return nope(r);`

	got := execute(t, session, code)

	var script map[string]any
	for _, line := range h.logs.lines(t) {
		if line["msg"] == "script" {
			script = line
		}
	}
	if script == nil {
		t.Fatalf("no script line in the log:\n%s", h.logs.String())
	}
	if script["code_bytes"] != float64(len(code)) || script["upstream_value_bytes"] != float64(got.Calls[0].Bytes) || script["error_kind"] != "reference" {
		t.Errorf("script line = %v, want code_bytes %d, upstream_value_bytes %d and error_kind reference", script, len(code), got.Calls[0].Bytes)
	}
	if rounds, _ := script["call_rounds"].([]any); len(rounds) != 1 || rounds[0] != float64(1) || script["rounds"] != float64(1) {
		t.Errorf("rounds = %v and call_rounds = %v, want 1 and [1]", script["rounds"], script["call_rounds"])
	}
	callBytes, _ := script["call_bytes"].([]any)
	if len(callBytes) != 1 || callBytes[0] != float64(got.Calls[0].Bytes) {
		t.Errorf("call_bytes = %v, want [%d]", script["call_bytes"], got.Calls[0].Bytes)
	}
	if strings.Contains(h.logs.String(), "nope") {
		t.Errorf("script text reached the log:\n%s", h.logs.String())
	}
}
