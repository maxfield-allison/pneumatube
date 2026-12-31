package server

import (
	"regexp"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

// Caps on what an error reply carries beyond the runner's own fields, so a repair note stays
// small whatever the script and the upstream sent.
const (
	// maxErrorMessageBytes bounds the final message text before its cut marker.
	maxErrorMessageBytes = 4096
	// maxSourceRunes bounds the failing line, the "..." that marks a cut included.
	maxSourceRunes = 200
	// maxStubBytes bounds the stub of the failing function, the cut marker included.
	maxStubBytes = 2000
	// maxEchoedNameRunes bounds a name from the script that a hint repeats.
	maxEchoedNameRunes = 40
)

// stubCutMarker ends a stub that was cut to fit maxStubBytes.
const stubCutMarker = "\n... [stub cut; call describe for the rest]"

// repairRun is what the error needs to know about the run that failed.
type repairRun struct {
	language catalogue.Language
	code     string
	visible  *catalogue.Catalogue
	// scripts are the saved scripts this profile offers, by name.
	scripts map[string]scriptlibrary.Available
	// limits are the script limits with defaults applied.
	limits runner.Limits
	calls  []runner.CallSummary
	// omittedCalls is how many calls the runner left out of calls.
	omittedCalls int
	// textResults holds the functions with a call that returned a JSON string.
	textResults    map[string]bool
	writeAttempted bool
}

// explainError builds the error of a reply: the runner's type, message and line, then the
// function it came through with its stub, the failing line of the script, and a hint.
func explainError(e *runner.ErrorInfo, run repairRun) *ErrorInfo {
	out := &ErrorInfo{Type: e.Type, Message: capErrorMessage(e.Message), Line: e.Line, Retry: guidance.ForType(e.Type)}
	facts := repairFacts{Language: run.language, Type: e.Type, Message: e.Message, Limits: run.limits, WriteAttempted: run.writeAttempted}

	localRefusal := false
	// A call left out of the summary may be the one that failed with this text, so a match among
	// the listed calls does not show which function the error came from.
	if call, ok := failedCall(run.calls, e.Message); ok && run.omittedCalls == 0 {
		localRefusal = call.Seq > 0 && call.Outcome == runner.OutcomeRefused
		facts.Function, facts.CallOutcome, facts.CallError = call.Name, call.Outcome, call.Error
		adoptCallGuidance(out, call)
		facts.Kind, facts.RetryAfterMS = out.Kind, out.RetryAfterMS
		if fn, ok := run.visible.Lookup(call.Name); ok {
			out.upstream = fn.Upstream
		}
	} else if name := positionalFunction(e.Message); name != "" {
		facts.Function = name
	}
	if runner.ValidateFunctionName(facts.Function) != nil {
		facts.Function = "" // a refused call's name is quoted when it is not a plain identifier
	}
	if name := undefinedName(e, facts.CallError); name != "" {
		facts.Undefined, facts.Suggestions = name, run.visible.Suggest(name)
		_, facts.SavedScript = run.scripts[name]
	}

	source := sourceLine(run.code, e.Line)
	if source != "" {
		facts.TextFrom, facts.Unawaited = readLine(run, e.Line)
	}
	out.Hint, out.Function = chooseHint(facts)
	if run.writeAttempted && out.Retry == guidance.RetryLater && (!facts.waits() || facts.Type == runner.ErrTypeTimeout) {
		out.Hint = cutRunes(strings.TrimSpace(writeRetryAdvice+" "+out.Hint), maxHintRunes)
	}
	out.class = classifyFailure(facts)
	if outsideScript(out.Type, out.Kind) {
		// A different script cannot mend an upstream that is down, a refused credential or a busy
		// server, so the stub and the failing line would only cost the model tokens.
		return out
	}
	if source != "" {
		out.Source = cutRunes(source, maxSourceRunes)
	}
	if fn, ok := run.visible.Lookup(out.Function); ok && !localRefusal {
		out.Stub = capStub(fn.Stub(run.language))
	}
	return out
}

func capErrorMessage(message string) string {
	// Deno and Monty measure messages in units other than bytes. Clip the text prefix
	// separately to keep a single intact marker at the end.
	prefix := strings.TrimSuffix(message, "...[cut]")
	if len(prefix) <= maxErrorMessageBytes {
		return message
	}
	return truncate(prefix, maxErrorMessageBytes)
}

// adoptCallGuidance copies the answer of the call that caused the failure into the error: whether
// a retry can help and for how long to wait, and the kind when an upstream call, not the sandbox,
// refused. A call with no guidance leaves the error's own answer, which comes from its type.
func adoptCallGuidance(out *ErrorInfo, call runner.CallSummary) {
	if call.Retry != "" {
		out.Retry, out.RetryAfterMS = call.Retry, call.RetryAfterMS
	}
	if call.Kind != "" && call.Kind != guidance.KindRefused {
		out.Kind = call.Kind
	}
}

// failedCall prefers exact matches over contained error text. Among the strongest matches it
// takes the latest call only if every match would produce the same repair advice.
func failedCall(calls []runner.CallSummary, message string) (runner.CallSummary, bool) {
	var best runner.CallSummary
	var exact, conflict bool
	for _, call := range calls {
		if call.Error == "" || !strings.Contains(message, call.Error) {
			continue
		}
		isExact := call.Error == message
		switch {
		case best.Error == "" || isExact && !exact:
			best, exact, conflict = call, isExact, false
		case isExact == exact:
			conflict = conflict || !sameCallRepair(best, call)
			best = call
		}
	}
	if best.Error == "" || conflict {
		return runner.CallSummary{}, false
	}
	return best, true
}

func sameCallRepair(a, b runner.CallSummary) bool {
	// A numbered refusal suppresses the stub, so sequence presence also matters for refusals.
	return a.Name == b.Name && a.Error == b.Error && a.Info == b.Info && a.Outcome == b.Outcome &&
		(a.Outcome != runner.OutcomeRefused || (a.Seq > 0) == (b.Seq > 0))
}

var (
	// positionalError matches the runners' refusals of a call made with the wrong kind of arguments.
	positionalError = regexp.MustCompile(`^([a-z_][a-z0-9_]*)(?:\(\))? takes (?:one object argument|keyword arguments only)`)
	// referenceError and nameError match a name no function or variable has.
	referenceError = regexp.MustCompile(`^([\w$]+) is not defined$`)
	nameError      = regexp.MustCompile(`^name '(\w+)' is not defined$`)
	// notAvailable matches the supervisor's refusal of a call to a function the script may not use.
	notAvailable = regexp.MustCompile(`^function (\S+) is not available to this script$`)
)

// positionalFunction returns the function a positional-arguments error names, or "".
func positionalFunction(message string) string {
	if m := positionalError.FindStringSubmatch(message); m != nil {
		return m[1]
	}
	return ""
}

// undefinedName returns the name a script used that is neither a function it may call nor a
// variable of its own. A function that exists upstream and is hidden by policy is not defined
// in the script either, so the two cases arrive here alike, and nothing here can tell them apart.
func undefinedName(e *runner.ErrorInfo, callError string) string {
	if m := notAvailable.FindStringSubmatch(callError); m != nil {
		return m[1]
	}
	switch e.Type {
	case "ReferenceError":
		if m := referenceError.FindStringSubmatch(e.Message); m != nil {
			return m[1]
		}
	case "NameError":
		if m := nameError.FindStringSubmatch(e.Message); m != nil {
			return m[1]
		}
	}
	return ""
}

// sourceLine returns the 1-based line of code, trimmed, or "" when line is unknown or out of range.
func sourceLine(code string, line int) string {
	if line < 1 {
		return ""
	}
	lines := strings.Split(code, "\n")
	if line > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line-1])
}

