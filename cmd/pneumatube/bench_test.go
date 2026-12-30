package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
)

// benchCredential is a made-up value the tests look for in output; a plain word keeps secret
// scanners from reading it as a real one.
const benchCredential = "placeholder-not-real"

// say is a scripted model reply: a final answer, or tool calls. A nil usage sends none.
type say struct {
	content string
	calls   []call
	usage   *[2]int
}

type call struct{ name, args string }

// seen is one request the fake chat endpoint received.
type seen struct {
	model       string
	temperature float64
	// effort is the reasoning_effort sent, nil when the request held none.
	effort   *string
	tools    []string
	messages []map[string]any
	auth     string
}

// fakeChat is an OpenAI-compatible chat endpoint that answers from a script. A conversation is
// found by the text of its user message; the reply is chosen by how many assistant messages the
// conversation already holds, and the last reply repeats when the script runs out.
type fakeChat struct {
	mu       sync.Mutex
	script   map[string][]say
	requests []seen
	// echoAuth makes every request fail with 401 and a body that repeats the Authorization header.
	echoAuth bool
	url      string
}

func startChat(t *testing.T, script map[string][]say) *fakeChat {
	t.Helper()
	f := &fakeChat{script: script}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.url = srv.URL + "/v1"
	return f
}

func (f *fakeChat) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if f.echoAuth {
		http.Error(w, "rejected credential: "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		return
	}
	var req struct {
		Model       string           `json:"model"`
		Temperature float64          `json:"temperature"`
		Stream      bool             `json:"stream"`
		Effort      *string          `json:"reasoning_effort"`
		Messages    []map[string]any `json:"messages"`
		Tools       []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Stream {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	observed := seen{model: req.Model, temperature: req.Temperature, effort: req.Effort, messages: req.Messages, auth: r.Header.Get("Authorization")}
	for _, tool := range req.Tools {
		observed.tools = append(observed.tools, tool.Function.Name)
	}
	prompt, _ := req.Messages[1]["content"].(string)
	round := 0
	for _, m := range req.Messages {
		if m["role"] == "assistant" {
			round++
		}
	}
	f.mu.Lock()
	f.requests = append(f.requests, observed)
	replies := f.script[prompt]
	f.mu.Unlock()
	if len(replies) == 0 {
		replies = []say{{content: "I do not know."}}
	}
	reply := replies[min(round, len(replies)-1)]
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply.body())
}

func (s say) body() map[string]any {
	message := map[string]any{"role": "assistant", "content": s.content}
	if len(s.calls) > 0 {
		var calls []map[string]any
		for i, c := range s.calls {
			calls = append(calls, map[string]any{"id": fmt.Sprintf("call_%d", i), "type": "function",
				"function": map[string]any{"name": c.name, "arguments": c.args}})
		}
		message["tool_calls"] = calls
	}
	body := map[string]any{"choices": []any{map[string]any{"message": message}}}
	if s.usage != nil {
		body["usage"] = map[string]any{"prompt_tokens": s.usage[0], "completion_tokens": s.usage[1]}
	}
	return body
}

func (f *fakeChat) seenRequests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.requests...)
}

// writeTasks writes a task file with one task per prompt, all passing when the answer holds "done".
func writeTasks(t *testing.T, tasks map[string]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("tasks:\n")
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		fmt.Fprintf(&b, "  - id: %s\n    prompt: %q\n    expect: {contains: [done]}\n", id, tasks[id])
	}
	return writeTemp(t, t.TempDir(), "tasks.yaml", b.String())
}

// benchRun runs the bench command against the fake upstream and chat endpoint and returns the
// exit code, the two outputs and the decoded results file.
func benchRun(t *testing.T, chat *fakeChat, tasksFile string, extra ...string) (code int, stdout, stderr string, results map[string]any) {
	t.Helper()
	return benchRunWithConfig(t, chat, tasksFile, "", extra...)
}

// benchRunWithConfig is benchRun with more lines in the configuration file.
func benchRunWithConfig(t *testing.T, chat *fakeChat, tasksFile, configExtra string, extra ...string) (code int, stdout, stderr string, results map[string]any) {
	t.Helper()
	cfg := writeConfig(t, startFake(t, cliSecret), configExtra)
	out := filepath.Join(t.TempDir(), "results.json")
	t.Setenv("BENCH_TEST_KEY", benchCredential)
	args := append([]string{"bench", "--config", cfg, "--endpoint", chat.url, "--tasks", tasksFile, "--out", out, "--api-key-env", "BENCH_TEST_KEY"}, extra...)
	code, stdout, stderr = runCLI(args...)
	if data, err := os.ReadFile(out); err == nil {
		if err := json.Unmarshal(data, &results); err != nil {
			t.Fatalf("the results file is not JSON: %v\n%s", err, data)
		}
	}
	return code, stdout, stderr, results
}

