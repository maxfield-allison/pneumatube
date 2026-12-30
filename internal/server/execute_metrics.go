package server

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

type executeAttemptKey struct{}

type executeAttempt struct {
	source     observability.ScriptSource
	script     string
	classified bool
	result     observability.ScriptRunResult
}

// observeExecuteAttempts includes SDK argument refusals and calls to named script tools.
func (p *profile) observeExecuteAttempts(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		attempt := &executeAttempt{}
		if call.Params.Name != ToolExecute {
			if !slices.Contains(p.cfg.ScriptTools, call.Params.Name) {
				return next(ctx, method, req)
			}
			attempt.source, attempt.script, attempt.classified = observability.ScriptTool, call.Params.Name, true
		} else if p.cfg.HideCoreTools {
			return next(ctx, method, req)
		}
		result := observability.ScriptRunError
		defer func() {
			if !attempt.classified {
				attempt.source, attempt.script = rejectedExecuteSource(call.Params.Arguments)
			}
			p.srv.opts.Observer.CountScriptRun(attempt.source, result)
			if attempt.source == observability.ScriptSaved || attempt.source == observability.ScriptTool {
				p.srv.opts.Observer.CountSavedScriptRun(attempt.script, result)
			}
		}()
		reply, err := next(context.WithValue(ctx, executeAttemptKey{}, attempt), method, req)
		if response, ok := reply.(*mcp.CallToolResult); err == nil && ok && response != nil && !response.IsError {
			result = attempt.result
		}
		return reply, err
	}
}

// rejectedExecuteSource uses only the fields that identify the requested form. The SDK can
// reject other fields or a saved request on a profile whose schema only advertises code.
// The script name is returned as given; the observer counts a name the library does not hold
// as "other".
func rejectedExecuteSource(arguments json.RawMessage) (observability.ScriptSource, string) {
	var form struct {
		Code   *string `json:"code"`
		Script *string `json:"script"`
	}
	if err := json.Unmarshal(arguments, &form); err != nil {
		return observability.ScriptUnknown, ""
	}
	in := executeInput{Code: form.Code, Script: form.Script}
	return in.requestedSource(), in.scriptName()
}

// scriptName is the saved script the input names, or "" when it names none.
func (in executeInput) scriptName() string {
	if in.Script == nil {
		return ""
	}
	return *in.Script
}

// requestedSource counts the requested form even if unrelated arguments are invalid.
// Dispatch validates the full input separately.
func (in executeInput) requestedSource() observability.ScriptSource {
	switch {
	case in.Script != nil && in.Code == nil:
		return observability.ScriptSaved
	case in.Code != nil && in.Script == nil:
		return observability.ScriptAdHoc
	default:
		return observability.ScriptUnknown
	}
}

func successfulRunResult(result runner.Result, hasLocalHandleReads bool) observability.ScriptRunResult {
	for _, call := range result.Calls {
		if hasLocalHandleReads && call.Name == readHandleFunction {
			continue
		}
		switch call.Outcome {
		case runner.OutcomeError, runner.OutcomeTimeout, runner.OutcomeInterrupted:
			return observability.ScriptRunOKWithCallError
		case runner.OutcomeOK, runner.OutcomeRefused:
			// Local refusals never reached the upstream.
			continue
		default:
			// An outcome this server does not know, such as one from a newer runner, is not clean.
			return observability.ScriptRunOKWithCallError
		}
	}
	if slices.ContainsFunc(result.OmittedCallErrorFunctions, func(name string) bool {
		return !hasLocalHandleReads || name != readHandleFunction
	}) {
		return observability.ScriptRunOKWithCallError
	}
	if result.OmittedCalls > 0 && !result.OmittedCallErrorsComplete {
		return observability.ScriptRunOKIncomplete
	}
	return observability.ScriptRunOK
}
