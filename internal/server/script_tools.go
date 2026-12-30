package server

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const scriptToolNote = "Call saved scripts listed as tools by name."

// syncScriptTools publishes availability changes. Definitions are immutable for the life of
// the profile, so an unchanged tool needs neither replacement nor a notification.
func (p *profile) syncScriptTools(previous, next *view) (listedBytes int) {
	for _, name := range p.cfg.ScriptTools {
		wasListed := previous != nil && previous.scriptTools[name]
		if !next.scriptTools[name] {
			if wasListed {
				p.mcp.RemoveTools(name)
			}
			continue
		}
		entry := next.scripts[name].Entry
		tool := &mcp.Tool{
			Name: name, Description: entry.Description, InputSchema: entry.InputSchema, OutputSchema: entry.OutputSchema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}
		if !wasListed {
			p.mcp.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return p.callScriptTool(ctx, name, req.Params.Arguments), nil
			})
		}
		if encoded, err := json.Marshal(tool); err == nil {
			listedBytes += len(encoded) + 1
		}
	}
	return listedBytes
}

func (p *profile) callScriptTool(ctx context.Context, name string, args json.RawMessage) *mcp.CallToolResult {
	// The SDK advertises the schema through the low-level handler. The saved-script binder
	// validates the raw arguments and reports errors without echoing values.
	reply := p.runScript(ctx, executeInput{Script: &name, Arguments: args, asTool: true})
	if !reply.OK {
		text := compactJSON(reply.Error)
		p.srv.opts.Observer.ObserveReply(false, len(text))
		return textResult(text, true)
	}
	text := string(reply.Result)
	result := textResult(text, false)
	result.StructuredContent = reply.Result
	size := len(text)
	if diagnostic := scriptToolDiagnostic(reply); diagnostic != "" {
		reply.Warnings = append(reply.Warnings, diagnostic)
	}
	for _, warning := range reply.Warnings {
		message := "Warning: " + warning
		result.Content = append(result.Content, &mcp.TextContent{Text: message})
		size += len(message)
	}
	p.srv.opts.Observer.ObserveReply(true, size)
	return result
}

// scriptToolDiagnostic reports missing detail through fixed text. Execute can show logs and call
// details from a new run.
func scriptToolDiagnostic(reply ExecuteReply) string {
	var notices []string
	if slices.ContainsFunc(reply.Calls, func(call CallInfo) bool { return call.Outcome != string(runner.OutcomeOK) }) {
		notices = append(notices, "Some function calls did not succeed.")
	}
	if reply.CallsOmitted > 0 {
		notices = append(notices, "The call summary omitted some calls.")
	}
	if len(notices) > 0 {
		notices = append(notices, "The result may be partial.")
	}
	switch {
	case reply.LogsTruncated:
		notices = append(notices, "The script's logs were truncated.")
	case len(reply.Logs) > 0:
		notices = append(notices, "The script produced logs.")
	}
	if len(notices) == 0 {
		return ""
	}
	notices = append(notices, "If execute is available, run the saved script there to get diagnostics. A new run may give a different result.")
	return strings.Join(notices, " ")
}
