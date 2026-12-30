package server

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestChooseHintSaysHowToWaitForAnUpstreamThatIsDownOrSlow(t *testing.T) {
	const (
		tsWait = "wait in the script (await new Promise(r => setTimeout(r, 5000))), then call again."
		pyWait = "wait in the script (import asyncio; await asyncio.sleep(5)), then call again."
	)
	down := func(lang catalogue.Language, ms int64, wall time.Duration) repairFacts {
		return repairFacts{Language: lang, Type: "Error", Function: "echo", Kind: guidance.KindUnavailable, RetryAfterMS: ms, CallOutcome: runner.OutcomeError,
			CallError: "echo: the upstream is unavailable", Limits: runner.Limits{WallTime: wall}}
	}
	slow := func(lang catalogue.Language, ms int64, wall time.Duration) repairFacts {
		f := down(lang, ms, wall)
		f.Function, f.Kind, f.CallOutcome, f.CallError = "slow_tool", guidance.KindTimeout, runner.OutcomeTimeout, "slow_tool timed out after 5s"
		return f
	}
	tests := []struct {
		name  string
		facts repairFacts
		want  string
	}{
		{"typescript, upstream down", down(catalogue.TypeScript, 5000, 10*time.Second),
			"echo could not be reached; wait 5000 ms, then run the script again, or catch the error and " + tsWait},
		{"javascript, upstream down", down(catalogue.JavaScript, 5000, 10*time.Second),
			"echo could not be reached; wait 5000 ms, then run the script again, or catch the error and " + tsWait},
		{"python, upstream down", down(catalogue.Python, 5000, 10*time.Second),
			"echo could not be reached; wait 5000 ms, then run the script again, or catch the error and " + pyWait},
		{"a fractional python wait", down(catalogue.Python, 1500, 10*time.Second),
			"echo could not be reached; wait 1500 ms, then run the script again, or catch the error and wait in the script (import asyncio; await asyncio.sleep(1.5)), then call again."},
		{"typescript, call timed out", slow(catalogue.TypeScript, 5000, 10*time.Second),
			"slow_tool did not answer in time; wait 5000 ms, then run the script again, or catch the error and " + tsWait + " If it keeps timing out, narrow its arguments."},
		{"a timeout from the upstream's own deadline", func() repairFacts {
			f := slow(catalogue.Python, 5000, 10*time.Second)
			f.CallOutcome, f.CallError = runner.OutcomeError, "slow_tool: the upstream call timed out: no answer within 30s"
			return f
		}(), "slow_tool did not answer in time; wait 5000 ms, then run the script again, or catch the error and " + pyWait + " If it keeps timing out, narrow its arguments."},
		{"a wait of half the wall time still gets the idiom", down(catalogue.TypeScript, 5000, 10*time.Second),
			"echo could not be reached; wait 5000 ms, then run the script again, or catch the error and " + tsWait},
		{"a wait over half the wall time gets only the rerun", down(catalogue.TypeScript, 5001, 10*time.Second),
			"echo could not be reached; wait 5001 ms, then run the script again."},
		{"a short wall time gets only the rerun", down(catalogue.Python, 5000, 3*time.Second),
			"echo could not be reached; wait 5000 ms, then run the script again."},
		{"a timeout with a short wall time keeps the narrowing", slow(catalogue.TypeScript, 5000, 3*time.Second),
			"slow_tool did not answer in time; wait 5000 ms, then run the script again. If it keeps timing out, narrow its arguments."},
		{"no function names the upstream", func() repairFacts {
			f := down(catalogue.TypeScript, 5000, 3*time.Second)
			f.Function = ""
			return f
		}(), "The upstream could not be reached; wait 5000 ms, then run the script again."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hint, function := chooseHint(tt.facts)

			if hint != tt.want || function != tt.facts.Function {
				t.Errorf("chooseHint = (%q, %q), want (%q, %q)", hint, function, tt.want, tt.facts.Function)
			}
		})
	}
}

func TestChooseHintLeavesTheOldTimeoutHintsAloneWhenThereIsNoWait(t *testing.T) {
	f := repairFacts{Language: catalogue.TypeScript, Type: "Error", Function: "slow_tool", Kind: guidance.KindTimeout, CallOutcome: runner.OutcomeTimeout,
		CallError: "slow_tool timed out after 5s", Limits: testLimits}

	hint, _ := chooseHint(f)

	want := "slow_tool did not answer within 5s; narrow its arguments or call it fewer times, and start independent calls together with Promise.all."
	if hint != want {
		t.Errorf("hint = %q, want %q", hint, want)
	}
}

func TestChooseHintForAWaitStaysWithinItsCapForTheLongestInputs(t *testing.T) {
	longest := strings.Repeat("f", 128)
	for _, lang := range []catalogue.Language{catalogue.TypeScript, catalogue.Python} {
		for _, kind := range []guidance.Kind{guidance.KindUnavailable, guidance.KindTimeout} {
			f := repairFacts{Language: lang, Type: "Error", Function: longest, Kind: kind, RetryAfterMS: runner.MaxRetryAfter.Milliseconds() / 2,
				Limits: runner.Limits{WallTime: 10 * time.Minute}}

			hint, _ := chooseHint(f)

			if n := utf8.RuneCountInString(hint); n > maxHintRunes || strings.HasSuffix(hint, "...") {
				t.Errorf("%s %s: hint has %d runes and ends %q, want a whole sentence within %d", lang, kind, n, hint[len(hint)-12:], maxHintRunes)
			}
		}
	}
}