// runsOf returns the runs of the first model in the results.
func runsOf(t *testing.T, results map[string]any) []map[string]any {
	t.Helper()
	models, _ := results["models"].([]any)
	if len(models) == 0 {
		t.Fatalf("results hold no model: %v", results)
	}
	var runs []map[string]any
	for _, r := range models[0].(map[string]any)["runs"].([]any) {
		runs = append(runs, r.(map[string]any))
	}
	return runs
}

func tokens(prompt, completion int) *[2]int { return &[2]int{prompt, completion} }

func TestBenchPlainRunAnswersThroughToolCallsAndRecordsTheMetrics(t *testing.T) {
	const prompt = "Who owns open item 1?"
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"list_items", `{"status":"open"}`}}, usage: tokens(100, 10)},
		{calls: []call{{"get_user", `{"id":7}`}}, usage: tokens(150, 12)},
		{content: "Ann owns it. done", usage: tokens(200, 8)},
	}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"owner": prompt}), "--modes", "plain", "--model", "tiny-1", "--temperature", "0.5")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s, want 0", code, stderr)
	}
	run := runsOf(t, results)[0]
	want := map[string]any{
		"task": "owner", "mode": "plain", "repeat": 1.0, "passed": true, "failed_expectation": nil, "outcome": "answered",
		"rounds": 3.0, "tool_calls": 2.0, "malformed_tool_calls": 0.0, "repair_attempts": 0.0,
		"prompt_tokens": 450.0, "completion_tokens": 30.0, "total_tokens": 480.0,
		// The largest single prompt is the third round's, and no call repeats an earlier one.
		"peak_prompt_tokens": 200.0, "repeated_tool_calls": 0.0,
		// The list_items result is 153 bytes of JSON and the get_user result 21.
		"tool_result_bytes": 174.0, "tools_offered": 18.0, "tools_visible": 19.0, "tools_skipped_name": 1.0,
		"answer": "Ann owns it. done",
	}
	for field, value := range want {
		if run[field] != value {
			t.Errorf("run[%q] = %v, want %v", field, run[field], value)
		}
	}
	requests := chat.seenRequests()
	if len(requests) != 3 || requests[0].model != "tiny-1" || requests[0].temperature != 0.5 || requests[0].auth != "Bearer "+benchCredential {
		t.Fatalf("requests = %+v, want three for tiny-1 at temperature 0.5 with the bearer key", requests)
	}
	if !regexp.MustCompile(`(?m)^plain +1/1 +3 +480 +174 +\S+ +0 +0$`).MatchString(stdout) {
		t.Fatalf("stdout = %q, want a plain row of 1/1, 3 rounds, 480 tokens, 174 result bytes", stdout)
	}
}

func TestBenchSendsAndRecordsAReasoningEffortOnlyWhenAsked(t *testing.T) {
	tests := []struct {
		name  string
		flags []string
		want  any // the value sent and recorded, nil for none
	}{
		{"not asked", nil, nil},
		{"none", []string{"--reasoning-effort", "none"}, "none"},
		{"low", []string{"--reasoning-effort", "low"}, "low"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const prompt = "Say done."
			chat := startChat(t, map[string][]say{prompt: {{content: "done"}}})

			code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"a": prompt}), append([]string{"--modes", "plain", "--model", "m"}, tt.flags...)...)

			if code != 0 {
				t.Fatalf("code=%d stderr=%s", code, stderr)
			}
			var sent any
			if effort := chat.seenRequests()[0].effort; effort != nil {
				sent = *effort
			}
			recorded := results["settings"].(map[string]any)["reasoning_effort"]
			if sent != tt.want || recorded != tt.want {
				t.Errorf("sent %v, recorded %v, want %v", sent, recorded, tt.want)
			}
		})
	}
}

func TestBenchPlainOffersTheVisibleToolsUnderTheLimitWithTheTaskToolsFirst(t *testing.T) {
	const prompt = "Look up user 7."
	chat := startChat(t, map[string][]say{prompt: {{content: "done"}}})
	tasks := writeTemp(t, t.TempDir(), "tasks.yaml", "tasks:\n  - id: user\n    prompt: "+fmt.Sprintf("%q", prompt)+"\n    tools: [get_user]\n    expect: {contains: [done]}\n")

	code, stdout, stderr, results := benchRun(t, chat, tasks, "--modes", "plain", "--model", "m", "--plain-max-tools", "5")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	offered := chat.seenRequests()[0].tools
	if len(offered) != 5 || strings.Join(offered, ",") != "get_user,always_fails,echo,filler_tool_01,filler_tool_02" {
		t.Fatalf("tools offered = %v, want get_user first and then name order, five in all", offered)
	}
	if !strings.Contains(stdout, "plain offered 5 of 19 visible tools per task") {
		t.Fatalf("stdout = %q, want the offered-of-visible note", stdout)
	}
	if run := runsOf(t, results)[0]; run["tools_offered"] != 5.0 || run["tools_visible"] != 19.0 {
		t.Fatalf("run = %v, want 5 offered of 19 visible", run)
	}
}