// capStub cuts a stub to maxStubBytes, at a line end when there is one in the last half, and
// says so.
func capStub(stub string) string {
	stub = strings.TrimRight(stub, "\n")
	if len(stub) <= maxStubBytes {
		return stub
	}
	room := maxStubBytes - len(stubCutMarker)
	for room > 0 && !isRuneStart(stub[room]) {
		room--
	}
	cut := stub[:room]
	if i := strings.LastIndexByte(cut, '\n'); i > room/2 {
		cut = cut[:i]
	}
	return cut + stubCutMarker
}

var (
	// assignment matches "name = call(" and "name = await call(" with an optional type annotation.
	assignment = regexp.MustCompile(`([A-Za-z_]\w*)\s*(?::[^=]*)?=\s*(await\s+)?([a-z_][a-z0-9_]*)\s*\(`)
	callSite   = regexp.MustCompile(`([a-z_][a-z0-9_]*)\s*\(`)
	identifier = regexp.MustCompile(`[A-Za-z_]\w*`)
)

// origin is the function a variable was assigned from, and whether the call was awaited.
type origin struct {
	function string
	awaited  bool
}

// readLine looks at the failing line of the script, and at the assignments before it, for the
// two mistakes a message alone cannot show. textFrom is a function whose result was text and
// that the line reads as if it were an object; unawaited is a function the line uses without
// await. Both are guesses from the script's text, and are empty when the text shows nothing.
func readLine(run repairRun, line int) (textFrom, unawaited string) {
	lines := strings.Split(run.code, "\n")
	if line < 1 || line > len(lines) {
		return "", ""
	}
	origins := map[string]origin{}
	for _, text := range lines[:line] {
		for _, m := range assignment.FindAllStringSubmatch(text, -1) {
			if _, ok := run.visible.Lookup(m[3]); ok {
				origins[m[1]] = origin{function: m[3], awaited: m[2] != ""}
			}
		}
	}
	failing := lines[line-1]
	for _, o := range usedOrigins(failing, origins, run.visible) {
		switch {
		case !o.awaited && unawaited == "":
			unawaited = o.function
		case o.awaited && textFrom == "" && run.textResults[o.function]:
			textFrom = o.function
		}
	}
	return textFrom, unawaited
}

