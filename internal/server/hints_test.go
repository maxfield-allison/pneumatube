package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

var testLimits = runner.Limits{WallTime: 10 * time.Second, CallTimeout: 5 * time.Second, MaxCalls: 50}

func TestExplainErrorAdoptsGuidanceWhenBestCallMatchesAgree(t *testing.T) {
	visible := catalogue.Build("fake", []upstream.Tool{{Name: "get_record"}, {Name: "list_records"}})
	long := runner.CallSummary{
		Name: "get_record", Seq: 1, Outcome: runner.OutcomeError, Error: "record unavailable in this collection",
		Info: guidance.Info{Kind: guidance.KindToolError, Retry: guidance.RetryNo},
	}
	short := runner.CallSummary{
		Name: "list_records", Seq: 2, Outcome: runner.OutcomeError, Error: "unavailable",
		Info: guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 700},
	}
	duplicate := short
	duplicate.Name, duplicate.Seq = long.Name, long.Seq
	repeated := short
	repeated.Seq++
	differentWait := repeated
	differentWait.RetryAfterMS = 1400
	differentOutcome := repeated
	differentOutcome.Outcome = runner.OutcomeTimeout
	differentText := repeated
	differentText.Error = "record unavailable in this collection"
	tests := []struct {
		name, message string
		calls         []runner.CallSummary
		wantFunction  string
		wantGuidance  guidance.Info
		wantStub      bool
	}{
		{"exact beats a later substring", long.Error, []runner.CallSummary{long, short}, "get_record",
			guidance.Info{Kind: guidance.KindToolError, Retry: guidance.RetryNo}, true},
		{"wrapped overlapping messages", "lookup failed: " + long.Error, []runner.CallSummary{long, short}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"duplicate exact messages", short.Error, []runner.CallSummary{duplicate, short}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"duplicate wrapped messages", "lookup failed: " + short.Error, []runner.CallSummary{duplicate, short}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"exact match resolves an earlier substring conflict", long.Error, []runner.CallSummary{duplicate, short, long}, "get_record",
			guidance.Info{Kind: guidance.KindToolError, Retry: guidance.RetryNo}, true},
		{"repeated exact message", short.Error, []runner.CallSummary{short, repeated}, "list_records",
			guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 700}, false},
		{"repeated wrapped message", "lookup failed: " + short.Error, []runner.CallSummary{short, repeated}, "list_records",
			guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 700}, false},
		{"repeated message with a different wait", short.Error, []runner.CallSummary{short, differentWait}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"repeated message with a different outcome", short.Error, []runner.CallSummary{short, differentOutcome}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"same function but different wrapped texts", "lookup failed: " + differentText.Error, []runner.CallSummary{short, differentText}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
		{"unique wrapped message", "lookup failed: backend unavailable", []runner.CallSummary{long, short}, "list_records",
			guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 700}, false},
		{"replaced message", "lookup failed", []runner.CallSummary{long, short}, "",
			guidance.Info{Retry: guidance.RetryNo}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := repairRun{language: catalogue.TypeScript, visible: visible, limits: testLimits, calls: tt.calls}

			got := explainError(&runner.ErrorInfo{Type: "Error", Message: tt.message}, run)

			gotGuidance := guidance.Info{Kind: got.Kind, Retry: got.Retry, RetryAfterMS: got.RetryAfterMS}
			if got.Function != tt.wantFunction || gotGuidance != tt.wantGuidance || (got.Stub != "") != tt.wantStub {
				t.Errorf("function=%q guidance=%+v has stub=%t, want %q %+v %t",
					got.Function, gotGuidance, got.Stub != "", tt.wantFunction, tt.wantGuidance, tt.wantStub)
			}
		})
	}
}

func TestFailedCallUsesTheLatestEquivalentMatch(t *testing.T) {
	first := runner.CallSummary{Name: "list_records", Seq: 1, Outcome: runner.OutcomeError, Error: "unavailable"}
	last := first
	last.Seq = 2

	got, ok := failedCall([]runner.CallSummary{first, last}, "lookup failed: unavailable")

	if !ok || got.Seq != last.Seq {
		t.Errorf("got sequence %d, matched %t, want sequence %d", got.Seq, ok, last.Seq)
	}
}