func TestBenchCodeRunAnswersThroughSearchDescribeAndAScriptThatRunsForReal(t *testing.T) {
	denotest.Require(t)
	const prompt = "Who owns the first open item?"
	script := "const r = await list_items({status: 'open'}); const u = await get_user({id: r.items[0].owner_id}); return u.name;"
	scriptArgs, _ := json.Marshal(map[string]string{"code": script})
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"search", `{"query":"open items owner"}`}}, usage: tokens(300, 20)},
		{calls: []call{{"describe", `{"names":["list_items","get_user"]}`}}, usage: tokens(400, 25)},
		{calls: []call{{"execute", string(scriptArgs)}}, usage: tokens(500, 60)},
		{content: "Ann. done", usage: tokens(520, 5)},
	}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"owner": prompt}), "--modes", "code-typescript", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	want := map[string]any{
		"mode": "code-typescript", "passed": true, "outcome": "answered", "rounds": 4.0, "tool_calls": 3.0,
		"malformed_tool_calls": 0.0, "repair_attempts": 0.0, "prompt_tokens": 1720.0, "completion_tokens": 110.0, "total_tokens": 1830.0,
		"tools_offered": 3.0, "tools_visible": 19.0,
	}
	for field, value := range want {
		if run[field] != value {
			t.Errorf("run[%q] = %v, want %v", field, run[field], value)
		}
	}
	requests := chat.seenRequests()
	if got := strings.Join(requests[0].tools, ","); got != "describe,execute,search" {
		t.Fatalf("tools offered = %s, want the server's three, in the order it lists them", got)
	}
	last := requests[3].messages
	executeReply, _ := last[len(last)-1]["content"].(string)
	if !strings.HasPrefix(executeReply, `{"ok":true,"result":"Ann"`) {
		t.Fatalf("the model was handed %q as the execute result, want an ok reply holding Ann", executeReply)
	}
	if !strings.Contains(stdout, "code-typescript  1/1") {
		t.Fatalf("stdout = %q, want a code-typescript row", stdout)
	}
	system, _ := requests[0].messages[0]["content"].(string)
	prompts := results["settings"].(map[string]any)["system_prompts"].(map[string]any)
	if prompts["code-typescript"] != system || !strings.Contains(system, "typescript script") {
		t.Fatalf("system prompt sent %q, recorded %v, want the same typescript prompt in both", system, prompts["code-typescript"])
	}
}

func TestBenchPythonModeRunsAPythonScriptByDefault(t *testing.T) {
	pythontest.Require(t)
	const prompt = "How many items are open?"
	args, _ := json.Marshal(map[string]string{"code": "r = await list_items(status='open')\nlen(r['items'])"})
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"execute", string(args)}}},
		{content: "2. done"},
	}})

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"count": prompt}), "--modes", "code-python", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	second := chat.seenRequests()[1].messages
	executeReply, _ := second[len(second)-1]["content"].(string)
	if run := runsOf(t, results)[0]; run["mode"] != "code-python" || run["repair_attempts"] != 0.0 || !strings.HasPrefix(executeReply, `{"ok":true,"result":2,`) {
		t.Fatalf("run = %v, execute reply = %q, want a Python script that ran by default and returned 2", run, executeReply)
	}
}

func TestBenchCodeRunCountsAFailedScriptAsARepairAttempt(t *testing.T) {
	denotest.Require(t)
	const prompt = "Say done after one script."
	broken, _ := json.Marshal(map[string]string{"code": "throw new Error('boom');"})
	fixed, _ := json.Marshal(map[string]string{"code": "return 'done';"})
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"execute", string(broken)}}},
		{calls: []call{{"execute", string(fixed)}}},
		{content: "done"},
	}})

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"fix": prompt}), "--modes", "code-javascript", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	if run["repair_attempts"] != 1.0 || run["tool_calls"] != 2.0 || run["passed"] != true {
		t.Fatalf("run = %v, want one repair attempt among two execute calls and a pass", run)
	}
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	if summary["repair_attempts"] != 1.0 {
		t.Fatalf("summary = %v, want repair_attempts 1", summary)
	}
}

