package clientbench

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

type agyTurn struct {
	Status   string          `json:"status"`
	Response string          `json:"response"`
	Error    json.RawMessage `json:"error"`
	Usage    *struct {
		Input    *int `json:"input_tokens"`
		Cached   *int `json:"cache_read_tokens"`
		Output   *int `json:"output_tokens"`
		Thinking *int `json:"thinking_tokens"`
	} `json:"usage"`
}

type agyOutput struct {
	agyTurn
	// The isolated launcher wraps the native result with the hook's observations.
	Result    *agyTurn `json:"agy_result"`
	Outcome   string   `json:"outcome"`
	ToolCalls *int     `json:"tool_calls"`
}

var agyRateLimit = regexp.MustCompile(`(?i)\b429\b|resource_exhausted|rate[ _-]?limit|too many requests|quota exceeded`)
var agyToolRefused = regexp.MustCompile(`(?i)tool[ _-](denied|refused)|tool .+ (was )?(denied|refused)|blocked by (a )?hook`)

// ParseAgy reads one Antigravity JSON result, with optional observations supplied by the launcher.
// Diagnostics classify failures without becoming part of the benchmark's saved error text.
func ParseAgy(raw, diagnostics []byte, failed bool, run *Run) error {
	var out agyOutput
	decodeErr := json.Unmarshal(raw, &out)
	turn := out.agyTurn
	if out.Result != nil {
		turn = *out.Result
	}
	run.Answer, run.ToolCalls = turn.Response, out.ToolCalls
	if turn.Usage != nil {
		run.InputTokens, run.CachedTokens = turn.Usage.Input, turn.Usage.Cached
		run.OutputTokens, run.ThinkingTokens = turn.Usage.Output, turn.Usage.Thinking
		// agy 1.6 reports uncached input. Our input column includes cache reads.
		if run.InputTokens != nil && run.CachedTokens != nil {
			run.InputTokens = new(*run.InputTokens + *run.CachedTokens)
		}
	}
	failure := string(turn.Error) + " " + turn.Status
	hasError := len(turn.Error) > 0 && string(turn.Error) != "null"
	switch {
	case out.Outcome == OutcomeRateLimited || agyRateLimit.MatchString(failure) || agyRateLimit.Match(diagnostics):
		run.Outcome, run.Error = OutcomeRateLimited, "the Gemini API rate limited the run"
	case out.Outcome == OutcomeToolRefused || agyToolRefused.MatchString(failure) || agyToolRefused.Match(diagnostics):
		run.Outcome, run.Error = OutcomeToolRefused, "a tool call was refused"
	case out.Outcome == OutcomeTimeout:
		run.Outcome, run.Error = OutcomeTimeout, "the run timed out"
	case out.Outcome == "unknown_model":
		run.Outcome, run.Error = OutcomeClientError, "Antigravity does not offer this model with an API key"
	case out.Outcome == "overloaded":
		run.Outcome, run.Error = OutcomeRateLimited, "Google reported the model as overloaded"
	case out.Outcome == OutcomeSetupError || (decodeErr != nil && (failed || len(bytes.TrimSpace(raw)) != 0)):
		return errors.New("the launcher did not return an Antigravity result")
	case failed || hasError || out.Outcome != "" || (turn.Status != "" && turn.Status != "SUCCESS"):
		run.Outcome, run.Error = OutcomeClientError, "Antigravity reported a failed turn"
	case strings.TrimSpace(run.Answer) == "":
		run.Outcome, run.Error = OutcomeNoAnswer, "Antigravity did not return an answer"
	case run.ToolCalls != nil && *run.ToolCalls == 0:
		run.Outcome, run.Error = OutcomeClientError, "no MCP call was made"
	default:
		run.ResolvedModel, run.Outcome = run.Model, OutcomeAnswered
	}
	return nil
}