func TestChooseHintAnswersEachRecognisedCaseWithItsSentence(t *testing.T) {
	const textHint = "echo returned text, so reading fields from it fails; return the text as it is, or parse it first if it holds JSON."
	tests := []struct {
		name         string
		facts        repairFacts
		wantHint     string
		wantFunction string
	}{
		{
			name:     "wall timeout in typescript",
			facts:    repairFacts{Language: catalogue.TypeScript, Type: "timeout", Message: "the script ran longer than the 10s limit and was stopped"},
			wantHint: "The script ran past its 10s limit; make fewer calls, narrow their arguments, or start independent calls together with Promise.all.",
		},
		{
			name:     "wall timeout in python",
			facts:    repairFacts{Language: catalogue.Python, Type: "timeout"},
			wantHint: "The script ran past its 10s limit; make fewer calls, narrow their arguments, or start independent calls together with asyncio.gather.",
		},
		{
			name:         "a call that outlasted the call timeout",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "Error", Function: "slow_tool", CallOutcome: runner.OutcomeTimeout, CallError: "slow_tool timed out after 5s"},
			wantHint:     "slow_tool did not answer within 5s; narrow its arguments or call it fewer times, and start independent calls together with Promise.all.",
			wantFunction: "slow_tool",
		},
		{
			name:         "an upstream that timed out on its own clock",
			facts:        repairFacts{Language: catalogue.Python, Type: "RuntimeError", Function: "slow_tool", CallOutcome: runner.OutcomeError, CallError: "slow_tool: the upstream call timed out: no answer within 30s"},
			wantHint:     "slow_tool did not answer in time; narrow its arguments or call it fewer times, and start independent calls together with asyncio.gather.",
			wantFunction: "slow_tool",
		},
		{
			name:         "the call-count limit",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "Error", Function: "echo", CallOutcome: runner.OutcomeRefused, CallError: "this script has reached its limit of 50 function calls"},
			wantHint:     "The script reached its limit of 50 function calls; fetch more per call with the tool's own filters or limits, or split the work across execute calls.",
			wantFunction: "echo",
		},
		{
			name:     "an undefined name close to a function",
			facts:    repairFacts{Language: catalogue.TypeScript, Type: "ReferenceError", Undefined: "list_item", Suggestions: []string{"list_items", "list_users"}},
			wantHint: "list_item is not defined or not available here; did you mean list_items, list_users?",
		},
		{
			name:     "an undefined name close to nothing",
			facts:    repairFacts{Language: catalogue.Python, Type: "NameError", Undefined: "frobnicate"},
			wantHint: "frobnicate is not defined or not available here; call search to find the function you need.",
		},
		{
			name:     "an undefined name too long to repeat whole",
			facts:    repairFacts{Language: catalogue.TypeScript, Type: "ReferenceError", Undefined: strings.Repeat("x", 60)},
			wantHint: strings.Repeat("x", 37) + "... is not defined or not available here; call search to find the function you need.",
		},
		{
			name:         "positional arguments in typescript",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "TypeError", Message: "get_user takes one object argument", Function: "get_user"},
			wantHint:     "get_user takes one object, as in get_user({ key: value }); the stub lists the keys.",
			wantFunction: "get_user",
		},
		{
			name:         "positional arguments in python",
			facts:        repairFacts{Language: catalogue.Python, Type: "TypeError", Message: `get_user() takes keyword arguments only, for example get_user(status="open"); got 1 positional argument`, Function: "get_user"},
			wantHint:     "get_user takes keyword arguments only, as in get_user(key=value); the stub lists the argument names.",
			wantFunction: "get_user",
		},
		{
			name:         "arguments the upstream rejected, in its own words",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "Error", Function: "list_items", CallOutcome: runner.OutcomeError, CallError: "Validation failed: status must be one of open, closed"},
			wantHint:     "The upstream rejected the arguments of list_items; match the names, types and required fields in its stub.",
			wantFunction: "list_items",
		},
		{
			name:         "an upstream failure that is not about arguments",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "Error", Function: "list_items", CallOutcome: runner.OutcomeError, CallError: "backend exploded: code 42"},
			wantHint:     "",
			wantFunction: "list_items",
		},
		{
			name:     "a python feature the interpreter lacks",
			facts:    repairFacts{Language: catalogue.Python, Type: "unsupported_feature", Message: "the Python builtin open is not available in this sandbox"},
			wantHint: "This Python sandbox does not have that feature; rewrite as the message says, using plain loops, lists and dicts.",
		},
		{
			name:     "a python package that cannot be imported",
			facts:    repairFacts{Language: catalogue.Python, Type: "ModuleNotFoundError", Message: "No module named 'requests'"},
			wantHint: "This module is unavailable in the selected Python runner. Use a supported module or a function listed by search.",
		},
		{
			name:         "a text result read as an object in typescript",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "TypeError", Message: "Cannot read properties of undefined (reading '0')", TextFrom: "echo"},
			wantHint:     textHint,
			wantFunction: "echo",
		},
		{
			name:         "a text result read as an object in python",
			facts:        repairFacts{Language: catalogue.Python, Type: "TypeError", Message: "string indices must be integers, not 'str'", TextFrom: "echo"},
			wantHint:     textHint,
			wantFunction: "echo",
		},
		{
			name:     "a property read from something that is not text and not a promise",
			facts:    repairFacts{Language: catalogue.TypeScript, Type: "TypeError", Message: "Cannot read properties of undefined (reading '0')"},
			wantHint: "",
		},
		{
			name:         "a promise read as its result in typescript",
			facts:        repairFacts{Language: catalogue.TypeScript, Type: "TypeError", Message: "Cannot read properties of undefined (reading '0')", Unawaited: "list_items"},
			wantHint:     "list_items returns a Promise; put await before the call, as in const r = await list_items({ ... }).",
			wantFunction: "list_items",
		},
		{
			name:     "a promise whose call the line does not show",
			facts:    repairFacts{Language: catalogue.TypeScript, Type: "TypeError", Message: "x is not iterable", Unawaited: ""},
			wantHint: "",
		},
		{
			name:         "a coroutine used as its result in python",
			facts:        repairFacts{Language: catalogue.Python, Type: "TypeError", Message: "'coroutine' object is not subscriptable", Unawaited: "list_items"},
			wantHint:     "list_items returns a coroutine; put await before the call, as in r = await list_items(...).",
			wantFunction: "list_items",
		},
		{
			name:     "a coroutine whose call the line does not show",
			facts:    repairFacts{Language: catalogue.Python, Type: "TypeError", Message: "object of type 'coroutine' has no len()"},
			wantHint: "A function call returned a coroutine; put await before each call to a function.",
		},
		{
			name:     "a python error that merely says not iterable",
			facts:    repairFacts{Language: catalogue.Python, Type: "TypeError", Message: "'int' object is not iterable", Unawaited: "list_items"},
			wantHint: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.facts.Limits = testLimits

			hint, function := chooseHint(tt.facts)

			if hint != tt.wantHint || function != tt.wantFunction {
				t.Errorf("chooseHint = (%q, %q), want (%q, %q)", hint, function, tt.wantHint, tt.wantFunction)
			}
		})
	}
}

