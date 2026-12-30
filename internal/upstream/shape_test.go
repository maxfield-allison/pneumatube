package upstream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

func text(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }

func TestShapePicksTheValueAScriptSees(t *testing.T) {
	tests := []struct {
		name     string
		res      *mcp.CallToolResult
		wantKind ResultKind
		want     string
	}{
		{"structured content wins over text", &mcp.CallToolResult{Content: text(`"ignored"`), StructuredContent: map[string]any{"n": 1.0}}, KindStructured, `{"n":1}`},
		{"a structured array", &mcp.CallToolResult{StructuredContent: []any{1.0, "a"}}, KindStructured, `[1,"a"]`},
		{"json text is compacted", &mcp.CallToolResult{Content: text("{ \"a\": [1, 2] }\n")}, KindJSON, `{"a":[1,2]}`},
		{"a bare number in text is json", &mcp.CallToolResult{Content: text("42")}, KindJSON, `42`},
		{"text that is not json stays text", &mcp.CallToolResult{Content: text("done: 3 items")}, KindText, `"done: 3 items"`},
		{"several text parts are joined", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "a"}, &mcp.TextContent{Text: "b"}}}, KindText, `"a\nb"`},
		{"no content is null", &mcp.CallToolResult{}, KindEmpty, `null`},
		{"an image becomes a placeholder", &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: []byte("zz")}}}, KindText, `"[image omitted: image/png]"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, kind, err := shape("tool", tt.res, 1<<20)

			if err != nil || kind != tt.wantKind || string(got) != tt.want {
				t.Fatalf("got %s kind %q err %v, want %s kind %q", got, kind, err, tt.want, tt.wantKind)
			}
		})
	}
}

func TestShapeTurnsAnErrorResultIntoAToolErrorWithTheUpstreamsText(t *testing.T) {
	_, _, err := shape("tool", &mcp.CallToolResult{IsError: true, Content: text("  no such project\n")}, 1<<20)

	var toolErr *ToolError
	if !errors.As(err, &toolErr) || toolErr.Message != "no such project" {
		t.Fatalf("err = %#v, want a ToolError with the trimmed text", err)
	}
}

func TestShapeGivesAnErrorWithoutTextAMessage(t *testing.T) {
	_, _, err := shape("tool", &mcp.CallToolResult{IsError: true}, 1<<20)

	if err == nil || err.Error() != "the tool reported an error without a message" {
		t.Fatalf("err = %v, want the stock message", err)
	}
}

func TestShapeMarksToolErrorTextCutWithinItsByteBudget(t *testing.T) {
	for _, tt := range []struct {
		name, input, want string
	}{
		{"just under", strings.Repeat("x", 1999), strings.Repeat("x", 1999)},
		{"exactly at the limit", strings.Repeat("x", 2000), strings.Repeat("x", 2000)},
		{"just over", strings.Repeat("x", 2001), strings.Repeat("x", 1992) + "...[cut]"},
		{"cut within a rune", strings.Repeat("x", 1991) + strings.Repeat("é", 5), strings.Repeat("x", 1991) + "...[cut]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := shape("tool", &mcp.CallToolResult{IsError: true, Content: text(tt.input)}, 1<<20)

			var toolErr *ToolError
			if !errors.As(err, &toolErr) {
				t.Fatalf("err = %v, want a ToolError", err)
			}
			if got := toolErr.Message; got != tt.want || !utf8.ValidString(got) {
				t.Errorf("got %d bytes ending in %q, want %d valid UTF-8 bytes ending in %q", len(got), got[max(0, len(got)-12):], len(tt.want), tt.want[len(tt.want)-12:])
			}
		})
	}
}

func TestClassifyFlattensAndMarksRPCRejectionDetailCutWithinItsByteBudget(t *testing.T) {
	client := &Client{redact: newRedactor(nil)}
	for _, tt := range []struct {
		name, input, want string
	}{
		{"just under", "a\nb" + strings.Repeat("x", 116), "a b" + strings.Repeat("x", 116)},
		{"exactly at the limit", strings.Repeat("x", 120), strings.Repeat("x", 120)},
		{"just over", strings.Repeat("x", 121), strings.Repeat("x", 112) + "...[cut]"},
		{"cut within a rune", strings.Repeat("x", 111) + strings.Repeat("é", 5), strings.Repeat("x", 111) + "...[cut]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			err := client.classify(ctx, ctx, "tool", &jsonrpc.Error{Code: rpcInvalidParams, Message: tt.input}, false)

			var callErr *CallError
			if !errors.As(err, &callErr) || !errors.Is(err, ErrRejected) {
				t.Fatalf("err = %v, want a rejection", err)
			}
			if got := callErr.Detail; got != tt.want || !utf8.ValidString(got) {
				t.Errorf("got %d bytes of detail ending in %q, want %d valid UTF-8 bytes ending in %q", len(got), got[max(0, len(got)-12):], len(tt.want), tt.want[len(tt.want)-12:])
			}
		})
	}
}

func TestShapeRefusesAResultOverTheSizeLimit(t *testing.T) {
	_, _, err := shape("tool", &mcp.CallToolResult{Content: text(strings.Repeat("x", 100))}, 50)

	var callErr *CallError
	if !errors.As(err, &callErr) || !errors.Is(callErr.Kind, ErrTooLarge) || !strings.Contains(callErr.Error(), "limit is 50") {
		t.Fatalf("err = %v, want a too-large CallError naming the limit", err)
	}
}

func TestConvertToolDropsToolsWithUnusableNames(t *testing.T) {
	long := strings.Repeat("n", MaxToolNameBytes+1)
	tests := []struct {
		name string
		tool *mcp.Tool
		want string
	}{
		{"nil entry", nil, "an empty entry"},
		{"empty name", &mcp.Tool{Name: ""}, "has no name"},
		{"long name", &mcp.Tool{Name: long}, "longer than 256 bytes"},
		{"invalid UTF-8", &mcp.Tool{Name: "a\xffb"}, "not valid UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, skip := convertTool(tt.tool, map[string]bool{})

			if skip == nil || !strings.Contains(skip.Reason, tt.want) {
				t.Fatalf("skip = %+v, want a reason containing %q", skip, tt.want)
			}
		})
	}
}

func TestConvertToolKeepsTheFirstOfTwoToolsWithOneName(t *testing.T) {
	seen := map[string]bool{}
	_, first := convertTool(&mcp.Tool{Name: "dup"}, seen)

	_, second := convertTool(&mcp.Tool{Name: "dup"}, seen)

	if first != nil || second == nil || !strings.Contains(second.Reason, "more than once") {
		t.Fatalf("first skip = %v, second skip = %+v, want only the second dropped", first, second)
	}
}

func TestConvertToolBoundsDescriptionsAndDropsOversizedSchemas(t *testing.T) {
	huge := map[string]any{"type": "object", "description": strings.Repeat("d", MaxSchemaBytes+1)}

	tool, skip := convertTool(&mcp.Tool{Name: "big", Description: strings.Repeat("x", MaxDescriptionBytes+10), InputSchema: huge, OutputSchema: "not an object"}, map[string]bool{})

	if skip != nil || len(tool.Description) != MaxDescriptionBytes || tool.InputSchema != nil || tool.OutputSchema != nil {
		t.Fatalf("tool = %d-byte description, input %v, output %v, skip %v; want a bounded description and generic schemas", len(tool.Description), tool.InputSchema != nil, tool.OutputSchema != nil, skip)
	}
}

func TestRedactorRemovesAValueAndItsTokenFromText(t *testing.T) {
	r := newRedactor([]Header{{Name: "Authorization", Value: secret.New("Bearer abc123xyz")}})

	got := r.text(fmt.Sprintf("sent %q and then abc123xyz again", "Bearer abc123xyz"))

	if strings.Contains(got, "abc123xyz") {
		t.Fatalf("redacted text %q still has the token", got)
	}
}
