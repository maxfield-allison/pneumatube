package server_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	hintSearch            = " is not defined or not available here; call search to find the function you need."
	hintRejectedListItems = "The upstream rejected the arguments of list_items; match the names, types and required fields in its stub."
)

func TestUndefinedNameCloseToAVisibleFunctionSaysDidYouMean(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, "return await list_item({status: 'open'});")

	if got.OK || got.Error == nil {
		t.Fatalf("ok=%v error=%+v, want a failure", got.OK, got.Error)
	}
	e := got.Error
	if e.Type != "ReferenceError" || e.Line != 1 || e.Source != "return await list_item({status: 'open'});" ||
		e.Hint != "list_item is not defined or not available here; did you mean list_items?" || e.Function != "" || e.Stub != "" {
		t.Fatalf("error = %+v, want a ReferenceError on line 1 with the near-name hint and no function", e)
	}
}

func TestPythonUndefinedNameCloseToAVisibleFunctionSaysDidYouMean(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	got := execute(t, session, "a = 1\nawait list_item(status='open')")

	e := got.Error
	if got.OK || e == nil || e.Type != "NameError" || e.Line != 2 || e.Source != "await list_item(status='open')" ||
		e.Hint != "list_item is not defined or not available here; did you mean list_items?" {
		t.Fatalf("ok=%v error=%+v, want a NameError on line 2 with the near-name hint", got.OK, e)
	}
}

// A function the policy hides must be indistinguishable from one that does not exist, in the
// script's own failure and in a forged call, and nothing about it may appear in the reply.
func TestHiddenFunctionGetsTheWordsOfAFunctionThatDoesNotExist(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")
	forged := `
const answered = new Promise((resolve) => self.addEventListener("message", (e) => { if (e.data.id === 99) resolve(e.data); }));
self.postMessage({ t: "call", id: 99, name: "NAME", args: "{}" });
const refusal = await answered;
throw new Error(refusal.error);`
	tests := []struct{ name, code string }{
		{"called directly", "return await NAME({title: 'x'});"},
		{"called by a forged frame", forged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hidden := call(t, session, "execute", map[string]any{"code": strings.ReplaceAll(tt.code, "NAME", "create_item")})
			missing := call(t, session, "execute", map[string]any{"code": strings.ReplaceAll(tt.code, "NAME", "frobnicate_widget")})

			// The start times can fall in different seconds; they say nothing about the function.
			hiddenText, missingText := withoutReadAt(text(t, hidden)), withoutReadAt(text(t, missing))

			if !strings.Contains(hiddenText, `"hint":"create_item`+hintSearch+`"`) {
				t.Errorf("reply = %s, want the plain not-available hint", hiddenText)
			}
			if strings.ReplaceAll(hiddenText, "create_item", "NAME") != strings.ReplaceAll(missingText, "frobnicate_widget", "NAME") {
				t.Errorf("hidden reply = %s\nmissing reply = %s\nwant them equal apart from the name", hiddenText, missingText)
			}
			for _, leak := range []string{"Create an item", "CreateItemArgs", "Changes data", "hidden", "policy", "denied", "exists"} {
				if strings.Contains(hiddenText, leak) {
					t.Errorf("reply = %s, want nothing about the hidden function (found %q)", hiddenText, leak)
				}
			}
		})
	}
}

func TestUpstreamRejectingArgumentsPointsAtTheStub(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, "const a = 1;\nreturn await list_items({status: 5});")

	e := got.Error
	if got.OK || e == nil || e.Function != "list_items" || e.Line != 2 || e.Source != "return await list_items({status: 5});" || e.Hint != hintRejectedListItems {
		t.Fatalf("ok=%v error=%+v, want list_items named on line 2 with the rejected-arguments hint", got.OK, e)
	}
	if !strings.Contains(e.Message, "invalid arguments") || !strings.Contains(e.Stub, "declare function list_items(args: ListItemsArgs): Promise<ListItemsResult>;") {
		t.Fatalf("message = %q, stub = %q, want the upstream's message and the full TypeScript stub", e.Message, e.Stub)
	}
}

func TestPythonUpstreamRejectingArgumentsPointsAtThePythonStub(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	got := execute(t, session, "await list_items(status=5)")

	e := got.Error
	if got.OK || e == nil || e.Function != "list_items" || e.Hint != hintRejectedListItems || !strings.Contains(e.Stub, "async def list_items(") {
		t.Fatalf("ok=%v error=%+v, want list_items named with the hint and its Python stub", got.OK, e)
	}
}

func TestIndexingATextResultAsAnObjectSaysTheCallReturnedText(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	got := execute(t, session, "const a = 1;\nconst r = await echo({text: 'hi'});\nreturn r.items[0];")

	e := got.Error
	if got.OK || e == nil || e.Type != "TypeError" || e.Line != 3 || e.Function != "echo" || !strings.Contains(e.Stub, "declare function echo(") ||
		e.Hint != "echo returned text, so reading fields from it fails; return the text as it is, or parse it first if it holds JSON." {
		t.Fatalf("ok=%v error=%+v, want echo named with the returned-text hint", got.OK, e)
	}
}

