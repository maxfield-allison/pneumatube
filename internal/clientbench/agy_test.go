package clientbench

import (
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/bench"
)

const agyNativeSuccess = `{"status":"SUCCESS","response":"2\n","usage":{"input_tokens":1600,"cache_read_tokens":400,"output_tokens":26,"thinking_tokens":6}}`

func TestParseAgyCountsCachedInputInThePromptTotal(t *testing.T) {
	run := Run{Cell: Cell{Model: "fixture"}}
	raw := `{"agy_result":` + agyNativeSuccess + `,"outcome":"","tool_calls":1}`
	if err := ParseAgy([]byte(raw), nil, false, &run); err != nil {
		t.Fatal(err)
	}
	if run.Outcome != OutcomeAnswered || run.Answer != "2\n" || run.ResolvedModel != "fixture" ||
		*run.InputTokens != 2000 || *run.CachedTokens != 400 || *run.OutputTokens != 26 ||
		*run.ThinkingTokens != 6 || *run.ToolCalls != 1 {
		t.Errorf("unexpected parsed run: %+v", run)
	}
}

func TestParseAgyDoesNotScoreFailedTurns(t *testing.T) {
	task := bench.Task{Expect: bench.Expect{Contains: []string{"2"}}}
	for _, tt := range []struct {
		name, raw, diagnostic, want string
		failed                      bool
	}{
		{name: "empty answer", raw: `{"status":"SUCCESS","response":" "}`, want: OutcomeNoAnswer},
		{name: "empty output", want: OutcomeNoAnswer},
		{name: "hook refused despite answer", raw: `{"agy_result":` + agyNativeSuccess + `,"outcome":"tool_refused"}`, want: OutcomeToolRefused},
		{name: "rate limit diagnostics", diagnostic: "Gemini 429 RESOURCE_EXHAUSTED", want: OutcomeRateLimited, failed: true},
		{name: "rate limit status", raw: `{"status":"RATE_LIMITED","response":"2"}`, want: OutcomeRateLimited},
		{name: "unknown model", raw: `{"agy_result":{"status":"ERROR"},"outcome":"unknown_model"}`, want: OutcomeClientError},
		{name: "overloaded model", raw: `{"agy_result":{"status":"ERROR"},"outcome":"overloaded"}`, want: OutcomeRateLimited},
		{name: "client failure", raw: `{"status":"ERROR","response":"2"}`, want: OutcomeClientError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var run Run
			if err := ParseAgy([]byte(tt.raw), []byte(tt.diagnostic), tt.failed, &run); err != nil {
				t.Fatal(err)
			}
			Score(&run, task)
			if run.Outcome != tt.want || run.Passed {
				t.Errorf("outcome=%q passed=%v, want %s and a failed score", run.Outcome, run.Passed, tt.want)
			}
		})
	}
}
