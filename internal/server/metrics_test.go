package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func newObserver(t *testing.T) *observability.Observer {
	t.Helper()
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"default"}})
	if err != nil {
		t.Fatal(err)
	}
	return observer
}

// scrape returns what the metrics handler serves now.
func scrape(t *testing.T, observer *observability.Observer) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics answered %d", recorder.Code)
	}
	return recorder.Body.String()
}

// sample returns the value of the series that begins with series, which names its labels in full, and
// whether the scrape has it.
func sample(body, series string) (float64, bool) {
	for _, line := range strings.Split(body, "\n") {
		if rest, ok := strings.CutPrefix(line, series+" "); ok {
			value, err := strconv.ParseFloat(rest, 64)
			return value, err == nil
		}
	}
	return 0, false
}

func wantSample(t *testing.T, body, series string, want float64) {
	t.Helper()
	if got, ok := sample(body, series); !ok || got != want {
		t.Errorf("%s = %v (present: %v), want %v\n%s", series, got, ok, want, body)
	}
}

func TestExecuteAttemptsExposeOnlyTheSixteenSourceAndResultSeries(t *testing.T) {
	observer := newObserver(t)
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, setup{
		observer: observer, inventory: true, withDeno: true,
		profiles: []profileSetup{{name: "reviewed", scripts: profile.Scripts}},
	})
	baseline, reviewed := h.connect(t, ""), h.connectProfile(t, "reviewed", "")
	want := map[string]float64{}
	checkScriptRunSamples(t, scrape(t, observer), want)

	call(t, reviewed, "search", map[string]any{"query": "inventory"})
	for _, tc := range []struct {
		name, source, result string
		savedProfile         bool
		args                 map[string]any
	}{
		{"saved success", "saved", "ok", true, map[string]any{
			"script": inventoryScript, "arguments": map[string]any{"include_offline": true},
		}},
		{"unavailable saved name", "saved", "error", true, map[string]any{"script": "missing-inventory"}},
		{"saved request without a library", "saved", "error", false, map[string]any{"script": inventoryScript}},
		{"saved request with rejected arguments", "saved", "error", true, map[string]any{"script": inventoryScript, "arguments": false}},
		{"clean ad hoc", "ad_hoc", "ok", false, map[string]any{"code": `return await echo({text:"hello"});`}},
		{"caught upstream error", "ad_hoc", "ok_with_call_error", false, map[string]any{"code": `
try { await always_fails({}); } catch (_) {}
return "fallback";`}},
		{"uncaught upstream error", "ad_hoc", "error", false, map[string]any{"code": `return await always_fails({});`}},
		{"unsupported language", "ad_hoc", "error", false, map[string]any{"code": "return 1;", "language": "unknown"}},
		{"malformed language", "ad_hoc", "error", false, map[string]any{"code": "return 1;", "language": false}},
		{"saved with language", "saved", "error", true, map[string]any{"script": inventoryScript, "language": "typescript", "arguments": map[string]any{"include_offline": true}}},
		{"saved with language without library", "saved", "error", false, map[string]any{"script": inventoryScript, "language": "typescript", "arguments": map[string]any{"include_offline": true}}},
		{"code with saved arguments", "ad_hoc", "error", true, map[string]any{"code": "return 1;", "arguments": map[string]any{}}},
		{"missing execution form", "unknown", "error", false, map[string]any{}},
		{"malformed execution form", "unknown", "error", false, map[string]any{"code": false}},
		{"ambiguous execution form", "unknown", "error", true, map[string]any{"code": "", "script": inventoryScript}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := baseline
			if tc.savedProfile {
				session = reviewed
			}
			reply := call(t, session, "execute", tc.args)
			if wantError := tc.result == "error"; reply.IsError != wantError {
				t.Fatalf("execute error flag = %t, want %t: %s", reply.IsError, wantError, text(t, reply))
			}
			want[scriptRunSeries(tc.source, tc.result)]++
			checkScriptRunSamples(t, scrape(t, observer), want)
		})
	}
}

