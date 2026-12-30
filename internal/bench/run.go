package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Outcome says how a run ended.
type Outcome string

// The ways a run ends. Only OutcomeAnswered can pass.
const (
	// OutcomeAnswered: the model sent a final message with no tool call.
	OutcomeAnswered Outcome = "answered"
	// OutcomeRoundLimit: the model was still calling tools when the rounds ran out.
	OutcomeRoundLimit Outcome = "round_limit"
	// OutcomeTimeout: the task's time ran out.
	OutcomeTimeout Outcome = "timeout"
	// OutcomeEndpointError: the endpoint failed or sent something that is not a chat completion.
	OutcomeEndpointError Outcome = "endpoint_error"
	// OutcomeMalformedToolCall: the model's tool calls were unusable in several rounds in a row, so
	// the run was stopped instead of left to spend rounds.
	OutcomeMalformedToolCall Outcome = "malformed_tool_call"
)

const (
	// maxMalformedRounds is how many rounds in a row may hold only unusable tool calls before the
	// run stops. One bad call is something a model recovers from; this many is not.
	maxMalformedRounds = 3
	// maxAnswerBytes bounds the final answer kept in the results.
	maxAnswerBytes = 2000
	// maxNamesListed bounds the tool names an "unknown tool" message lists.
	maxNamesListed = 20
	// maxFinishReasonBytes bounds the finish reason, which is the endpoint's own text.
	maxFinishReasonBytes = 64
)

// RunSettings are the settings of every run of one model.
type RunSettings struct {
	Model        string
	Temperature  float64
	MaxRounds    int
	Timeout      time.Duration
	SystemPrompt string
}

// Run is the record of one task run in one mode.
type Run struct {
	Task   string `json:"task"`
	Mode   Mode   `json:"mode"`
	Repeat int    `json:"repeat"`
	// Passed is true only for an answered run that meets every expectation.
	Passed bool `json:"passed"`
	// FailedExpectation is the first expectation an answered run missed, or null.
	FailedExpectation *string `json:"failed_expectation"`
	Outcome           Outcome `json:"outcome"`
	// Error is the endpoint's failure for an endpoint_error run.
	Error string `json:"error,omitempty"`
	// Rounds counts the replies the model gave.
	Rounds int `json:"rounds"`
	// ToolCalls counts the calls the model made, including malformed ones.
	ToolCalls          int `json:"tool_calls"`
	MalformedToolCalls int `json:"malformed_tool_calls"`
	// RepairAttempts counts execute calls that failed, in the code modes.
	RepairAttempts int `json:"repair_attempts"`
	// The token counts are sums over the rounds, and null unless the endpoint reported usage
	// for every round.
	// PeakPromptTokens is the largest prompt of any one round: how far the conversation grew, which
	// is what makes a long tool chain stall. Null unless the endpoint reported usage every round.
	PeakPromptTokens *int `json:"peak_prompt_tokens"`
	// RepeatedToolCalls counts calls with the same name and arguments as an earlier call of the
	// run, the mark of a model going round in a loop.
	RepeatedToolCalls int  `json:"repeated_tool_calls"`
	PromptTokens      *int `json:"prompt_tokens"`
	CompletionTokens  *int `json:"completion_tokens"`
	TotalTokens       *int `json:"total_tokens"`
	// Cost prices the token counts at the benchmark's prices; null without prices or counts.
	Cost          *float64 `json:"cost"`
	RequestBytes  int      `json:"request_bytes"`
	ResponseBytes int      `json:"response_bytes"`
	// ToolResultBytes is the size of every tool result fed back to the model.
	ToolResultBytes int     `json:"tool_result_bytes"`
	WallSeconds     float64 `json:"wall_seconds"`
	ToolsOffered    int     `json:"tools_offered"`
	ToolsVisible    int     `json:"tools_visible"`
	// ToolsSkippedName counts visible tools left out of a plain run because their names are not
	// valid function names in the chat API.
	ToolsSkippedName int `json:"tools_skipped_name"`
	// The items fields score a task that lists expect.items, and are null for any other task. A run
	// that ended without an answer scores every item missing. The name lists are sorted and cut to
	// maxItemNamesListed entries; the counts beside them are whole.
	ItemsExpected     *int     `json:"items_expected"`
	ItemsRight        *int     `json:"items_right"`
	ItemsMissing      []string `json:"items_missing"`
	ItemsWrong        []string `json:"items_wrong"`
	ItemsExtra        []string `json:"items_extra"`
	ItemsMissingCount *int     `json:"items_missing_count"`
	ItemsWrongCount   *int     `json:"items_wrong_count"`
	ItemsExtraCount   *int     `json:"items_extra_count"`
	// Answer is the model's final text, cut to a bounded length.
	Answer string `json:"answer"`
	// The final fields describe the last reply the endpoint gave, so that an empty answer can be
	// told apart: cut off, all reasoning, or nothing at all. Each is null when the reply did not
	// say. The reasoning itself is neither kept nor scored.
	FinalFinishReason     *string `json:"final_finish_reason"`
	FinalCompletionTokens *int    `json:"final_completion_tokens"`
	FinalReasoningBytes   *int    `json:"final_reasoning_bytes"`
	// Scripts holds the arguments of each execute call of a code-mode run, in order, each cut to
	// a bounded length; null for a run with none.
	Scripts []string `json:"scripts"`
}