func TestBenchRecoversFromMalformedToolCallArguments(t *testing.T) {
	const prompt = "List the open items."
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"list_items", `{"status": "open"`}}},
		{calls: []call{{"list_items", `{"status":"open"}`}}},
		{content: "two are open. done"},
	}})

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"list": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	if run["outcome"] != "answered" || run["passed"] != true || run["rounds"] != 3.0 || run["malformed_tool_calls"] != 1.0 || run["tool_calls"] != 2.0 {
		t.Fatalf("run = %v, want a pass after one malformed call", run)
	}
	second := chat.seenRequests()[1].messages
	toolMessage, _ := second[len(second)-1]["content"].(string)
	if !strings.Contains(toolMessage, "not a JSON object") {
		t.Fatalf("the model was told %q, want an error that says the arguments are not a JSON object", toolMessage)
	}
}

func TestBenchStopsAModelThatNeverSendsUsableToolCalls(t *testing.T) {
	const prompt = "List the open items."
	chat := startChat(t, map[string][]say{prompt: {{calls: []call{{"no_such_tool", `{}`}}}}})

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"list": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s, want 0 even though the run failed", code, stderr)
	}
	run := runsOf(t, results)[0]
	if run["outcome"] != "malformed_tool_call" || run["rounds"] != 3.0 || run["malformed_tool_calls"] != 3.0 || run["passed"] != false {
		t.Fatalf("run = %v, want malformed_tool_call after three rounds", run)
	}
}

func TestBenchEndsARunThatNeverStopsCallingToolsAtTheRoundLimit(t *testing.T) {
	const prompt = "Keep echoing."
	chat := startChat(t, map[string][]say{prompt: {{calls: []call{{"echo", `{"text":"again"}`}}, usage: tokens(10, 2)}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"loop": prompt}), "--modes", "plain", "--model", "m", "--max-rounds", "3")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	if run["outcome"] != "round_limit" || run["rounds"] != 3.0 || run["tool_calls"] != 3.0 || run["passed"] != false ||
		run["failed_expectation"] != nil || run["total_tokens"] != 36.0 || run["tool_result_bytes"] != 2*float64(len("echo: again")) {
		t.Fatalf("run = %v, want round_limit after 3 rounds, 3 calls, 36 tokens and two echoed results", run)
	}
	if !strings.Contains(stdout, "fail (round_limit)") {
		t.Fatalf("stdout = %q, want the grid to name the outcome", stdout)
	}
}

func TestBenchRecordsNullTokensAndFallsBackToBytesWhenTheEndpointReportsNoUsage(t *testing.T) {
	const prompt = "Say done."
	chat := startChat(t, map[string][]say{prompt: {{content: "done"}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"quiet": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	for _, field := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if value, present := run[field]; !present || value != nil {
			t.Errorf("run[%q] = %v (present=%v), want null", field, value, present)
		}
	}
	if run["request_bytes"].(float64) <= 0 || run["response_bytes"].(float64) <= 0 {
		t.Errorf("run = %v, want request and response bytes recorded", run)
	}
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	if summary["median_total_tokens"] != nil || summary["median_bytes"].(float64) <= 0 {
		t.Errorf("summary = %v, want null median tokens and a byte median", summary)
	}
	if !strings.Contains(stdout, " B  ") || !strings.Contains(stdout, "the endpoint reported no token usage") {
		t.Errorf("stdout = %q, want bytes marked B and a note", stdout)
	}
}

func TestBenchCountsACallWithTheSameNameAndArgumentsAsARepeat(t *testing.T) {
	const prompt = "Who is user 7?"
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"get_user", `{"id":7}`}}, usage: tokens(100, 5)},
		// The same arguments with other spacing are a repeat; another id is not.
		{calls: []call{{"get_user", `{ "id": 7 }`}, {"get_user", `{"id":8}`}}, usage: tokens(300, 5)},
		{content: "Ann. done", usage: tokens(250, 5)},
	}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"loop": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	if run["repeated_tool_calls"] != 1.0 || run["peak_prompt_tokens"] != 300.0 ||
		summary["repeated_tool_calls"] != 1.0 || summary["median_peak_prompt_tokens"] != 300.0 {
		t.Errorf("run repeats=%v peak=%v, summary repeats=%v peak=%v, want 1 repeat and a 300-token peak",
			run["repeated_tool_calls"], run["peak_prompt_tokens"], summary["repeated_tool_calls"], summary["median_peak_prompt_tokens"])
	}
	if !regexp.MustCompile(`(?m)^plain +1/1 .* 0 +1$`).MatchString(stdout) {
		t.Errorf("stdout lacks a plain row ending in 0 repairs and 1 repeat:\n%s", stdout)
	}
}

