package upstream

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// FuzzShape shapes an arbitrary upstream result. The upstream is untrusted, so whatever it sends,
// a script must receive either a valid JSON value within the size limit or an error, and an error
// message must stay within its bound.
func FuzzShape(f *testing.F) {
	for _, seed := range shapeSeeds() {
		f.Add(seed.text, seed.structured, seed.isError)
	}
	f.Fuzz(func(t *testing.T, content, structuredJSON string, isError bool) {
		const maxBytes = 512
		res := &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: content},
				&mcp.ImageContent{MIMEType: content},
				&mcp.ResourceLink{URI: content},
				&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: content}},
			},
			IsError: isError,
		}
		if structuredJSON != "" {
			var decoded any
			if json.Unmarshal([]byte(structuredJSON), &decoded) != nil {
				return
			}
			res.StructuredContent = decoded
		}
		value, kind, err := shape("probe", res, maxBytes)
		if err != nil {
			var toolErr *ToolError
			if errors.As(err, &toolErr) && (len(toolErr.Message) > MaxErrorMessageBytes || !utf8.ValidString(toolErr.Message) && utf8.ValidString(content)) {
				t.Fatalf("tool error message of %d bytes breaks its bound or splits a character", len(toolErr.Message))
			}
			return
		}
		if len(value) > maxBytes || !json.Valid(value) {
			t.Fatalf("a %s result of %d bytes is oversized or not JSON: %.80q", kind, len(value), value)
		}
		if kind == KindText && !strings.HasPrefix(string(value), `"`) {
			t.Fatalf("a text result must be a JSON string: %.80q", value)
		}
	})
}

type shapeSeed struct {
	text, structured string
	isError          bool
}

func shapeSeeds() []shapeSeed {
	return []shapeSeed{
		{`{"items":[1,2,3]}`, "", false},
		{"  [1, 2]\n", "", false},
		{"plain text, not JSON", "", false},
		{"", "", false},
		{"done", `{"n":1}`, false},
		{"boom", "", true},
		{"", `{"error":"structured"}`, true},
		{strings.Repeat("é", 2500), "", true},  // error text over its byte bound, two bytes per rune
		{strings.Repeat("x", 4096), "", false}, // over the result size limit
		{strings.Repeat("[", 5000) + strings.Repeat("]", 5000), "", false},
		{"\x00\xff\xfe", "", false},
		{`{"a":1,"a":2}`, "", false},
		{"   \x85", "", false},
		{"1e999", "", false},
		{"", `[` + strings.Repeat(`{"k":"v"},`, 100) + `1]`, false},
		{"", `null`, false},
	}
}