func TestChooseHintNeverExceedsItsCap(t *testing.T) {
	long := strings.Repeat("y", 128)
	f := repairFacts{Language: catalogue.TypeScript, Type: "ReferenceError", Undefined: "z", Suggestions: []string{long, long, long}, Limits: testLimits}

	hint, _ := chooseHint(f)

	if n := utf8.RuneCountInString(hint); n != maxHintRunes || !strings.HasSuffix(hint, "...") {
		t.Fatalf("hint has %d runes and ends %q, want %d runes ending in a cut marker", n, hint[len(hint)-6:], maxHintRunes)
	}
}

func TestErrorInfoNamesItsFieldsInJSONAndOmitsTheEmptyOnes(t *testing.T) {
	full := ErrorInfo{Type: "Error", Message: "m", Line: 2, Function: "f", Stub: "s", Source: "src", Hint: "h"}
	bare := ErrorInfo{Type: "Error", Message: "m"}

	fullJSON, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	bareJSON, err := json.Marshal(bare)
	if err != nil {
		t.Fatal(err)
	}

	if want := `{"type":"Error","message":"m","line":2,"function":"f","stub":"s","source":"src","hint":"h"}`; string(fullJSON) != want {
		t.Errorf("full error = %s, want %s", fullJSON, want)
	}
	if want := `{"type":"Error","message":"m"}`; string(bareJSON) != want {
		t.Errorf("bare error = %s, want %s", bareJSON, want)
	}
}

func TestCapStubKeepsAShortStubAndCutsALongOneAtALineWithAMarker(t *testing.T) {
	short := "declare function f(args: FArgs): Promise<unknown>;\n"
	line := strings.Repeat("a", 99) + "\n"
	long := strings.Repeat(line, 40) // 4000 bytes

	gotShort := capStub(short)
	gotLong := capStub(long)

	if gotShort != "declare function f(args: FArgs): Promise<unknown>;" {
		t.Errorf("short stub = %q, want it unchanged without its final newline", gotShort)
	}
	if len(gotLong) > maxStubBytes || !strings.HasSuffix(gotLong, "\n... [stub cut; call describe for the rest]") {
		t.Errorf("long stub has %d bytes and ends %q, want at most %d bytes ending in the marker", len(gotLong), gotLong[len(gotLong)-45:], maxStubBytes)
	}
	if body := strings.TrimSuffix(gotLong, stubCutMarker); !strings.HasSuffix(body, strings.Repeat("a", 99)) {
		t.Errorf("long stub body ends %q, want a whole line", body[len(body)-10:])
	}
}