func TestBenchResultsHaveStableFieldNamesAndTheTableHasItsShape(t *testing.T) {
	chat := startChat(t, map[string][]say{
		"first":  {{content: "done", usage: tokens(10, 1)}},
		"second": {{content: "wrong", usage: tokens(10, 1)}},
	})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"a": "first", "b": "second"}),
		"--modes", "plain", "--model", "one,two", "--model", "three")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	assertKeys(t, "results", results, "models", "pneumatube_version", "schema_version", "settings", "started_at")
	assertKeys(t, "settings", results["settings"].(map[string]any), "input_price_per_million_tokens", "max_rounds", "modes",
		"output_price_per_million_tokens", "plain_max_tools", "repeat", "system_prompts",
		"task_ids", "tasks", "temperature", "reasoning_effort", "timeout_seconds", "upstream", "visible_tools")
	models := results["models"].([]any)
	if len(models) != 3 {
		t.Fatalf("models = %d, want 3 (one, two, three)", len(models))
	}
	model := models[0].(map[string]any)
	assertKeys(t, "model", model, "model", "modes", "runs")
	assertKeys(t, "mode summary", model["modes"].([]any)[0].(map[string]any), "median_bytes", "median_cost", "median_rounds", "median_tool_result_bytes",
		"median_total_tokens", "median_wall_seconds", "mode", "outcomes", "passed", "repair_attempts", "runs", "vs_plain",
		"items_expected", "items_right", "median_peak_prompt_tokens", "repeated_tool_calls")
	assertKeys(t, "run", model["runs"].([]any)[0].(map[string]any), "answer", "completion_tokens", "cost", "failed_expectation", "malformed_tool_calls", "mode",
		"outcome", "passed", "prompt_tokens", "repair_attempts", "repeat", "request_bytes", "response_bytes", "rounds", "task", "tool_calls",
		"tool_result_bytes", "tools_offered", "tools_skipped_name", "tools_visible", "total_tokens", "wall_seconds",
		"items_expected", "items_right", "items_missing", "items_wrong", "items_extra",
		"items_missing_count", "items_wrong_count", "items_extra_count", "peak_prompt_tokens", "repeated_tool_calls",
		"final_finish_reason", "final_completion_tokens", "final_reasoning_bytes", "scripts")
	if results["schema_version"] != 1.0 {
		t.Errorf("schema_version = %v, want 1", results["schema_version"])
	}
	if got := strings.Count(stdout, "model: "); got != 3 {
		t.Errorf("stdout has %d model blocks, want 3:\n%s", got, stdout)
	}
	header := regexp.MustCompile(`(?m)^mode +passed +med rounds +med tokens +med result B +med wall s +repairs +repeats$`)
	row := regexp.MustCompile(`(?m)^plain +1/2 +1 +11 +0 +\S+ +0 +0$`)
	grid := regexp.MustCompile(`(?m)^task +plain\na +pass\nb +fail$`)
	if !header.MatchString(stdout) || !row.MatchString(stdout) || !grid.MatchString(stdout) {
		t.Errorf("stdout lacks the header, the 1/2 plain row or the pass/fail grid:\n%s", stdout)
	}
	if !strings.Contains(stdout, "model: one\n") || !strings.Contains(stdout, "model: three\n") {
		t.Errorf("stdout = %q, want blocks for one and three", stdout)
	}
}

func TestBenchWithPricesReportsTheCostOfEachRunAndMode(t *testing.T) {
	const prompt = "Say done."
	chat := startChat(t, map[string][]say{prompt: {{content: "done", usage: tokens(2_000_000, 100_000)}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"priced": prompt}),
		"--modes", "plain", "--model", "m", "--input-price", "3", "--output-price", "15")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	// 2,000,000 prompt tokens at 3 per million is 6; 100,000 completion tokens at 15 per million is 1.5.
	settings := results["settings"].(map[string]any)
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	if run := runsOf(t, results)[0]; run["cost"] != 7.5 || summary["median_cost"] != 7.5 ||
		settings["input_price_per_million_tokens"] != 3.0 || settings["output_price_per_million_tokens"] != 15.0 {
		t.Errorf("run cost=%v median=%v settings=%v, want 7.5 twice and the two prices", run["cost"], summary["median_cost"], settings)
	}
	if !regexp.MustCompile(`(?m)^mode .* repairs +repeats +med cost$`).MatchString(stdout) || !regexp.MustCompile(`(?m)^plain .* 7\.500000$`).MatchString(stdout) {
		t.Errorf("stdout lacks the cost column:\n%s", stdout)
	}
}

