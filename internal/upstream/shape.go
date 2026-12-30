package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ResultKind says which part of an upstream result became the value a script sees.
type ResultKind string

// How a result was shaped.
const (
	// KindStructured: the upstream supplied structured content, used as is.
	KindStructured ResultKind = "structured"
	// KindJSON: the upstream's text parsed as JSON.
	KindJSON ResultKind = "json"
	// KindText: the upstream's text did not parse as JSON and is passed as a string.
	KindText ResultKind = "text"
	// KindEmpty: the upstream returned nothing; the value is null.
	KindEmpty ResultKind = "empty"
)

// ResultID records where a result came from. It is kept in the call summary and is never part of
// the value a script sees.
type ResultID struct {
	Upstream string `json:"upstream"`
	Tool     string `json:"tool"`
	// Seq counts calls through one client, starting at 1.
	Seq uint64 `json:"seq"`
}

// String formats the id as "upstream/tool#seq".
func (id ResultID) String() string { return fmt.Sprintf("%s/%s#%d", id.Upstream, id.Tool, id.Seq) }

// Result is a successful call shaped for a script.
type Result struct {
	ID    ResultID
	Value json.RawMessage
	Kind  ResultKind
	// Attempts counts the initial attempt and connection-failure retries. Resends after
	// credential renewal or session replacement do not count. Failed calls report it too.
	Attempts int
}

// shape turns a tool result into the JSON value a script receives. Structured content wins; then
// text that parses as JSON; then the text itself. A result with isError set becomes a ToolError.
func shape(tool string, res *mcp.CallToolResult, maxBytes int) (json.RawMessage, ResultKind, error) {
	if res == nil {
		return nil, "", &CallError{Tool: tool, Kind: ErrRejected, Detail: "the upstream returned no result"}
	}
	text := contentText(res.Content)
	if res.IsError {
		return nil, "", &ToolError{Tool: tool, Message: errorMessage(text, res.StructuredContent)}
	}
	value, kind, err := chooseValue(text, res.StructuredContent)
	if err != nil {
		return nil, "", &CallError{Tool: tool, Kind: ErrRejected, Detail: "the result could not be encoded as JSON", Cause: err}
	}
	if len(value) > maxBytes {
		return nil, "", &CallError{Tool: tool, Kind: ErrTooLarge,
			Detail: fmt.Sprintf("the result is %d bytes and the limit is %d; ask for less (filter or page in the call)", len(value), maxBytes)}
	}
	return value, kind, nil
}

func chooseValue(text string, structured any) (json.RawMessage, ResultKind, error) {
	if structured != nil {
		v, err := json.Marshal(structured)
		return v, KindStructured, err
	}
	trimmed := strings.TrimSpace(text)
	switch {
	case trimmed == "":
		return json.RawMessage("null"), KindEmpty, nil
	case json.Valid([]byte(trimmed)):
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(trimmed)); err != nil {
			return nil, "", err
		}
		return compact.Bytes(), KindJSON, nil
	}
	v, err := json.Marshal(text)
	return v, KindText, err
}

// contentText joins the text parts of a result with newlines. A part that is not text becomes a
// short placeholder, so a script learns something was left out without receiving binary data.
func contentText(content []mcp.Content) string {
	parts := make([]string, 0, len(content))
	for _, c := range content {
		switch c := c.(type) {
		case *mcp.TextContent:
			if c != nil {
				parts = append(parts, c.Text)
			}
		case *mcp.ImageContent:
			if c != nil {
				parts = append(parts, fmt.Sprintf("[image omitted: %s]", cleanLabel(c.MIMEType)))
			}
		case *mcp.AudioContent:
			if c != nil {
				parts = append(parts, fmt.Sprintf("[audio omitted: %s]", cleanLabel(c.MIMEType)))
			}
		case *mcp.ResourceLink:
			if c != nil {
				parts = append(parts, fmt.Sprintf("[resource link omitted: %s]", cleanLabel(c.URI)))
			}
		case *mcp.EmbeddedResource:
			parts = append(parts, embeddedText(c))
		}
	}
	return strings.Join(parts, "\n")
}

func embeddedText(c *mcp.EmbeddedResource) string {
	if c == nil || c.Resource == nil {
		return "[resource omitted]"
	}
	if c.Resource.Text != "" {
		return c.Resource.Text
	}
	return fmt.Sprintf("[resource omitted: %s]", cleanLabel(c.Resource.URI))
}

// errorMessage picks the text a script sees for a tool-reported error.
func errorMessage(text string, structured any) string {
	msg := strings.TrimSpace(text)
	if msg == "" && structured != nil {
		if raw, err := json.Marshal(structured); err == nil {
			msg = string(raw)
		}
	}
	if msg == "" {
		msg = "the tool reported an error without a message"
	}
	return truncateErrorMessage(msg, MaxErrorMessageBytes)
}

const maxLabelBytes = 120

// cleanLabel shortens and flattens a short upstream-supplied label for a placeholder.
func cleanLabel(s string) string {
	return truncateUTF8(flattenLabel(s), maxLabelBytes)
}

func flattenLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// truncateErrorMessage reserves space for the marker inside the byte budget.
func truncateErrorMessage(s string, maxBytes int) string {
	const marker = "...[cut]"
	if len(s) <= maxBytes {
		return s
	}
	return truncateUTF8(s, maxBytes-len(marker)) + marker
}

// truncateUTF8 cuts s to at most maxBytes bytes without splitting a character.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
