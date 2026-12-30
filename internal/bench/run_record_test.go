package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// replies serves each body in turn as a chat completion.
func replies(t *testing.T, bodies ...string) *ChatClient {
	t.Helper()
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, bodies[min(next, len(bodies)-1)])
		next++
	}))
	t.Cleanup(srv.Close)
	return NewChatClient(srv.URL, secret.Value{}, nil)
}

func TestCompleteMeasuresReasoningUnderEachName(t *testing.T) {
	tests := []struct {
		name, message string
		want          int // -1 for no reasoning field
	}{
		{"reasoning_content", `{"content":"","reasoning_content":"four"}`, 4},
		{"reasoning", `{"content":"","reasoning":"sevench"}`, 7},
		{"thinking", `{"content":"","thinking":"ab"}`, 2},
		{"one text under two names", `{"reasoning_content":"four","reasoning":"four"}`, 4},
		{"an empty field before a filled one", `{"reasoning_content":"","reasoning":"abc"}`, 3},
		{"present and empty", `{"reasoning_content":""}`, 0},
		{"absent", `{"content":"x","reasoning_content":null}`, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := replies(t, `{"choices":[{"message":`+tt.message+`}]}`)

			reply, err := client.Complete(context.Background(), "m", 0, nil, nil)

			got := -1
			if reply.ReasoningBytes != nil {
				got = *reply.ReasoningBytes
			}
			if err != nil || got != tt.want {
				t.Errorf("got %d (%v), want %d", got, err, tt.want)
			}
		})
	}
}

// echoBackend answers every call with "ok".
type echoBackend struct{ mode Mode }

func (b echoBackend) Mode() Mode { return b.mode }

func (b echoBackend) Tools(Task) ([]ToolDef, Offer) {
	return []ToolDef{{Name: executeTool}}, Offer{Offered: 1, Visible: 1}
}

func (b echoBackend) Call(context.Context, string, json.RawMessage) CallResult {
	return CallResult{Text: "ok"}
}

const scriptCall = `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"execute","arguments":"{\"code\":\"return 1\"}"}}]}}],"usage":{"prompt_tokens":5,"completion_tokens":9}}`

func TestRunRecordsHowTheLastReplyEndedWithoutScoringItsReasoning(t *testing.T) {
	last := `{"choices":[{"finish_reason":"length","message":{"content":"","reasoning_content":"the answer is 2"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`
	task := Task{ID: "t", Prompt: "q", Expect: Expect{Contains: []string{"2"}}}

	run := RunTask(context.Background(), replies(t, scriptCall, last), echoBackend{ModeCodeTypeScript}, task, RunSettings{Model: "m", MaxRounds: 4, Timeout: time.Minute})

	if run.Outcome != OutcomeAnswered || run.Answer != "" || run.Passed {
		t.Fatalf("outcome %q answer %q passed %v, want an empty answer that fails", run.Outcome, run.Answer, run.Passed)
	}
	if run.FinalFinishReason == nil || *run.FinalFinishReason != "length" || run.FinalCompletionTokens == nil ||
		*run.FinalCompletionTokens != 3 || run.FinalReasoningBytes == nil || *run.FinalReasoningBytes != 15 {
		t.Errorf("final fields = %v %v %v, want length, 3 and 15", run.FinalFinishReason, run.FinalCompletionTokens, run.FinalReasoningBytes)
	}
	if !slices.Equal(run.Scripts, []string{`{"code":"return 1"}`}) {
		t.Errorf("scripts = %q", run.Scripts)
	}
}

func TestRunKeepsNoScriptInPlainMode(t *testing.T) {
	task := Task{ID: "t", Prompt: "q"}

	run := RunTask(context.Background(), replies(t, scriptCall, `{"choices":[{"message":{"content":"done"}}]}`), echoBackend{ModePlain}, task, RunSettings{Model: "m", MaxRounds: 4, Timeout: time.Minute})

	if run.Scripts != nil || run.FinalFinishReason != nil || run.FinalCompletionTokens != nil {
		t.Errorf("scripts %q, final %v %v, want none", run.Scripts, run.FinalFinishReason, run.FinalCompletionTokens)
	}
}