func TestBenchWithoutPricesReportsNullCosts(t *testing.T) {
	const prompt = "Say done."
	chat := startChat(t, map[string][]say{prompt: {{content: "done", usage: tokens(10, 1)}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"free": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	if value, present := run["cost"]; !present || value != nil || strings.Contains(stdout, "med cost") {
		t.Errorf("run cost = %v (present=%v), stdout = %q, want a null cost and no cost column", value, present, stdout)
	}
}

func TestBenchWithoutItemsReportsNullItemFieldsAndNoItemsColumn(t *testing.T) {
	const prompt = "Say done."
	chat := startChat(t, map[string][]say{prompt: {{content: "done"}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"plain": prompt}), "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	for _, field := range []string{"items_expected", "items_right", "items_missing", "items_wrong", "items_extra", "items_missing_count", "items_wrong_count", "items_extra_count"} {
		if value, present := run[field]; !present || value != nil {
			t.Errorf("run[%q] = %v (present=%v), want null", field, value, present)
		}
	}
	if summary["items_expected"] != nil || summary["items_right"] != nil || strings.Contains(stdout, "items") {
		t.Errorf("summary = %v, stdout = %q, want null totals and no items column", summary, stdout)
	}
}

func TestBenchScoresItemsAndReportsHowManyWereRight(t *testing.T) {
	const prompt = "List the owners, one per line."
	tasks := writeTemp(t, t.TempDir(), "tasks.yaml", "tasks:\n  - id: owners\n    prompt: "+fmt.Sprintf("%q", prompt)+"\n"+
		"    expect:\n      items:\n        1: Ann\n        2: Bo\n        3: Cy\n        4: Di\n")
	chat := startChat(t, map[string][]say{prompt: {{content: "Here you go:\n- `1`=Ann\n2=Zed\n4=Di\nzzz=1\nso the grand total = 4 owners", usage: tokens(10, 1)}}})

	code, stdout, stderr, results := benchRun(t, chat, tasks, "--modes", "plain", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	run := runsOf(t, results)[0]
	want := map[string]any{
		"passed": false, "failed_expectation": "items: 2 of 4 right, 1 missing, 1 wrong, 1 extra",
		"items_expected": 4.0, "items_right": 2.0, "items_missing": []any{"3"}, "items_wrong": []any{"2"}, "items_extra": []any{"zzz"},
		"items_missing_count": 1.0, "items_wrong_count": 1.0, "items_extra_count": 1.0,
	}
	for field, value := range want {
		if got := run[field]; !reflect.DeepEqual(got, value) {
			t.Errorf("run[%q] = %v, want %v", field, got, value)
		}
	}
	summary := results["models"].([]any)[0].(map[string]any)["modes"].([]any)[0].(map[string]any)
	if summary["items_expected"] != 4.0 || summary["items_right"] != 2.0 {
		t.Errorf("summary items = %v of %v, want 2 of 4", summary["items_right"], summary["items_expected"])
	}
	if !regexp.MustCompile(`(?m)^mode .* repairs +repeats +items$`).MatchString(stdout) || !regexp.MustCompile(`(?m)^plain .* 0 +0 +2/4$`).MatchString(stdout) {
		t.Errorf("stdout lacks the items column:\n%s", stdout)
	}
}

func assertKeys(t *testing.T, what string, got map[string]any, want ...string) {
	t.Helper()
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	if len(keys) != len(want) {
		t.Errorf("%s has fields %v, want exactly %v", what, keys, want)
		return
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("%s lacks field %q (has %v)", what, k, keys)
		}
	}
}

func TestBenchRepeatRunsEachTaskThatManyTimesAndShowsPassedOverTotal(t *testing.T) {
	chat := startChat(t, map[string][]say{"p": {{content: "done"}}})

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"t": "p"}), "--modes", "plain", "--model", "m", "--repeat", "3")

	if code != 0 || len(runsOf(t, results)) != 3 || !regexp.MustCompile(`(?m)^t +3/3$`).MatchString(stdout) {
		t.Fatalf("code=%d stderr=%s runs=%d stdout=%s, want three runs and a 3/3 cell", code, stderr, len(runsOf(t, results)), stdout)
	}
}