func TestExecuteAttemptsUseRunnerEvidenceWhenTheReplyOmitsCalls(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		evidence   string
		handles    bool
	}{
		{name: "interrupted call", want: "ok_with_call_error", evidence: `{"calls":[{"name":"slow_tool","outcome":"interrupted"}]}`},
		{name: "legacy omitted calls", want: "ok_incomplete", evidence: `{"omitted_calls":1}`},
		{name: "visible failure with legacy omission", want: "ok_with_call_error", evidence: `{"calls":[{"name":"always_fails","outcome":"error"}],"omitted_calls":1}`},
		{name: "new clean capped summary", want: "ok", evidence: `{"omitted_calls":1,"omitted_call_errors_complete":true}`},
		{name: "new capped summary with failure", want: "ok_with_call_error", evidence: `{"omitted_calls":1,"omitted_call_errors_complete":true,"omitted_call_error_functions":["always_fails"]}`},
		{name: "refused call", want: "ok", evidence: `{"calls":[{"name":"unknown","outcome":"refused"}]}`},
		{name: "local handle read", want: "ok", handles: true, evidence: `{"omitted_calls":1,"omitted_call_errors_complete":true,"omitted_call_error_functions":["pneumatube_read_handle"]}`},
		{name: "same name as an upstream function", want: "ok_with_call_error", evidence: `{"omitted_calls":1,"omitted_call_errors_complete":true,"omitted_call_error_functions":["pneumatube_read_handle"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := runner.Result{OK: true, Value: json.RawMessage("1")}
			if err := json.Unmarshal([]byte(tc.evidence), &result); err != nil {
				t.Fatal(err)
			}
			observer := newObserver(t)
			h := start(t, setup{
				observer: observer, resultHandles: tc.handles, token: inboundToken,
				wrapExecutor: func(server.Executor) server.Executor {
					return testExecutor(func(context.Context, runner.Request) (runner.Result, error) {
						return result, nil
					})
				},
			})
			if reply := execute(t, h.connect(t, inboundToken), "return 1;"); !reply.OK {
				t.Fatalf("execute reply = %+v, want success", reply)
			}
			checkScriptRunSamples(t, scrape(t, observer), map[string]float64{scriptRunSeries("ad_hoc", tc.want): 1})
		})
	}
}

func scriptRunSeries(source, result string) string {
	return `pneumatube_script_runs_total{source="` + source + `",result="` + result + `"}`
}

func checkScriptRunSamples(t *testing.T, body string, want map[string]float64) {
	t.Helper()
	if lines := strings.Count(body, "\npneumatube_script_runs_total{"); lines != 16 {
		t.Errorf("script run counter exposed %d series, want 16", lines)
	}
	for _, source := range []string{"saved", "ad_hoc", "unknown", "script_tool"} {
		for _, result := range []string{"ok", "ok_with_call_error", "ok_incomplete", "error"} {
			series := scriptRunSeries(source, result)
			wantSample(t, body, series, want[series])
		}
	}
}

func TestCallMetricsCarryTheKindOfEachFailureInPlaceOfAnErrorOutcome(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: newTokenFile(upstreamSecret).read, observer: observer, callTimeout: 400 * time.Millisecond})
	session := h.connect(t, "")
	callSeries := func(outcome string) string {
		return `pneumatube_operations_total{profile="default",language="typescript",operation="call",outcome="` + outcome + `"}`
	}

	execute(t, session, `return await echo({text: "x"});`)
	execute(t, session, `return await always_fails({});`)
	execute(t, session, `return await slow_tool({ms: 3000});`)
	h.gate.Require(rotatedSecret)
	execute(t, session, `return await echo({text: "x"});`)
	h.gateway.Stop()
	execute(t, session, `return await echo({text: "x"});`)

	body := scrape(t, observer)
	for outcome, want := range map[string]float64{"ok": 1, "tool_error": 1, "timeout": 1, "unauthorized": 1, "unavailable": 1} {
		wantSample(t, body, callSeries(outcome), want)
	}
	if strings.Contains(body, `operation="call",outcome="error"`) {
		t.Errorf("a call was counted as error although its kind is known:\n%s", body)
	}
}

func TestUpstreamStateAndCredentialRefusalsMoveWithTheEventsThatCauseThem(t *testing.T) {
	observer := newObserver(t)
	file := newTokenFile(upstreamSecret)
	h := start(t, setup{withDeno: true, gated: true, reloadHeaders: file.read, observer: observer})
	session := h.connect(t, "")
	state := func(name string) string { return `pneumatube_upstream_state{upstream="fake",state="` + name + `"}` }

	initial := scrape(t, observer)
	h.gate.Require(rotatedSecret)
	execute(t, session, `return await echo({text: "x"});`)
	refused := scrape(t, observer)
	file.write(rotatedSecret, nil)
	execute(t, session, `return await echo({text: "x"});`)
	renewed := scrape(t, observer)
	h.gateway.Stop()
	execute(t, session, `return await echo({text: "x"});`)
	down := scrape(t, observer)

	wantSample(t, initial, state("ok"), 1)
	wantSample(t, initial, state("credential_refused"), 0)
	wantSample(t, initial, `pneumatube_upstream_tools{upstream="fake"}`, 20)
	wantSample(t, initial, `pneumatube_upstream_credential_refusals_total{upstream="fake"}`, 0)
	if age, ok := sample(initial, `pneumatube_upstream_catalogue_age_seconds{upstream="fake"}`); !ok || age < 0 || age > 30 {
		t.Errorf("catalogue age = %v (present: %v), want a few seconds", age, ok)
	}
	wantSample(t, refused, state("credential_refused"), 1)
	wantSample(t, refused, state("ok"), 0)
	wantSample(t, refused, `pneumatube_upstream_credential_refusals_total{upstream="fake"}`, 1)
	wantSample(t, renewed, state("ok"), 1)
	wantSample(t, renewed, `pneumatube_upstream_credential_refusals_total{upstream="fake"}`, 1)
	wantSample(t, down, state("unreachable"), 1)
	wantSample(t, down, state("ok"), 0)
}

func TestSessionReplacementsAndReadRetriesAreCounted(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, gated: true, observer: observer})
	session := h.connect(t, "")
	before := scrape(t, observer)

	h.gateway.ForgetSessions()
	execute(t, session, `return await echo({text: "x"});`)

	wantSample(t, before, `pneumatube_upstream_session_replacements_total{upstream="fake"}`, 0)
	wantSample(t, scrape(t, observer), `pneumatube_upstream_session_replacements_total{upstream="fake"}`, 1)

	dropObserver := newObserver(t)
	dropping := start(t, setup{withDeno: true, dropToolCalls: 1, readRetries: 1, retryBackoff: 10 * time.Millisecond, observer: dropObserver})
	got := execute(t, dropping.connect(t, ""), `return await echo({text: "x"});`)

	if !got.OK || len(got.Calls) != 1 || got.Calls[0].Attempts != 2 {
		t.Fatalf("reply = %+v, want the read to be sent twice and to succeed", got)
	}
	wantSample(t, scrape(t, dropObserver), `pneumatube_upstream_read_retries_total{upstream="fake"}`, 1)
}

func TestSlotMetricsShowScriptsInUseAndWaiting(t *testing.T) {
	observer := newObserver(t)
	started := make(chan struct{}, 4)
	h := start(t, setup{withDeno: true, maxConcurrent: 1, queueWait: 30 * time.Second, maxQueued: 4, observer: observer,
		wrapExecutor: func(inner server.Executor) server.Executor { return startSignal{inner: inner, started: started} }})
	session := h.connect(t, "")
	idle := scrape(t, observer)

	running := executeInBackground(session, `await slow_tool({ms: 1500}); return 1;`)
	within(t, waitTimeout, "the first script to start", started)
	waiting := executeInBackground(session, `return 2;`)
	waitFor(t, "a script to wait in the queue", func() bool {
		got, ok := sample(scrape(t, observer), `pneumatube_script_slots_waiting{profile="default"}`)
		return ok && got == 1
	})
	busy := scrape(t, observer)
	within(t, waitTimeout, "the first script's reply", running)
	within(t, waitTimeout, "the waiting script's reply", waiting)

	wantSample(t, idle, `pneumatube_script_slots_in_use{profile="default"}`, 0)
	wantSample(t, idle, `pneumatube_script_slots_limit`, 1)
	wantSample(t, busy, `pneumatube_script_slots_in_use{profile="default"}`, 1)
	wantSample(t, busy, `pneumatube_script_slots_waiting{profile="default"}`, 1)
	wantSample(t, busy, `pneumatube_script_slots_limit`, 1)
}

// waitFor polls until cond holds, and fails the test after waitTimeout.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHealthMetricsUseOnlyBoundedLabels(t *testing.T) {
	observer := newObserver(t)
	start(t, setup{observer: observer})

	body := scrape(t, observer)

	pattern := regexp.MustCompile(`^pneumatube_(upstream|script_slots)_[a-z_]+(\{([a-z]+="[a-z0-9_-]+",?)+\})? \d+$`)
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "pneumatube_upstream_") || strings.HasPrefix(line, "pneumatube_script_slots_") {
			if !pattern.MatchString(line) {
				t.Errorf("metric line %q has a label or value outside the fixed words and configured names", line)
			}
		}
	}
}

func savedRunSeries(script, result string) string {
	return `pneumatube_saved_script_runs_total{script="` + script + `",result="` + result + `"}`
}

func TestSavedScriptRunsAreCountedByLibraryNameAndAnUnknownNameAsOther(t *testing.T) {
	observer := newObserver(t)
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, setup{
		observer: observer, inventory: true, withDeno: true,
		profiles: []profileSetup{{name: "reviewed", scripts: profile.Scripts}},
	})
	reviewed := h.connectProfile(t, "reviewed", "")
	before := scrape(t, observer)

	call(t, reviewed, "execute", map[string]any{"script": inventoryScript, "arguments": map[string]any{"include_offline": true}})
	call(t, reviewed, "execute", map[string]any{"script": inventoryScript, "arguments": false})
	call(t, reviewed, "execute", map[string]any{"script": "script_invented_by_a_model"})

	after := scrape(t, observer)
	wantSample(t, before, savedRunSeries(inventoryScript, "ok"), 0)
	wantSample(t, after, savedRunSeries(inventoryScript, "ok"), 1)
	wantSample(t, after, savedRunSeries(inventoryScript, "error"), 1)
	wantSample(t, after, savedRunSeries("other", "error"), 1)
	if strings.Contains(after, "script_invented_by_a_model") {
		t.Errorf("a name the library does not hold got its own series:\n%s", after)
	}
}

func TestExecuteStampsAStartedScriptWithItsStartTimeAndARefusedOneWithNone(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")
	before := time.Now().UTC().Truncate(time.Second)

	ran := execute(t, session, `return await echo({text: "x"});`)
	refused := call(t, session, "execute", map[string]any{"code": "return 1;", "language": "unknown"})

	after := time.Now().UTC()
	readAt, err := time.Parse(time.RFC3339, ran.ReadAt)
	if err != nil || readAt.Before(before) || readAt.After(after) {
		t.Errorf("read_at = %q (%v), want an RFC 3339 time between %s and %s", ran.ReadAt, err, before, after)
	}
	if body := text(t, refused); strings.Contains(body, "read_at") {
		t.Errorf("a script that never started carries read_at: %s", body)
	}
}

func TestExecuteReadAtFollowsAdmission(t *testing.T) {
	observer := newObserver(t)
	holding := make(chan struct{})
	release := make(chan struct{})
	h := start(t, setup{withDeno: true, maxConcurrent: 1, queueWait: waitTimeout, maxQueued: 1, observer: observer,
		wrapExecutor: func(inner server.Executor) server.Executor {
			return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
				if req.Code == "return 1;" {
					close(holding)
					select {
					case <-release:
					case <-ctx.Done():
						return runner.Result{}, ctx.Err()
					}
				}
				return inner.Execute(ctx, req)
			})
		}})
	defer func() {
		// A failed assertion before release must let the holder exit during cleanup.
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	session := h.connect(t, "")
	running := executeInBackground(session, "return 1;")
	within(t, waitTimeout, "the holder to reach the executor", holding)
	waiting := executeInBackground(session, "return 2;")
	waitFor(t, "a script to wait in the queue", func() bool {
		got, ok := sample(scrape(t, observer), `pneumatube_script_slots_waiting{profile="default"}`)
		return ok && got == 1
	})
	// Keep the first script's slot until the next timestamp that RFC 3339 can represent.
	earliest := time.Now().UTC().Truncate(time.Second).Add(time.Second)
	time.Sleep(time.Until(earliest))
	close(release)
	first := within(t, waitTimeout, "the holder's reply", running)
	got := within(t, waitTimeout, "the waiting script's reply", waiting)
	if first.err != nil || !first.reply.OK || got.err != nil || !got.reply.OK {
		t.Fatalf("execution failed: holder=%v (%v), waiting=%v (%v)", first.reply.Error, first.err, got.reply.Error, got.err)
	}
	readAt, err := time.Parse(time.RFC3339, got.reply.ReadAt)
	if err != nil || readAt.Before(earliest) {
		t.Errorf("read_at = %q (%v), want at or after release boundary %s", got.reply.ReadAt, err, earliest)
	}
}

func TestExecuteReadAtOmitsRunnerCodeRefusal(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{MaxCodeBytes: 65536}})
	session := h.connect(t, "")
	refused := call(t, session, "execute", map[string]any{"code": strings.Repeat(" ", 65537)})
	body := text(t, refused)
	var got reply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !refused.IsError || got.Error == nil || got.Error.Type != runner.ErrTypeCodeTooLarge {
		t.Fatalf("expected code_too_large refusal, got %s", body)
	}
	if strings.Contains(body, "read_at") {
		t.Errorf("runner refusal carries read_at: %s", body)
	}
}

func TestExecuteReadAtPreservesStartedScriptError(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")
	got := execute(t, session, `throw Object.assign(new Error("script stopped"), {name: "code_too_large"});`)
	if got.OK || got.Error == nil || got.Error.Type != runner.ErrTypeCodeTooLarge {
		t.Fatalf("expected the script's error, got %+v", got)
	}
	if _, err := time.Parse(time.RFC3339, got.ReadAt); err != nil {
		t.Errorf("a started script error has invalid read_at %q: %v", got.ReadAt, err)
	}
}
