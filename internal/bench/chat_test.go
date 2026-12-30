package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const chatTestKey = "chat-test-key-6b1d"

func TestCompleteReadsToolCallArgumentsGivenAsAnObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"echo","arguments":{"text":"hi"}}}]}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	client := NewChatClient(srv.URL, secret.Value{}, nil)

	reply, err := client.Complete(context.Background(), "m", 0, []Message{{Role: "user", Content: "q"}}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(reply.ToolCalls) != 1 || string(reply.ToolCalls[0].Function.Arguments) != `{"text":"hi"}` {
		t.Fatalf("tool calls = %+v, want the object kept as its JSON text", reply.ToolCalls)
	}
	if reply.Usage == nil || *reply.Usage.PromptTokens != 5 || *reply.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v, want 5 and 2", reply.Usage)
	}
}

func TestCompleteSendsArgumentsBackAsAString(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)
	client := NewChatClient(srv.URL+"/", secret.Value{}, nil)
	call := ToolCall{ID: "a", Type: "function", Function: FunctionCall{Name: "echo", Arguments: `{"text":"hi"}`}}

	_, err := client.Complete(context.Background(), "m", 0, []Message{{Role: "assistant", ToolCalls: []ToolCall{call}}}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	msg := sent["messages"].([]any)[0].(map[string]any)
	fn := msg["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn["arguments"] != `{"text":"hi"}` {
		t.Fatalf("arguments sent = %#v, want the JSON text as a string", fn["arguments"])
	}
}

func TestCompleteKeepsTheKeyOutOfAnErrorThatEchoesIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad credential "+r.Header.Get("Authorization"), http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	client := NewChatClient(srv.URL, secret.New(chatTestKey), nil)

	_, err := client.Complete(context.Background(), "m", 0, nil, nil)

	if err == nil || strings.Contains(err.Error(), chatTestKey) || !strings.Contains(err.Error(), "answered 401") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("error = %v, want a 401 error with the key redacted", err)
	}
}

func TestCompleteRejectsAReplyWithNoChoice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"choices":[]}`) }))
	t.Cleanup(srv.Close)
	client := NewChatClient(srv.URL, secret.Value{}, nil)

	_, err := client.Complete(context.Background(), "m", 0, nil, nil)

	if err == nil || !strings.Contains(err.Error(), "no choices") {
		t.Fatalf("error = %v, want one that says there are no choices", err)
	}
}
