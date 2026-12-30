package server

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// maxHintRunes bounds the hint of an error, including any names it takes from the script.
const maxHintRunes = 240

const writeRetryAdvice = "Check which changes already took effect before repeating any call."

// repairFacts is what the hint chooser reads about one failed script. The chooser matches on the
// message texts to select fixed wording without including upstream error text.
type repairFacts struct {
	Language catalogue.Language
	// Type and Message are the script's error as the runner reported it.
	Type    string
	Message string
	// Function is the function the failure is attributed to, or empty.
	Function string
	// CallOutcome and CallError describe that function's failed call, and are empty when the error
	// did not come from a call. CallError is the text the script received.
	CallOutcome runner.CallOutcome
	CallError   string
	// Undefined is the name the script used that is not an available function, or empty.
	// Suggestions are the available functions close to it. SavedScript says that Undefined is the
	// name of a saved script this profile offers.
	Undefined   string
	Suggestions []string
	SavedScript bool
	// TextFrom is the function whose text result the failing line seems to have indexed as an
	// object. Unawaited is a function the failing line seems to call without await.
	TextFrom  string
	Unawaited string
	// Kind is how the failed call failed, and RetryAfterMS the wait the error carries. Both are
	// empty when the error did not come from an upstream call.
	Kind           guidance.Kind
	RetryAfterMS   int64
	WriteAttempted bool
	// Limits are the limits in force, with defaults applied.
	Limits runner.Limits
}

// waits reports whether the failure is one a pause cures and the error names how long: an
// upstream call that was unreachable or timed out, with a retry_after_ms.
func (f repairFacts) waits() bool {
	return f.RetryAfterMS > 0 && (f.Kind == guidance.KindUnavailable || f.Kind == guidance.KindTimeout)
}

// Fragments of the texts the runner and the dispatcher write, which the chooser matches. The
// server tests run each case through the real runners, so a change of wording there fails here.
const (
	callLimitText        = "function calls"
	upstreamTimeoutText  = "the upstream call timed out"
	positionalTypeScript = " takes one object argument"
	positionalPython     = "() takes keyword arguments only"
)

// Message fragments that identify a case. Matching is on lower-case text where it says so.
var (
	// badArgumentsMarkers appear, in lower case, in the text an upstream gives for arguments it
	// refuses. A tool's wording is its own, so this list is a best effort.
	badArgumentsMarkers = []string{
		"invalid argument", "invalid param", "invalid input", "validation", "missing required",
		"required property", "required field", "is required", "unexpected argument", "unexpected property",
		"unknown argument", "unknown parameter", "unknown field", "unrecognized",
	}
	// propertyOfNothing are the messages of reading a field of a value that is not an object.
	propertyOfNothing = []string{"Cannot read propert", "is not a function", "string indices must be integers", "'str' object has no attribute"}
	// promiseUse are the messages of using a Promise as though it were its result. Python names
	// the coroutine in its message, so it needs no list.
	promiseUse = []string{"Cannot read propert", "is not iterable", "is not a function"}
)

// chooseHint returns a short repair hint, or "" when no case is recognized, and the function
// it is about. That function is f.Function except for the two cases
// that read the script's text: a result used as an object and a call missing its await, where it
// is the function the guess names. Cases follow the order in docs/errors.md:
// the first match wins, and the specific cases come before the ones that match on a common message.
func chooseHint(f repairFacts) (hint, function string) {
	hint, function = hintFor(f)
	return cutRunes(hint, maxHintRunes), function
}

func hintFor(f repairFacts) (hint, function string) {
	py := f.Language == catalogue.Python
	switch {
	case f.Type == runner.ErrTypeTimeout:
		return fmt.Sprintf("The script ran past its %s limit; make fewer calls, narrow their arguments, or start independent calls together with %s.",
			f.Limits.WallTime, togetherCall(f.Language)), f.Function
	case f.waits():
		return waitHint(f), f.Function
	case f.CallOutcome == runner.OutcomeTimeout:
		return fmt.Sprintf("%s did not answer within %s; narrow its arguments or call it fewer times, and start independent calls together with %s.",
			f.Function, f.Limits.CallTimeout, togetherCall(f.Language)), f.Function
	case strings.Contains(f.CallError, upstreamTimeoutText):
		return fmt.Sprintf("%s did not answer in time; narrow its arguments or call it fewer times, and start independent calls together with %s.",
			f.Function, togetherCall(f.Language)), f.Function
	case f.CallOutcome == runner.OutcomeRefused && strings.Contains(f.CallError, callLimitText):
		return fmt.Sprintf("The script reached its limit of %d function calls; fetch more per call with the tool's own filters or limits, or split the work across execute calls.",
			f.Limits.MaxCalls), f.Function
	case f.SavedScript:
		return savedScriptHint(f.Undefined), f.Function
	case f.Undefined != "":
		return undefinedHint(f.Undefined, f.Suggestions), f.Function
	case f.Function != "" && isPositionalError(f.Message):
		if py {
			return fmt.Sprintf("%s takes keyword arguments only, as in %s(key=value); the stub lists the argument names.", f.Function, f.Function), f.Function
		}
		return fmt.Sprintf("%s takes one object, as in %s({ key: value }); the stub lists the keys.", f.Function, f.Function), f.Function
	case strings.Contains(f.CallError, catalogueRefreshedMarker):
		return fmt.Sprintf("The upstream no longer has the tool behind %s, and the catalogue was refreshed; call search or describe for the functions it has now.", f.Function), f.Function
	case f.CallOutcome == runner.OutcomeError && containsAnyFold(f.CallError, badArgumentsMarkers):
		return fmt.Sprintf("The upstream rejected the arguments of %s; match the names, types and required fields in its stub.", f.Function), f.Function
	case f.Type == runner.ErrTypeUnsupportedFeature:
		return "This Python sandbox does not have that feature; rewrite as the message says, using plain loops, lists and dicts.", f.Function
	case py && f.Type == "ModuleNotFoundError":
		return "This module is unavailable in the selected Python runner. Use a supported module or a function listed by search.", f.Function
	case f.TextFrom != "" && containsAny(f.Message, propertyOfNothing):
		return fmt.Sprintf("%s returned text, so reading fields from it fails; return the text as it is, or parse it first if it holds JSON.", f.TextFrom), f.TextFrom
	case py && strings.Contains(f.Message, "'coroutine'"):
		return awaitHint(f.Language, f.Unawaited), f.Unawaited
	case !py && f.Unawaited != "" && containsAny(f.Message, promiseUse):
		return awaitHint(f.Language, f.Unawaited), f.Unawaited
	}
	return "", f.Function
}