func TestExplainErrorCapsMessageSourceAndStub(t *testing.T) {
	var props strings.Builder
	props.WriteString(`{"type":"object","properties":{`)
	for i := range 80 {
		if i > 0 {
			props.WriteString(",")
		}
		props.WriteString(`"field_number_` + strings.Repeat("x", 30) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":{"type":"string","description":"` + strings.Repeat("d", 100) + `"}`)
	}
	props.WriteString("}}")
	var schema any
	if err := json.Unmarshal([]byte(props.String()), &schema); err != nil {
		t.Fatal(err)
	}
	visible := catalogue.Build("fake", []upstream.Tool{{Name: "wide_tool", Description: "A tool with many arguments.", InputSchema: schema}})
	code := "const a = 1;\nawait wide_tool({" + strings.Repeat("k", 400) + ": 1});"
	rejected := "invalid arguments: " + strings.Repeat("m", 6000)
	res := &runner.ErrorInfo{Type: "Error", Message: rejected, Line: 2}
	run := repairRun{language: catalogue.TypeScript, code: code, visible: visible, limits: testLimits,
		calls: []runner.CallSummary{{Name: "wide_tool", Seq: 1, Outcome: runner.OutcomeError, Error: rejected}}}

	got := explainError(res, run)

	if len(got.Message) > maxErrorMessageBytes+len("...[cut]") || !strings.HasSuffix(got.Message, "...[cut]") {
		t.Errorf("message has %d bytes, want at most %d plus the cut marker", len(got.Message), maxErrorMessageBytes)
	}
	if utf8.RuneCountInString(got.Source) != maxSourceRunes || !strings.HasSuffix(got.Source, "...") {
		t.Errorf("source has %d runes, want %d ending in a cut marker", utf8.RuneCountInString(got.Source), maxSourceRunes)
	}
	if got.Function != "wide_tool" || len(got.Stub) > maxStubBytes || !strings.HasSuffix(got.Stub, stubCutMarker) {
		t.Errorf("function = %q, stub = %d bytes, want wide_tool with a stub cut to %d bytes", got.Function, len(got.Stub), maxStubBytes)
	}
	if got.Hint != "The upstream rejected the arguments of wide_tool; match the names, types and required fields in its stub." {
		t.Errorf("hint = %q, want the rejected-arguments hint", got.Hint)
	}
}

func TestExplainErrorKeepsOneCutMarkerAtTheServerByteLimit(t *testing.T) {
	for _, tt := range []struct {
		name, message, want string
	}{
		{"marker crosses the server limit", strings.Repeat("x", 4093) + "...[cut]", strings.Repeat("x", 4093) + "...[cut]"},
		{"runner text still exceeds the server limit", strings.Repeat("é", 2049) + "...[cut]", strings.Repeat("é", 2048) + "...[cut]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := explainError(&runner.ErrorInfo{Type: "Error", Message: tt.message}, repairRun{visible: &catalogue.Catalogue{}})

			if got.Message != tt.want {
				t.Errorf("message has %d bytes ending in %q, want %d bytes ending in %q",
					len(got.Message), got.Message[max(0, len(got.Message)-16):], len(tt.want), tt.want[len(tt.want)-16:])
			}
		})
	}
}

func TestErrorIsNotAttributedToAFunctionWhenCallsWereLeftOut(t *testing.T) {
	// The script caught this failure of get_record. A later call to another function, past the
	// end of the summary, failed with the same text and was not caught.
	visible := catalogue.Build("fake", []upstream.Tool{{Name: "get_record"}, {Name: "list_records"}})
	res := runner.Result{
		Error: &runner.ErrorInfo{Type: "Error", Message: "unavailable"},
		Calls: []runner.CallSummary{{
			Name: "get_record", Seq: 1, Outcome: runner.OutcomeError, Error: "unavailable",
			Info: guidance.Info{Kind: guidance.KindToolError, Retry: guidance.RetryNo},
		}},
		OmittedCalls: 1,
	}

	reply, _ := buildReply(res, newCallTracker(false, nil), repairRun{language: catalogue.TypeScript, visible: visible, limits: testLimits})

	if got := reply.Error; got.Function != "" || got.Stub != "" || got.Kind != "" {
		t.Errorf("function = %q, kind = %q, stub = %q, want no attribution", got.Function, got.Kind, got.Stub)
	}
}
