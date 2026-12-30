package server

import (
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/value"
)

// maxLoggedCalls bounds the per-call sizes a script's log line carries. A script that made more
// calls logs the count and no sizes, so a line stays small whatever limits.max_calls says.
const maxLoggedCalls = 200

// scriptFigures is what a finished script adds to the usage and value accounting, as sizes and
// closed-set words. It holds nothing the script wrote or received.
type scriptFigures struct {
	value value.Script
	// calls holds, for the calls that reached the broker in the order they started, the size of the
	// result each returned (0 for a call that failed) and the round it belongs to.
	calls []value.Call
	// warnings are the kinds of warning the reply carries.
	warnings []string
	// errorKind says why the script failed, from observability's closed set; empty for a success.
	errorKind string
	// omitted counts calls the reply's call list left out, which have no size in calls.
	omitted int
}

// logAttrs are the figures as the script's log line carries them: sizes, rounds and closed-set
// words. The offline savings report recomputes the value accounting from them. A script that made
// more than maxLoggedCalls calls logs call_bytes_cut in place of the per-call sizes and rounds.
func (f scriptFigures) logAttrs(codeBytes int) []any {
	attrs := []any{"code_bytes", codeBytes, "upstream_value_bytes", f.value.UpstreamBytes}
	if f.value.SerialFallback {
		// A result from a service that does not report rounds: log none, so a reader sees the same
		// fallback.
		attrs = append(attrs, "rounds", 0)
	} else {
		attrs = append(attrs, "rounds", f.value.Rounds)
	}
	if len(f.calls) > maxLoggedCalls {
		attrs = append(attrs, "call_bytes_cut", true)
	} else {
		sizes, rounds := make([]int, len(f.calls)), make([]int, len(f.calls))
		for i, c := range f.calls {
			sizes[i], rounds[i] = c.Bytes, c.Round
		}
		attrs = append(attrs, "call_bytes", sizes, "call_rounds", rounds)
	}
	if f.omitted > 0 {
		attrs = append(attrs, "calls_omitted", f.omitted)
	}
	if len(f.warnings) > 0 {
		attrs = append(attrs, "warnings", f.warnings)
	}
	if f.errorKind != "" {
		attrs = append(attrs, "error_kind", f.errorKind)
	}
	return attrs
}

// accountScript measures what the script's calls and result add up to. A call the sandbox refused
// never reached an upstream, and a read of a stored result is local, so neither counts as a call
// a model would have made, and a round that held only such calls is not a round it would have
// needed. The rounds that remain are numbered from 1 again.
func accountScript(res runner.Result, returnedBytes int) (value.Script, []value.Call) {
	counts := func(c runner.CallSummary) bool {
		return c.Outcome != runner.OutcomeRefused && c.Name != readHandleFunction
	}
	rounds := res.Rounds
	var later []int // later[r] is how many rounds before r held no counted call
	if rounds > 0 {
		deepest := 0
		for _, c := range res.Calls {
			deepest = max(deepest, c.Round)
		}
		held := make([]bool, deepest+2)
		for _, c := range res.Calls {
			if counts(c) && c.Round > 0 {
				held[c.Round] = true
			}
		}
		later = make([]int, deepest+2)
		empty := 0
		for r := 1; r <= deepest; r++ {
			later[r] = empty
			if !held[r] {
				empty++
			}
		}
		rounds -= empty
	}
	calls := make([]value.Call, 0, len(res.Calls))
	for _, c := range res.Calls {
		if !counts(c) {
			continue
		}
		call := value.Call{}
		if c.Outcome == runner.OutcomeOK {
			call.Bytes = c.Bytes
		}
		if c.Round > 0 && c.Round < len(later) {
			call.Round = c.Round - later[c.Round]
		}
		calls = append(calls, call)
	}
	return value.Account(calls, res.OmittedCalls, rounds, returnedBytes), calls
}

// warningKinds names the warnings a reply carries, from the checks that produced them.
func warningKinds(placeholders int, noReturn bool, otherWarnings int) []string {
	var kinds []string
	if noReturn {
		kinds = append(kinds, observability.WarningNoReturn)
	}
	if placeholders > 0 {
		kinds = append(kinds, observability.WarningPlaceholder)
	}
	for range otherWarnings {
		kinds = append(kinds, observability.WarningOther)
	}
	return kinds
}

// recordScript adds a script that ran to the usage and value metrics.
func (p *profile) recordScript(run scriptRun, f scriptFigures, ok bool) {
	observer := p.srv.opts.Observer
	if observer == nil {
		return
	}
	observer.RecordScript(observability.ScriptRecord{
		OK: ok, ErrorKind: f.errorKind, Warnings: f.warnings, CodeBytes: run.written, Ran: true, Value: f.value,
	})
}

// countFunctionCall counts one call by function and outcome. Only a name of the current catalogue
// is a label; a name that is not in it counts as "other", and a read of a stored result, which is
// a local operation and no function of the upstream, is not counted.
func (p *profile) countFunctionCall(name, outcome string) {
	if name == readHandleFunction {
		return
	}
	if _, ok := p.view.Load().visible.Lookup(name); !ok {
		name = ""
	}
	p.srv.opts.Observer.CountFunctionCall(name, outcome)
}

// recordRefusal adds a script that never ran: the model wrote it and it failed, and that is all
// that can be said of it.
func (p *profile) recordRefusal(run scriptRun, errType string) {
	if observer := p.srv.opts.Observer; observer != nil {
		observer.RecordScript(observability.ScriptRecord{ErrorKind: classifyType(errType), CodeBytes: run.written})
	}
}