func TestBenchNeverPrintsOrWritesTheAPIKey(t *testing.T) {
	chat := startChat(t, map[string][]say{"p": {{content: "done"}}})
	chat.echoAuth = true

	code, stdout, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"t": "p"}), "--modes", "plain", "--model", "m")

	if code != 1 {
		t.Fatalf("code=%d stderr=%s, want 1 because the endpoint refused every request", code, stderr)
	}
	data, _ := json.Marshal(results)
	for name, text := range map[string]string{"stdout": stdout, "stderr": stderr, "results": string(data)} {
		if strings.Contains(text, benchCredential) {
			t.Errorf("%s holds the API key:\n%s", name, text)
		}
	}
	if !strings.Contains(stderr, "answered 401") || !strings.Contains(string(data), "[redacted]") {
		t.Errorf("stderr = %q, results = %s, want the 401 reported with the key redacted", stderr, data)
	}
	if run := runsOf(t, results)[0]; run["outcome"] != "endpoint_error" || run["rounds"] != 0.0 {
		t.Errorf("run = %v, want an endpoint_error with no rounds", run)
	}
}

func TestBenchReadsTheAPIKeyFromAFile(t *testing.T) {
	chat := startChat(t, map[string][]say{"p": {{content: "done"}}})
	keyFile := writeTemp(t, t.TempDir(), "key", "  "+benchCredential+"\n")

	code, stdout, stderr, _ := benchRun(t, chat, writeTasks(t, map[string]string{"t": "p"}), "--modes", "plain", "--model", "m", "--api-key-env", "", "--api-key-file", keyFile)

	if code != 0 || chat.seenRequests()[0].auth != "Bearer "+benchCredential || strings.Contains(stdout+stderr, benchCredential) {
		t.Fatalf("code=%d auth=%q, want 0 and the trimmed key sent as a bearer token and never printed", code, chat.seenRequests()[0].auth)
	}
}

func TestBenchExitsOneWhenTheEndpointCannotBeReached(t *testing.T) {
	chat := startChat(t, nil)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	chat.url = closed.URL + "/v1"

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"a": "p", "b": "q", "c": "r", "d": "s"}), "--modes", "plain", "--model", "m")

	if code != 1 || !strings.Contains(stderr, "the chat endpoint could not be used") {
		t.Fatalf("code=%d stderr=%s, want 1 and the endpoint named as unusable", code, stderr)
	}
	if got := len(runsOf(t, results)); got != 3 {
		t.Fatalf("runs = %d, want the benchmark to stop after three silent runs", got)
	}
}

func TestBenchExitsTwoOnUsageAndConfigurationErrors(t *testing.T) {
	chat := startChat(t, nil)
	tasks := writeTasks(t, map[string]string{"t": "p"})
	cfg := writeConfig(t, startFake(t, cliSecret), "")
	badTasks := writeTemp(t, t.TempDir(), "bad.yaml", "tasks:\n  - id: broken\n    prompt: p\n")
	hidden := writeTemp(t, t.TempDir(), "hidden.yaml", "tasks:\n  - {id: writes, prompt: p, tools: [create_item], expect: {contains: [x]}}\n")
	base := []string{"bench", "--config", cfg, "--endpoint", chat.url, "--model", "m", "--tasks", tasks}
	without := func(flag string) []string {
		var out []string
		for i := 0; i < len(base); i++ {
			if base[i] == flag {
				i++
				continue
			}
			out = append(out, base[i])
		}
		return out
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no config", without("--config"), "--config, --endpoint, --model and --tasks are required"},
		{"no endpoint", without("--endpoint"), "are required"},
		{"no model", without("--model"), "are required"},
		{"no tasks", without("--tasks"), "are required"},
		{"endpoint with a key in it", append(without("--endpoint"), "--endpoint", "http://user:pw@host/v1"), "must not carry a user"},
		{"endpoint that is not http", append(without("--endpoint"), "--endpoint", "ftp://host/v1"), "http or https"},
		{"both key flags", append(base[:len(base):len(base)], "--api-key-env", "A", "--api-key-file", "B"), "cannot be used together"},
		{"key variable that is not set", append(base[:len(base):len(base)], "--api-key-env", "BENCH_SURELY_UNSET_VAR"), "BENCH_SURELY_UNSET_VAR is empty or not set"},
		{"key file that is missing", append(base[:len(base):len(base)], "--api-key-file", filepath.Join(t.TempDir(), "absent")), "--api-key-file"},
		{"unknown mode", append(base[:len(base):len(base)], "--modes", "code-ruby"), `unknown mode "code-ruby"`},
		{"repeat zero", append(base[:len(base):len(base)], "--repeat", "0"), "--repeat must be"},
		{"max rounds zero", append(base[:len(base):len(base)], "--max-rounds", "0"), "--max-rounds must be"},
		{"timeout zero", append(base[:len(base):len(base)], "--timeout", "0s"), "--timeout must be"},
		{"temperature too high", append(base[:len(base):len(base)], "--temperature", "9"), "--temperature must be"},
		{"reasoning effort that is not one of the list", append(base[:len(base):len(base)], "--reasoning-effort", "max"), "--reasoning-effort must be one of none"},
		{"one price without the other", append(base[:len(base):len(base)], "--input-price", "3"), "given together or not at all"},
		{"negative price", append(base[:len(base):len(base)], "--input-price", "-1", "--output-price", "1"), "must be finite and not negative"},
		{"out directory missing", append(base[:len(base):len(base)], "--out", filepath.Join(t.TempDir(), "no", "r.json")), "--out: the directory"},
		{"system prompt file missing", append(base[:len(base):len(base)], "--system-prompt-file", filepath.Join(t.TempDir(), "absent")), "--system-prompt-file"},
		{"unknown flag", append(base[:len(base):len(base)], "--bogus"), "flag provided but not defined"},
		{"task file that is invalid", append(without("--tasks"), "--tasks", badTasks), `task "broken": expect: needs at least one`},
		{"task naming a hidden tool", append(without("--tasks"), "--tasks", hidden), `task "writes": tools: "create_item" is not a visible upstream tool`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(tt.args...)

			if code != 2 || stdout != "" || !strings.Contains(stderr, tt.want) {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 with %q on stderr", code, stdout, stderr, tt.want)
			}
		})
	}
	if got := len(chat.seenRequests()); got != 0 {
		t.Fatalf("the endpoint got %d requests during usage errors, want none", got)
	}
}

