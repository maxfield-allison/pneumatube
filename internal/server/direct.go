package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// ValidateDirectTools checks the shared direct tool configuration contract.
func ValidateDirectTools(names []string) error { return policy.ValidateDirectTools(names) }

// syncDirectTools refreshes the configured direct tools after publishing a catalogue view. It
// returns the size of the tool definitions it added, as a client lists them.
// Profile configuration is immutable. RemoveTools is idempotent; AddTool replaces definitions
// and notifies clients. A handler already obtained by the SDK still checks its definition.
func (p *profile) syncDirectTools(names []string, writeAllowed func(string) bool) (listedBytes int) {
	if ValidateDirectTools(names) != nil {
		return 0
	}
	exposed := make([]string, len(names))
	for i, name := range names {
		exposed[i] = "direct_" + name
	}
	p.mcp.RemoveTools(exposed...)
	v := p.view.Load()
	if v == nil {
		return 0
	}
	for _, name := range names {
		fn, ok := v.visible.Lookup(name)
		if !ok {
			continue
		}
		tool, handler := p.directTool(fn, writeAllowed)
		if tool != nil {
			p.mcp.AddTool(tool, handler)
			if encoded, err := json.Marshal(tool); err == nil {
				listedBytes += len(encoded) + 1 // the comma between tools in the list
			}
		}
	}
	return listedBytes
}

// directTool accepts only object input schemas that the SDK can advertise. It does not
// substitute a permissive schema when the upstream definition is missing or invalid.
func (p *profile) directTool(fn catalogue.Function, writeAllowed func(string) bool) (*mcp.Tool, mcp.ToolHandler) {
	if !directAllowed(fn, writeAllowed) {
		return nil, nil
	}
	var schema map[string]any
	if json.Unmarshal(fn.InputSchema, &schema) != nil || schema["type"] != "object" {
		return nil, nil
	}
	tool := &mcp.Tool{Name: "direct_" + fn.Name, Description: fn.Description, InputSchema: schema}
	if len(fn.OutputSchema) > 0 {
		var output map[string]any
		if json.Unmarshal(fn.OutputSchema, &output) != nil || output == nil {
			return nil, nil
		}
		tool.OutputSchema = output
	}
	tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: fn.Class == catalogue.ClassRead, DestructiveHint: fn.Annotations.Destructive}
	return tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return p.callDirect(ctx, req, fn, writeAllowed), nil
	}
}

// directFailure is the reply to a direct tool call that failed. A direct tool has no error object,
// so the answer an execute error gives as its retry field ends the text, as "retry: now",
// "retry: later" or "retry: no", where a client can read it without parsing the sentence. When the
// failure has a status block, the text carries it as compact JSON before the retry answer, as
// "; status: {...}"; it is the same block an execute error carries.
func directFailure(text string, retry guidance.Retry, status *ErrorStatus) *mcp.CallToolResult {
	if status != nil {
		text += "; status: " + compactJSON(status)
	}
	return textResult(text+"; retry: "+string(retry), true)
}

func directAllowed(fn catalogue.Function, writeAllowed func(string) bool) bool {
	if fn.Annotations.ReadOnly && fn.Annotations.Destructive != nil && *fn.Annotations.Destructive {
		return false
	}
	return fn.Class == catalogue.ClassRead || (fn.Tool == fn.Name && writeAllowed != nil && writeAllowed(fn.Name))
}

func (p *profile) callDirect(ctx context.Context, req *mcp.CallToolRequest, advertised catalogue.Function, writeAllowed func(string) bool) *mcp.CallToolResult {
	// Exactly one immutable view governs authorization and dispatch for this call.
	v := p.view.Load()
	if v == nil {
		return directFailure("direct tool is unavailable; refresh the tool list", guidance.RetryNo, nil)
	}
	current, ok := v.visible.Lookup(advertised.Name)
	if !ok || !directAllowed(current, writeAllowed) || current.Class != advertised.Class || current.Tool != advertised.Tool || current.Upstream != advertised.Upstream ||
		!bytes.Equal(current.InputSchema, advertised.InputSchema) || !bytes.Equal(current.OutputSchema, advertised.OutputSchema) {
		return directFailure("direct tool is unavailable; refresh the tool list", guidance.RetryNo, nil)
	}
	args := json.RawMessage(`{}`)
	if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
		args = req.Params.Arguments
	}
	if len(args) > runner.MaxCallArgsBytes || !json.Valid(args) || len(bytes.TrimSpace(args)) == 0 || bytes.TrimSpace(args)[0] != '{' {
		return directFailure("direct tool arguments must be a JSON object within the call byte limit", guidance.RetryNo, nil)
	}
	s := p.srv
	if !s.beginScript() {
		return directFailure("the server is shutting down", guidance.ForType(ErrTypeShuttingDown), p.statusFor(ErrTypeShuttingDown, "", ""))
	}
	defer s.endScript()
	// A direct call does not queue: it is one upstream call, and the model that made it can retry.
	release := s.admit.tryAcquire(&p.slots)
	if release == nil {
		return directFailure("direct tool is busy", guidance.ForType(ErrTypeBusy), p.statusFor(ErrTypeBusy, "", ""))
	}
	defer release()
	limits := p.cfg.Limits.WithDefaults()
	timeout := min(limits.CallTimeout, limits.WallTime)
	callCtx, cancel := context.WithTimeoutCause(ctx, timeout, guidance.ErrCallDeadline)
	defer cancel()
	defer context.AfterFunc(s.killCtx, cancel)()
	if request := requestContext(ctx); request != nil {
		// The client went away, so nobody can read the reply: end the call and free its slot. This
		// cancels without the call's deadline cause, so it is not counted against the upstream.
		defer context.AfterFunc(request, cancel)()
	}
	start := time.Now()
	handler := dispatch.New(v.visible, s.opts.Caller, nil).Handler(nil)
	value, err := p.observeCalls("", p.refreshOnUnknownTool(handler))(callCtx, 1, advertised.Name, args)
	if err != nil {
		p.logger.Warn("direct call failed", "function", advertised.Name, "duration_ms", time.Since(start).Milliseconds())
		info, _ := guidance.Of(err) // no guidance (the caller went away): nothing is worth repeating
		var refreshed *unknownToolError
		if errors.As(err, &refreshed) {
			return directFailure(directRefreshedText, cmp.Or(info.Retry, guidance.RetryNo), nil)
		}
		return directFailure("direct tool call failed or timed out", cmp.Or(info.Retry, guidance.RetryNo), p.statusFor("", guidance.Kind(callOutcome(err)), advertised.Upstream))
	}
	if callCtx.Err() != nil {
		return directFailure("direct tool call failed or timed out", guidance.ForKind(guidance.KindTimeout), p.statusFor("", guidance.KindTimeout, advertised.Upstream))
	}
	if len(value) == 0 {
		value = json.RawMessage(`null`)
	}
	if len(value) > min(limits.MaxResultBytes, runner.MaxCallResultBytes) || !json.Valid(value) {
		return directFailure("direct tool result exceeds the byte limit or is invalid", guidance.RetryNo, nil)
	}
	var plain string
	if bytes.TrimSpace(value)[0] == '"' && json.Unmarshal(value, &plain) == nil {
		return textResult(plain, false)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(value)}}, StructuredContent: value}
}
