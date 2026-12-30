package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	// maxChatResponseBytes bounds one reply from the endpoint.
	maxChatResponseBytes = 16 << 20
	// maxErrorExcerptBytes bounds the part of an error body shown to the operator.
	maxErrorExcerptBytes = 300
	userAgent            = "pneumatube-bench"
)

// Message is one entry of the conversation, in the chat-completions shape.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall is one function call the model asked for.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the function and carries its arguments as the JSON text the model wrote.
type FunctionCall struct {
	Name      string    `json:"name"`
	Arguments Arguments `json:"arguments"`
}

// Arguments is the text of a call's arguments. The API sends a string; some servers send the
// object itself, which is kept as its JSON text. It is always sent back as a string.
type Arguments string

// UnmarshalJSON accepts a JSON string, or any other JSON value as its text.
func (a *Arguments) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*a = Arguments(s)
		return nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		*a = ""
		return nil
	}
	*a = Arguments(trimmed)
	return nil
}

// ToolDef is one function offered to the model.
type ToolDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// wireTool is a tool in the shape the request carries.
type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func toWireTools(defs []ToolDef) []wireTool {
	out := make([]wireTool, len(defs))
	for i, d := range defs {
		out[i].Type = "function"
		out[i].Function.Name = d.Name
		out[i].Function.Description = d.Description
		out[i].Function.Parameters = d.Parameters
		if len(d.Parameters) == 0 {
			out[i].Function.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}
	}
	return out
}

