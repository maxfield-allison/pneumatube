package server

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

// savedScriptsMarker is the line of an instructions text that ProfileInstructions replaces with the
// profile's saved scripts.
const savedScriptsMarker = "{saved_scripts}"

// savedScriptSummaryLimit bounds one saved script's line, so a long description cannot crowd the
// system prompt that clients put the instructions into.
const savedScriptSummaryLimit = 160

// DefaultInstructions is sent to a connecting client when the configuration sets no text. MCP
// clients put it in the model's system prompt, where it is read before any tool is chosen. It says
// when a script beats separate calls, including the chain that starts as one small lookup and
// grows, which choice probes showed models miss most.
const DefaultInstructions = `Pneumatube runs read-only calls to the connected tools inside one short script and returns only what the script returns.

Use execute when an answer needs two or more reads: a list followed by a read per item, several queries, reads across systems, or counting and filtering a long result. Returning only what you need can reduce token use. Elapsed time varies by workload, and counts depend on the returned data and the script's logic.

Decide again at the second read. A question that began as one small lookup often grows: once one read has answered part of it and another is needed, make that read and every later one inside one execute script. A question that one read settles needs no script.

{saved_scripts}

For any other chain: search for the functions, describe the ones you will call, then execute one script that returns only the fields the answer needs.

If your client defers tool definitions, load search, describe and execute together before the first read.`

// ProfileInstructions returns text with its {saved_scripts} line replaced by a list of the
// profile's saved scripts. Without a list, the line and the blank line after it are removed.
func ProfileInstructions(text string, scripts []scriptlibrary.Entry, withLibrary bool) string {
	if !strings.Contains(text, savedScriptsMarker) {
		return text
	}
	list := ""
	if withLibrary && len(scripts) > 0 {
		list = savedScriptList(scripts)
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != savedScriptsMarker {
			out = append(out, lines[i])
			continue
		}
		if list != "" {
			out = append(out, list)
			continue
		}
		if i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == "" {
			i++ // skip the blank line after the marker, so no gap is left
		}
	}
	return strings.Join(out, "\n")
}

// withAvailableScriptInstructions uses the current view for both MCP handshake methods.
func (p *profile) withAvailableScriptInstructions(text string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return result, err
			}
			var instructions *string
			switch reply := result.(type) {
			case *mcp.InitializeResult:
				instructions = &reply.Instructions
			case *mcp.DiscoverResult:
				instructions = &reply.Instructions
			default:
				return result, nil
			}
			v := p.view.Load()
			note := ""
			if len(v.scriptTools) > 0 {
				note = scriptToolNote
			}
			if p.cfg.HideCoreTools {
				*instructions = strings.TrimSpace("Use the tools listed for this profile. " + note)
				return result, nil
			}
			var scripts []scriptlibrary.Entry
			for _, entry := range p.cfg.Scripts {
				if _, available := v.scripts[entry.Name]; available && !v.scriptTools[entry.Name] {
					scripts = append(scripts, entry)
				}
			}
			*instructions = ProfileInstructions(text, scripts, len(scripts) > 0)
			if note != "" {
				*instructions = strings.TrimSpace(*instructions + "\n\n" + note)
			}
			return result, nil
		}
	}
}

func savedScriptList(scripts []scriptlibrary.Entry) string {
	var b strings.Builder
	b.WriteString(`Saved scripts already cover common chains. Run one with execute({script: "<name>", arguments: {...}}); describe gives its arguments.`)
	for _, s := range scripts {
		b.WriteString("\n- ")
		b.WriteString(s.Name)
		if summary := firstSentence(s.Description); summary != "" {
			b.WriteString(": ")
			b.WriteString(summary)
		}
	}
	return b.String()
}

// firstSentence returns a description's first sentence, cut to savedScriptSummaryLimit runes.
func firstSentence(description string) string {
	s := strings.TrimSpace(description)
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	if r := []rune(s); len(r) > savedScriptSummaryLimit {
		s = strings.TrimSpace(string(r[:savedScriptSummaryLimit-1])) + "…"
	}
	return s
}