// attempt is one run in progress.
type attempt struct {
	ctx     context.Context
	chat    Chat
	backend Backend
	set     RunSettings
	limit   int
	tools   []ToolDef
	names   map[string]bool
	msgs    []Message
	run     Run

	prompt, completion, usageRounds int
	peakPrompt                      int
	// calls holds each call made so far as name and canonical arguments, to count repeats.
	calls  map[string]bool
	answer string
}

// RunTask drives the model through one task and records what happened. It never fails: every way
// a run can go wrong is an outcome.
func RunTask(parent context.Context, chat Chat, backend Backend, task Task, set RunSettings) Run {
	began := time.Now()
	ctx, cancel := context.WithTimeout(parent, set.Timeout)
	defer cancel()
	tools, offer := backend.Tools(task)
	a := &attempt{ctx: ctx, chat: chat, backend: backend, set: set, limit: set.MaxRounds, tools: tools, names: map[string]bool{}, calls: map[string]bool{},
		run: Run{Task: task.ID, Mode: backend.Mode(), ToolsOffered: offer.Offered, ToolsVisible: offer.Visible, ToolsSkippedName: offer.SkippedName}}
	if task.MaxRounds > 0 {
		a.limit = task.MaxRounds
	}
	for _, t := range tools {
		a.names[t.Name] = true
	}
	a.msgs = []Message{{Role: "system", Content: set.SystemPrompt}, {Role: "user", Content: task.Prompt}}
	a.converse()
	return a.finish(task, time.Since(began))
}

// converse runs the rounds until the model answers or something stops it.
func (a *attempt) converse() {
	malformedStreak := 0
	for {
		reply, err := a.chat.Complete(a.ctx, a.set.Model, a.set.Temperature, a.msgs, a.tools)
		if err != nil {
			a.fail(err)
			return
		}
		a.record(reply)
		if len(reply.ToolCalls) == 0 {
			a.run.Outcome, a.answer = OutcomeAnswered, reply.Content
			return
		}
		a.run.ToolCalls += len(reply.ToolCalls)
		if a.run.Rounds >= a.limit {
			a.run.Outcome = OutcomeRoundLimit
			return
		}
		if a.answerCalls(reply) {
			malformedStreak++
		} else {
			malformedStreak = 0
		}
		if a.ctx.Err() != nil {
			a.run.Outcome = OutcomeTimeout
			return
		}
		if malformedStreak >= maxMalformedRounds {
			a.run.Outcome = OutcomeMalformedToolCall
			return
		}
	}
}

// fail records why the endpoint gave no reply.
func (a *attempt) fail(err error) {
	if errors.Is(a.ctx.Err(), context.DeadlineExceeded) {
		a.run.Outcome = OutcomeTimeout
		return
	}
	a.run.Outcome = OutcomeEndpointError
	a.run.Error = err.Error()
}

// record adds the size and usage of one reply.
func (a *attempt) record(reply Reply) {
	a.run.Rounds++
	a.run.RequestBytes += reply.RequestBytes
	a.run.ResponseBytes += reply.ResponseBytes
	a.run.FinalReasoningBytes = reply.ReasoningBytes
	a.run.FinalFinishReason, a.run.FinalCompletionTokens = nil, nil
	if reply.FinishReason != "" {
		reason := truncateText(reply.FinishReason, maxFinishReasonBytes)
		a.run.FinalFinishReason = &reason
	}
	if reply.Usage != nil && reply.Usage.CompletionTokens != nil {
		a.run.FinalCompletionTokens = reply.Usage.CompletionTokens
	}
	if reply.Usage != nil && reply.Usage.PromptTokens != nil && reply.Usage.CompletionTokens != nil {
		a.usageRounds++
		a.prompt += *reply.Usage.PromptTokens
		a.completion += *reply.Usage.CompletionTokens
		a.peakPrompt = max(a.peakPrompt, *reply.Usage.PromptTokens)
	}
}

// noteRepeat counts the call as a repeat when an earlier call of the run had the same name and
// arguments. Arguments are compared as JSON values, so key order and spacing do not matter.
func (a *attempt) noteRepeat(call FunctionCall) {
	args := strings.TrimSpace(string(call.Arguments))
	var v any
	if json.Unmarshal([]byte(args), &v) == nil {
		if canonical, err := json.Marshal(v); err == nil {
			args = string(canonical)
		}
	}
	key := call.Name + "\x00" + args
	if a.calls[key] {
		a.run.RepeatedToolCalls++
	}
	a.calls[key] = true
}