// usedOrigins lists, in order of appearance and without repeats, the functions whose result the
// line uses: through a variable assigned from a call, or by calling the function on the line.
func usedOrigins(line string, origins map[string]origin, visible *catalogue.Catalogue) []origin {
	type hit struct {
		at int
		o  origin
	}
	var hits []hit
	for _, loc := range identifier.FindAllStringIndex(line, -1) {
		if o, ok := origins[line[loc[0]:loc[1]]]; ok {
			hits = append(hits, hit{loc[0], o})
		}
	}
	for _, m := range callSite.FindAllStringSubmatchIndex(line, -1) {
		name := line[m[2]:m[3]]
		if _, ok := visible.Lookup(name); ok {
			hits = append(hits, hit{m[0], origin{function: name, awaited: isAwaited(line[:m[0]])}})
		}
	}
	for i := 1; i < len(hits); i++ { // insertion sort by position: a line has a handful of hits
		for j := i; j > 0 && hits[j].at < hits[j-1].at; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	var out []origin
	seen := map[origin]bool{}
	for _, h := range hits {
		if !seen[h.o] {
			seen[h.o] = true
			out = append(out, h.o)
		}
	}
	return out
}

// isAwaited reports whether a call that follows before on its line is awaited, or is held in a
// construct that awaits it later (Promise.all, asyncio.gather, a callback). The check is
// deliberately generous: a wrong "awaited" costs a missing hint, a wrong "not awaited" costs a
// misleading one.
func isAwaited(before string) bool {
	trimmed := strings.TrimRight(before, " \t(")
	if strings.HasSuffix(trimmed, "await") {
		return true
	}
	for _, deferred := range []string{"=>", "Promise.", "gather(", "lambda", "async "} {
		if strings.Contains(before, deferred) {
			return true
		}
	}
	return false
}