type chatRequest struct {
	Model       string     `json:"model"`
	Messages    []Message  `json:"messages"`
	Tools       []wireTool `json:"tools,omitempty"`
	Temperature float64    `json:"temperature"`
	Stream      bool       `json:"stream"`
	// ReasoningEffort is left out unless the operator asked for one.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// Usage is what the endpoint reported for one reply. Either count is nil when it was missing.
type Usage struct {
	PromptTokens     *int `json:"prompt_tokens"`
	CompletionTokens *int `json:"completion_tokens"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
			// Servers name a model's reasoning differently. Only its length is kept.
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"`
			Thinking         json.RawMessage `json:"thinking"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

// Reply is the first choice of one answer from the endpoint, with the size of the exchange.
type Reply struct {
	Content   string
	ToolCalls []ToolCall
	// FinishReason is why the endpoint says the reply ended, empty when it did not say.
	FinishReason string
	// ReasoningBytes is the length of the reply's reasoning, which is not part of its content;
	// nil when the reply carried no reasoning field.
	ReasoningBytes *int
	// Usage is nil when the endpoint reported no complete usage for this reply.
	Usage         *Usage
	RequestBytes  int
	ResponseBytes int
}

// Chat is one endpoint at which a model can be asked for the next message of a conversation.
type Chat interface {
	Complete(ctx context.Context, model string, temperature float64, messages []Message, tools []ToolDef) (Reply, error)
}

// ChatClient talks to an OpenAI-compatible chat-completions endpoint, without streaming.
type ChatClient struct {
	// ReasoningEffort, when not empty, is sent as reasoning_effort with every request. It is one
	// of ReasoningEfforts.
	ReasoningEffort string

	url  string
	key  secret.Value
	http *http.Client
}

// ReasoningEfforts are the values of reasoning_effort that a benchmark accepts. An endpoint or a
// model may honor only some of them.
func ReasoningEfforts() []string { return []string{"none", "minimal", "low", "medium", "high"} }

// NewChatClient returns a client for POST {baseURL}/chat/completions. The key may be empty. A nil
// httpClient means a client with no timeout of its own: every call is bounded by its context.
func NewChatClient(baseURL string, key secret.Value, httpClient *http.Client) *ChatClient {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	return &ChatClient{url: strings.TrimRight(baseURL, "/") + "/chat/completions", key: key, http: httpClient}
}

// EndpointError is a reply that is not a usable answer: a status other than 200, or a body that is
// not a chat completion. Its text never holds the API key.
type EndpointError struct {
	Status  int
	Message string
}

func (e *EndpointError) Error() string { return e.Message }

// Complete sends the conversation and returns the model's next message. An error from the
// network or the endpoint comes back with its text already free of the API key; the caller
// reads its own context to tell a timeout from an endpoint failure.
func (c *ChatClient) Complete(ctx context.Context, model string, temperature float64, messages []Message, tools []ToolDef) (Reply, error) {
	body, err := json.Marshal(chatRequest{Model: model, Messages: messages, Tools: toWireTools(tools), Temperature: temperature, ReasoningEffort: c.ReasoningEffort})
	if err != nil {
		return Reply{}, fmt.Errorf("encoding the request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return Reply{}, errors.New(c.redact(fmt.Sprintf("building the request: %v", err)))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if !c.key.IsEmpty() {
		req.Header.Set("Authorization", "Bearer "+c.key.Reveal())
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Reply{}, errors.New(c.redact(fmt.Sprintf("the endpoint could not be reached: %v", err)))
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxChatResponseBytes+1))
	if cerr := resp.Body.Close(); readErr == nil {
		readErr = cerr
	}
	if readErr != nil {
		return Reply{}, errors.New(c.redact(fmt.Sprintf("reading the endpoint's reply: %v", readErr)))
	}
	if len(data) > maxChatResponseBytes {
		return Reply{}, &EndpointError{Status: resp.StatusCode, Message: fmt.Sprintf("the endpoint's reply is larger than %d bytes", maxChatResponseBytes)}
	}
	if resp.StatusCode != http.StatusOK {
		return Reply{}, &EndpointError{Status: resp.StatusCode, Message: fmt.Sprintf("the endpoint answered %d: %s", resp.StatusCode, excerpt(c.redact(string(data))))}
	}
	return c.parse(data, len(body))
}

// parse reads a chat completion. A reply with no choice is an endpoint error, not an answer.
func (c *ChatClient) parse(data []byte, requestBytes int) (Reply, error) {
	var parsed chatResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return Reply{}, &EndpointError{Status: http.StatusOK, Message: c.redact(fmt.Sprintf("the endpoint's reply is not a chat completion: %v", err))}
	}
	if len(parsed.Choices) == 0 {
		return Reply{}, &EndpointError{Status: http.StatusOK, Message: "the endpoint's reply has no choices"}
	}
	choice := parsed.Choices[0]
	msg := choice.Message
	reply := Reply{Content: msg.Content, ToolCalls: msg.ToolCalls, FinishReason: choice.FinishReason,
		ReasoningBytes: reasoningBytes(msg.ReasoningContent, msg.Reasoning, msg.Thinking),
		RequestBytes:   requestBytes, ResponseBytes: len(data)}
	if u := parsed.Usage; u != nil && u.PromptTokens != nil && u.CompletionTokens != nil {
		reply.Usage = u
	}
	return reply, nil
}

// reasoningBytes measures the first of the fields that holds anything: the length of a string,
// or of the JSON text of any other value. Servers may send the same reasoning under two names,
// so the fields are not added up. It is 0 when a field is there and empty, nil when none is.
func reasoningBytes(fields ...json.RawMessage) *int {
	var found *int
	for _, field := range fields {
		if len(field) == 0 || string(field) == "null" {
			continue
		}
		n := len(field)
		var text string
		if json.Unmarshal(field, &text) == nil {
			n = len(text)
		}
		if n > 0 {
			return &n
		}
		found = &n
	}
	return found
}

// redact removes the API key from text that may have come from, or be about, the endpoint.
func (c *ChatClient) redact(text string) string {
	if c.key.IsEmpty() {
		return text
	}
	return strings.ReplaceAll(text, c.key.Reveal(), "[redacted]")
}

// excerpt returns the start of an error body as one line of printable text.
func excerpt(body string) string {
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, body)
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > maxErrorExcerptBytes {
		cut := maxErrorExcerptBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	if text == "" {
		return "(empty body)"
	}
	return text
}