// answerCalls puts the model's message and an answer to each of its calls into the conversation.
// It returns true when every call was unusable, so the round gave the model no data at all.
func (a *attempt) answerCalls(reply Reply) (allMalformed bool) {
	calls := make([]ToolCall, len(reply.ToolCalls))
	for i, call := range reply.ToolCalls {
		call.Type = "function"
		if call.ID == "" {
			call.ID = fmt.Sprintf("call_%d_%d", a.run.Rounds, i+1)
		}
		calls[i] = call
	}
	a.msgs = append(a.msgs, Message{Role: "assistant", Content: reply.Content, ToolCalls: calls})
	malformed := 0
	for _, call := range calls {
		a.noteRepeat(call.Function)
		result, bad := a.handle(call.Function)
		if bad {
			malformed++
			a.run.MalformedToolCalls++
		}
		if result.Repair {
			a.run.RepairAttempts++
		}
		a.run.ToolResultBytes += len(result.Text)
		a.msgs = append(a.msgs, Message{Role: "tool", ToolCallID: call.ID, Content: result.Text})
	}
	return malformed == len(calls)
}

// handle checks one call and runs it. A call that cannot be run gets an error message for the
// model and is reported as malformed.
func (a *attempt) handle(call FunctionCall) (result CallResult, malformed bool) {
	if !a.names[call.Name] {
		return CallResult{Text: unknownToolMessage(call.Name, a.tools), IsError: true}, true
	}
	args, ok := objectArguments(string(call.Arguments))
	if !ok {
		return CallResult{Text: fmt.Sprintf("error: the arguments of %s are not a JSON object; send the arguments as one JSON object", call.Name), IsError: true}, true
	}
	// In plain mode a tool of this name would be the upstream's own.
	if _, code := a.run.Mode.Language(); code && call.Name == executeTool {
		a.run.Scripts = append(a.run.Scripts, truncateText(string(args), maxAnswerBytes))
	}
	return a.backend.Call(a.ctx, call.Name, args), false
}

// objectArguments returns the arguments as a JSON object. No arguments at all mean an empty object.
func objectArguments(text string) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace([]byte(text))
	if len(trimmed) == 0 {
		return json.RawMessage("{}"), true
	}
	if trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, false
	}
	return trimmed, true
}

func unknownToolMessage(name string, tools []ToolDef) string {
	names := make([]string, 0, maxNamesListed)
	for _, t := range tools {
		if len(names) == maxNamesListed {
			names = append(names, "...")
			break
		}
		names = append(names, t.Name)
	}
	return fmt.Sprintf("error: there is no tool named %q; the tools are: %s", truncateText(name, 80), strings.Join(names, ", "))
}

// finish judges the answer and fills in the totals.
func (a *attempt) finish(task Task, wall time.Duration) Run {
	run := a.run
	run.WallSeconds = wall.Seconds()
	if run.Rounds > 0 && a.usageRounds == run.Rounds {
		total := a.prompt + a.completion
		run.PromptTokens, run.CompletionTokens, run.TotalTokens = &a.prompt, &a.completion, &total
		run.PeakPromptTokens = &a.peakPrompt
	}
	if run.Outcome == OutcomeAnswered {
		ok, failed := task.Expect.Check(a.answer)
		run.Passed = ok
		if !ok {
			run.FailedExpectation = &failed
		}
	}
	if len(task.Expect.Items) > 0 {
		run.scoreItems(task.Expect.ScoreItems(a.answer))
	}
	run.Answer = truncateText(a.answer, maxAnswerBytes)
	return run
}

// scoreItems records the score of an items task in the run's items fields.
func (r *Run) scoreItems(score ItemScore) {
	missing, wrong, extra := len(score.Missing), len(score.Wrong), len(score.Extra)
	r.ItemsExpected, r.ItemsRight = &score.Expected, &score.Right
	r.ItemsMissing, r.ItemsWrong, r.ItemsExtra = capNames(score.Missing), capNames(score.Wrong), capNames(score.Extra)
	r.ItemsMissingCount, r.ItemsWrongCount, r.ItemsExtraCount = &missing, &wrong, &extra
}

// capNames keeps the first maxItemNamesListed names. It never returns nil, so the JSON of an items
// run holds an empty list where a task without items holds null.
func capNames(names []string) []string {
	if len(names) > maxItemNamesListed {
		return names[:maxItemNamesListed]
	}
	if names == nil {
		return []string{}
	}
	return names
}

// truncateText cuts s to at most n bytes on a rune boundary and marks the cut.
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "...[cut]"
}