// waitHint says how to wait out an upstream that was unreachable or did not answer in time. The
// pause is either outside the script, by running it again later, or inside it, where the language
// can wait. A runner that cannot wait, or a wait the script's wall time could not hold with a call
// after it, gets only the first. After a write attempt, check what took effect before repeating.
func waitHint(f repairFacts) string {
	subject := "The upstream"
	if f.Function != "" {
		subject = cutRunes(f.Function, maxEchoedNameRunes)
	}
	cause := " could not be reached"
	if f.Kind == guidance.KindTimeout {
		cause = " did not answer in time"
	}
	if f.WriteAttempted {
		return fmt.Sprintf("%s%s. Wait %d ms. %s", subject, cause, f.RetryAfterMS, writeRetryAdvice)
	}
	hint := fmt.Sprintf("%s%s; wait %d ms, then run the script again", subject, cause, f.RetryAfterMS)
	if idiom := waitIdiom(f.Language, f.RetryAfterMS, f.Limits.WallTime); idiom != "" {
		hint += ", or catch the error and wait in the script (" + idiom + "), then call again"
	}
	hint += "."
	// A slow call may also need a smaller request, but the wait comes first and the hint stays short.
	if narrow := " If it keeps timing out, narrow its arguments."; f.Kind == guidance.KindTimeout && utf8.RuneCountInString(hint+narrow) <= maxHintRunes {
		hint += narrow
	}
	return hint
}

// waitIdiom is how a script of this language waits ms milliseconds, or "" when the wait would not
// fit: a script that waits has less of its wall time left for the call it repeats, so the idiom is
// offered only for a wait of at most half the wall time. All three runners wait: the Deno runner
// with a timer, Monty and the CPython guest with asyncio.sleep. Tests hold each one to it.
func waitIdiom(lang catalogue.Language, ms int64, wall time.Duration) string {
	if ms*2 > wall.Milliseconds() {
		return ""
	}
	if lang == catalogue.Python {
		return fmt.Sprintf("import asyncio; await asyncio.sleep(%g)", float64(ms)/1000)
	}
	return fmt.Sprintf("await new Promise(r => setTimeout(r, %d))", ms)
}

// unavailableHint is the hint for a script the server could not start.
func unavailableHint(ms int64) string {
	return fmt.Sprintf("The server could not start the script runner; wait %d ms, then run the script again.", ms)
}

// undefinedHint answers a name that is not an available function. A function the policy hides
// gets the same words as a name that does not exist, so that the answer says nothing about the
// functions the model cannot see.
func undefinedHint(name string, suggestions []string) string {
	name = cutRunes(name, maxEchoedNameRunes)
	if len(suggestions) > 0 {
		return fmt.Sprintf("%s is not defined or not available here; did you mean %s?", name, strings.Join(suggestions, ", "))
	}
	return fmt.Sprintf("%s is not defined or not available here; call search to find the function you need.", name)
}

// savedScriptHint answers a saved script called as a function. The caller has checked that this
// profile offers the script, so the sentence reveals nothing that search does not.
func savedScriptHint(name string) string {
	return fmt.Sprintf(`%s is a saved script, not a function. Run it in a separate execute tool call: {"script": %q, "arguments": {...}}, with no code.`, name, name)
}

// awaitHint says that a call needs await. function is empty when the failing line does not show which.
func awaitHint(lang catalogue.Language, function string) string {
	if lang == catalogue.Python {
		if function == "" {
			return "A function call returned a coroutine; put await before each call to a function."
		}
		return fmt.Sprintf("%s returns a coroutine; put await before the call, as in r = await %s(...).", function, function)
	}
	if function == "" {
		return "A function call returned a Promise; put await before each call to a function."
	}
	return fmt.Sprintf("%s returns a Promise; put await before the call, as in const r = await %s({ ... }).", function, function)
}

// togetherCall names the way a language starts several calls at once.
func togetherCall(lang catalogue.Language) string {
	if lang == catalogue.Python {
		return "asyncio.gather"
	}
	return "Promise.all"
}

// isPositionalError reports whether the message is the runner's refusal of a call that did not
// pass one object (TypeScript, JavaScript) or keyword arguments (Python).
func isPositionalError(message string) bool {
	return strings.Contains(message, positionalTypeScript) || strings.Contains(message, positionalPython)
}

func containsAny(s string, fragments []string) bool {
	for _, f := range fragments {
		if strings.Contains(s, f) {
			return true
		}
	}
	return false
}

func containsAnyFold(s string, fragments []string) bool {
	return containsAny(strings.ToLower(s), fragments)
}

// cutRunes cuts s to at most n runes, the marker "..." included.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-len("...")]) + "..."
}