func TestPythonIndexingATextResultAsAnObjectSaysTheCallReturnedText(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	got := execute(t, session, "r = await echo(text='hi')\nr['items']")

	e := got.Error
	if got.OK || e == nil || e.Line != 2 || e.Function != "echo" ||
		e.Hint != "echo returned text, so reading fields from it fails; return the text as it is, or parse it first if it holds JSON." {
		t.Fatalf("ok=%v error=%+v, want echo named with the returned-text hint", got.OK, e)
	}
}

func TestTimeoutNamesTheWallLimitAndTheSlowCall(t *testing.T) {
	tests := []struct {
		name         string
		limits       runner.Limits
		wantType     string
		wantFunction string
		wantHint     string
	}{
		{
			"the wall limit", runner.Limits{WallTime: time.Second}, "timeout", "",
			"The script ran past its 1s limit; make fewer calls, narrow their arguments, or start independent calls together with Promise.all.",
		},
		{
			"the call limit", runner.Limits{CallTimeout: 300 * time.Millisecond}, "Error", "slow_tool",
			"slow_tool did not answer within 300ms; narrow its arguments or call it fewer times, and start independent calls together with Promise.all.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := start(t, setup{withDeno: true, limits: tt.limits})
			session := h.connect(t, "")

			got := execute(t, session, "return await slow_tool({ms: 20000});")

			e := got.Error
			if got.OK || e == nil || e.Type != tt.wantType || e.Function != tt.wantFunction || e.Hint != tt.wantHint {
				t.Fatalf("ok=%v error=%+v, want %s with function %q and hint %q", got.OK, e, tt.wantType, tt.wantFunction, tt.wantHint)
			}
		})
	}
}

func TestReachingTheCallLimitNamesTheLimit(t *testing.T) {
	h := start(t, setup{withDeno: true, limits: runner.Limits{MaxCalls: 2}})
	session := h.connect(t, "")

	got := execute(t, session, "await echo({text: 'a'});\nawait echo({text: 'b'});\nawait echo({text: 'c'});")

	e := got.Error
	if got.OK || e == nil || e.Line != 3 || e.Function != "echo" ||
		e.Hint != "The script reached its limit of 2 function calls; fetch more per call with the tool's own filters or limits, or split the work across execute calls." {
		t.Fatalf("ok=%v error=%+v, want the call-limit hint on line 3", got.OK, e)
	}
}

func TestPositionalArgumentsGetTheCallConventionOfTheLanguage(t *testing.T) {
	tests := []struct {
		name     string
		setup    setup
		code     string
		wantHint string
	}{
		{"typescript", setup{withDeno: true}, "return await get_user(7);",
			"get_user takes one object, as in get_user({ key: value }); the stub lists the keys."},
		{"python", setup{withPython: true}, "await get_user(7)",
			"get_user takes keyword arguments only, as in get_user(key=value); the stub lists the argument names."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := start(t, tt.setup)
			session := h.connect(t, "")

			got := execute(t, session, tt.code)

			e := got.Error
			if got.OK || e == nil || e.Type != "TypeError" || e.Function != "get_user" || e.Hint != tt.wantHint || e.Stub == "" {
				t.Fatalf("ok=%v error=%+v, want get_user named with its stub and %q", got.OK, e, tt.wantHint)
			}
		})
	}
}

func TestACallUsedWithoutAwaitSaysToAwaitIt(t *testing.T) {
	tests := []struct {
		name     string
		setup    setup
		code     string
		wantHint string
	}{
		{"typescript", setup{withDeno: true}, "const r = list_items({});\nreturn r.items[0].title;",
			"list_items returns a Promise; put await before the call, as in const r = await list_items({ ... })."},
		{"python", setup{withPython: true}, "r = list_items()\nr['items']",
			"list_items returns a coroutine; put await before the call, as in r = await list_items(...)."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := start(t, tt.setup)
			session := h.connect(t, "")

			got := execute(t, session, tt.code)

			e := got.Error
			if got.OK || e == nil || e.Line != 2 || e.Function != "list_items" || e.Hint != tt.wantHint {
				t.Fatalf("ok=%v error=%+v, want list_items named on line 2 with %q", got.OK, e, tt.wantHint)
			}
		})
	}
}

func TestAnUnrecognizedErrorGetsNoRepairFieldsBeyondItsSourceAndItsRetryAnswer(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	res := call(t, session, "execute", map[string]any{"code": "throw new Error('mine');"})

	want := `"error":{"type":"Error","message":"mine","line":1,"retry":"no","source":"throw new Error('mine');"}`
	if !strings.Contains(text(t, res), want) {
		t.Fatalf("reply = %s, want an error that is exactly %s", text(t, res), want)
	}
}

var readAtField = regexp.MustCompile(`,"read_at":"[^"]*"`)

// withoutReadAt removes the start time from a reply's JSON text, for comparing two replies.
func withoutReadAt(reply string) string { return readAtField.ReplaceAllString(reply, "") }