func TestBenchExitsThreeWhenANamedModeCannotRun(t *testing.T) {
	chat := startChat(t, nil)
	cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  connect_timeout: 300ms\nrunners:\n  deno: 127.0.0.1:1\n")

	code, _, stderr := runCLI("bench", "--config", cfg, "--endpoint", chat.url, "--model", "m", "--tasks", writeTasks(t, map[string]string{"t": "p"}), "--modes", "code-typescript")

	if code != 3 || !strings.Contains(stderr, "mode code-typescript cannot run") {
		t.Fatalf("code=%d stderr=%s, want 3 and the mode named", code, stderr)
	}
	if got := len(chat.seenRequests()); got != 0 {
		t.Fatalf("the endpoint got %d requests, want none", got)
	}
}

func TestBenchLeavesOutAModeThatWasOnlyADefaultWhenItsRunnerIsMissing(t *testing.T) {
	chat := startChat(t, map[string][]say{"p": {{content: "done"}}})
	cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  connect_timeout: 300ms\nrunners:\n  deno: 127.0.0.1:1\n  python: 127.0.0.1:1\n")

	code, stdout, stderr := runCLI("bench", "--config", cfg, "--endpoint", chat.url, "--model", "m", "--tasks", writeTasks(t, map[string]string{"t": "p"}))

	if code != 0 || !strings.Contains(stderr, "leaving out mode code-typescript") || !strings.Contains(stdout, "plain") || strings.Contains(stdout, "code-") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want a plain-only report and a note for each code mode left out", code, stdout, stderr)
	}
}

func TestBenchSystemPromptFileReplacesTheBuiltInPrompts(t *testing.T) {
	chat := startChat(t, map[string][]say{"p": {{content: "done"}}})
	promptFile := writeTemp(t, t.TempDir(), "system.txt", "Be brief.\n")

	code, _, stderr, results := benchRun(t, chat, writeTasks(t, map[string]string{"t": "p"}), "--modes", "plain", "--model", "m", "--system-prompt-file", promptFile)

	system, _ := chat.seenRequests()[0].messages[0]["content"].(string)
	prompts := results["settings"].(map[string]any)["system_prompts"].(map[string]any)
	if code != 0 || system != "Be brief." || prompts["plain"] != "Be brief." {
		t.Fatalf("code=%d stderr=%s sent=%q recorded=%v, want the file's text sent and recorded", code, stderr, system, prompts)
	}
}

func TestBenchExampleSuiteFitsTheFakeUpstream(t *testing.T) {
	chat := startChat(t, nil)

	code, stdout, stderr, results := benchRun(t, chat, filepath.Join("..", "..", "examples", "bench", "fake-tasks.yaml"), "--modes", "plain", "--model", "m")

	if code != 0 || len(runsOf(t, results)) != 7 {
		t.Fatalf("code=%d stderr=%s runs=%d, want the example suite's seven tasks to run", code, stderr, len(runsOf(t, results)))
	}
	if !strings.Contains(stdout, "open-item-owners") || !strings.Contains(stdout, "missing-user") {
		t.Fatalf("stdout = %q, want the example task ids in the grid", stdout)
	}
}