// classifyType maps an error type to the closed set of failure kinds. Types the server and the
// runner declare map by what they mean; a type that is the name of an error the script threw maps
// only when it is a well-known one, and otherwise to runtime, so a script's own text never becomes
// a label.
func classifyType(errType string) string {
	switch errType {
	case runner.ErrTypeTimeout:
		return observability.ErrorTimeout
	case runner.ErrTypeCanceled:
		return observability.ErrorCanceled
	case runner.ErrTypeCodeTooLarge, runner.ErrTypeLimitExceeded:
		return observability.ErrorLimit
	case runner.ErrTypeInvalidCode, "SyntaxError", "IndentationError", "TabError":
		return observability.ErrorSyntax
	case runner.ErrTypeUnsupportedFeature:
		return observability.ErrorUnsupported
	case runner.ErrTypeInvalidResult, errTypeScriptResult:
		return observability.ErrorRuntime
	case runner.ErrTypeRunnerDied, ErrTypeUnavailable, errTypeHandleStorage:
		return observability.ErrorServer
	case ErrTypeBusy, ErrTypeShuttingDown, errTypeScriptHidden, errTypeHandleUnavailable:
		return observability.ErrorRefused
	case ErrTypeUnsupportedLanguage, errTypeInvalidExecute, errTypeScriptArgs:
		return observability.ErrorArguments
	case "ReferenceError", "NameError":
		return observability.ErrorReference
	case "TypeError", "AttributeError":
		return observability.ErrorType
	case "":
		return observability.ErrorOther
	}
	if guidance.KnownType(errType) {
		return observability.ErrorOther
	}
	return observability.ErrorRuntime
}

// classifyFailure is classifyType with what the repair step learned about the failing call. A type
// the server or the runner declares keeps its kind. For an error the script threw, the cause the
// call or the message shows wins over the error's name: a tool error that says its arguments were
// wrong is an arguments failure, whatever the script called the exception.
func classifyFailure(f repairFacts) string {
	if guidance.KnownType(f.Type) {
		return classifyType(f.Type)
	}
	switch {
	case f.Undefined != "", strings.Contains(f.CallError, catalogueRefreshedMarker):
		return observability.ErrorReference
	case f.Function != "" && isPositionalError(f.Message):
		return observability.ErrorArguments
	case f.CallOutcome == runner.OutcomeTimeout, strings.Contains(f.CallError, upstreamTimeoutText):
		return observability.ErrorTimeout
	case f.CallOutcome == runner.OutcomeRefused && strings.Contains(f.CallError, callLimitText):
		return observability.ErrorLimit
	case f.CallOutcome == runner.OutcomeError && containsAnyFold(f.CallError, badArgumentsMarkers):
		return observability.ErrorArguments
	}
	switch f.Kind {
	case guidance.KindRejected:
		return observability.ErrorArguments
	case guidance.KindTimeout:
		return observability.ErrorTimeout
	case guidance.KindTooLarge:
		return observability.ErrorLimit
	case guidance.KindUnavailable, guidance.KindUnauthorized, guidance.KindToolError:
		return observability.ErrorUpstream
	case guidance.KindRefused:
		// A refusal at the sandbox says nothing more than the error's own name does.
	}
	return classifyType(f.Type)
}

// errorKind returns why a failed reply failed. An error built without the repair step falls back
// to its type.
func errorKind(e *ErrorInfo) string {
	if e == nil {
		return ""
	}
	if e.class != "" {
		return e.class
	}
	return classifyType(e.Type)
}

// toolListBytes measures the profile's full tool list: its own tools
// and the extra tools, whose sizes include one separator per tool.
func (p *profile) toolListBytes(v *view, extraBytes int) int {
	var tools []*mcp.Tool
	if !p.cfg.HideCoreTools {
		tools = []*mcp.Tool{p.profileSearchTool(v), describeTool(p.cfg.DefaultLanguage, p.srv.opts.Languages, stubsOrFull(p.cfg.Stubs)), p.profileExecuteTool(v)}
	}
	if p.srv.opts.StatusTool {
		tools = append(tools, statusTool())
	}
	if len(tools) == 0 {
		if extraBytes > 0 {
			return len("[]") + extraBytes - 1
		}
		return len("[]")
	}
	listed, err := json.Marshal(tools)
	if err != nil {
		return 0 // the definitions are Go values this package builds; they always encode
	}
	return len(listed) + extraBytes
}

// directEquivalent is how an upstream tool would be listed to a model that was offered it
// directly: its name, description and input schema.
type directEquivalent struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// upstreamDirectBytes measures the tool list the visible upstream tools would take if each were
// offered to the model directly, in the same form the Pneumatube list is measured in.
func upstreamDirectBytes(visible *catalogue.Catalogue) int {
	listed := make([]directEquivalent, 0, visible.Len())
	for _, fn := range visible.Functions() {
		listed = append(listed, directEquivalent{Name: fn.Tool, Description: fn.Description, InputSchema: fn.InputSchema})
	}
	encoded, err := json.Marshal(listed)
	if err != nil {
		return 0 // an upstream schema that is not valid JSON cannot be measured; the gauge says 0
	}
	return len(encoded)
}

// recordToolListBytes publishes the size of both tool lists after the view changed.
func (p *profile) recordToolListBytes(v *view, directBytes int) {
	observer := p.srv.opts.Observer
	if observer == nil {
		return
	}
	observer.SetToolListBytes(p.cfg.Name, observability.SurfacePneumatube, p.toolListBytes(v, directBytes))
	observer.SetToolListBytes(p.cfg.Name, observability.SurfaceUpstreamDirect, upstreamDirectBytes(v.visible))
}
