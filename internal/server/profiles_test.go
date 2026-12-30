package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

const (
	// smallToken and sharedToken are the placeholder bearer tokens of the profile tests.
	smallToken  = "placeholder-small-token"
	sharedToken = "placeholder-shared-token"
)

// twoPolicies is a server whose default profile may also call create_item and whose "small"
// profile may call only list_items and get_user.
func twoPolicies() setup {
	return setup{
		withDeno: true,
		policy:   policy.Config{AllowWrites: []string{"create_item"}},
		profiles: []profileSetup{{name: "small", policy: policy.Config{Allow: []string{"list_items", "get_user"}}}},
	}
}

func TestProfilesWithDifferentPoliciesSeeDifferentSearchResults(t *testing.T) {
	h := start(t, twoPolicies())
	full := h.connect(t, "")
	small := h.connectProfile(t, "small", "")

	inFull := searchNames(t, full, "")
	inSmall := searchNames(t, small, "")

	if !strings.Contains(inFull, "create_item") || !strings.Contains(inFull, "echo") {
		t.Errorf("default search = %q, want create_item and echo among the functions", inFull)
	}
	if inSmall != "get_user,list_items" {
		t.Errorf("small search = %q, want only get_user and list_items", inSmall)
	}
}

func TestAScriptInTheRestrictedProfileCannotCallWhatTheOtherCanAndGetsTheQuietNotDefinedReply(t *testing.T) {
	h := start(t, twoPolicies())
	full := h.connect(t, "")
	small := h.connectProfile(t, "small", "")
	const code = `return await NAME({title: "x"});`

	allowed := execute(t, full, strings.ReplaceAll(code, "NAME", "create_item"))
	hidden := call(t, small, "execute", map[string]any{"code": strings.ReplaceAll(code, "NAME", "create_item")})
	missing := call(t, small, "execute", map[string]any{"code": strings.ReplaceAll(code, "NAME", "frobnicate_widget")})

	if !allowed.OK {
		t.Fatalf("default profile reply = %+v, want create_item to run there", allowed)
	}
	hiddenText, missingText := withoutReadAt(text(t, hidden)), withoutReadAt(text(t, missing))
	if !strings.Contains(hiddenText, `"hint":"create_item`+hintSearch+`"`) {
		t.Errorf("small reply = %s, want the plain not-defined hint", hiddenText)
	}
	if strings.ReplaceAll(hiddenText, "create_item", "NAME") != strings.ReplaceAll(missingText, "frobnicate_widget", "NAME") {
		t.Errorf("hidden reply = %s\nmissing reply = %s\nwant them equal apart from the name", hiddenText, missingText)
	}
}

func TestEachProfileEndpointAcceptsOnlyItsOwnToken(t *testing.T) {
	s := twoPolicies()
	s.token = inboundToken
	s.profiles[0].token = smallToken
	s.profiles = append(s.profiles, profileSetup{name: "inherits"})
	h := start(t, s)
	small := h.base + server.ProfilePath("small")
	inherits := h.base + server.ProfilePath("inherits")
	tests := []struct {
		name, url, authorization string
		want                     int
	}{
		{"default with its token", h.url, "Bearer " + inboundToken, http.StatusOK},
		{"default with the small token", h.url, "Bearer " + smallToken, http.StatusUnauthorized},
		{"small with its token", small, "Bearer " + smallToken, http.StatusOK},
		{"small with the default token", small, "Bearer " + inboundToken, http.StatusUnauthorized},
		{"small with no token", small, "", http.StatusUnauthorized},
		{"small with a wrong token", small, "Bearer wrong-token", http.StatusUnauthorized},
		{"a profile with no token of its own accepts the default token", inherits, "Bearer " + inboundToken, http.StatusOK},
		{"a profile with no token of its own refuses the small token", inherits, "Bearer " + smallToken, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := post(t, tt.url, tt.authorization)

			if status != tt.want || (tt.want == http.StatusUnauthorized && body != "") {
				t.Fatalf("status = %d body = %q, want %d with an empty body when refused", status, body, tt.want)
			}
		})
	}
}

func TestACrossTokenRefusalIsIdenticalToAWrongTokenRefusal(t *testing.T) {
	s := twoPolicies()
	s.token = inboundToken
	s.profiles[0].token = smallToken
	h := start(t, s)
	small := h.base + server.ProfilePath("small")

	crossStatus, crossBody := post(t, small, "Bearer "+inboundToken)
	wrongStatus, wrongBody := post(t, small, "Bearer wrong-token")

	if crossStatus != wrongStatus || crossBody != wrongBody {
		t.Fatalf("cross token: %d %q; wrong token: %d %q; want the same", crossStatus, crossBody, wrongStatus, wrongBody)
	}
	logs := h.logs.String()
	if strings.Contains(logs, smallToken) || strings.Contains(logs, inboundToken) {
		t.Errorf("the logs carry a token:\n%s", logs)
	}
}

func TestAnUnknownProfilePathIsAnsweredLikeAWrongTokenWhenAnyProfileHasOne(t *testing.T) {
	s := twoPolicies()
	s.profiles[0].token = smallToken // the default profile has no token, one profile does
	h := start(t, s)

	unknown, unknownBody := post(t, h.base+server.ProfilePath("nosuch"), "")
	unknownWithToken, _ := post(t, h.base+server.ProfilePath("nosuch"), "Bearer "+smallToken)
	known, knownBody := post(t, h.base+server.ProfilePath("small"), "")
	elsewhere, _ := post(t, h.base+"/elsewhere", "")

	if unknown != http.StatusUnauthorized || unknownWithToken != http.StatusUnauthorized || known != http.StatusUnauthorized || unknownBody != knownBody {
		t.Errorf("unknown=%d unknownWithToken=%d known=%d, want 401 each with the same empty body", unknown, unknownWithToken, known)
	}
	if elsewhere != http.StatusNotFound {
		t.Errorf("a path outside the endpoints got %d, want 404 while the default has no token", elsewhere)
	}
}

func TestAnUnknownProfilePathIs404WhenNoEndpointHasAToken(t *testing.T) {
	h := start(t, twoPolicies())

	status, _ := post(t, h.base+server.ProfilePath("nosuch"), "")

	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status)
	}
}

func TestTheDefaultProfileStaysAtTheExistingPathAndNamedOnesAreUnderProfiles(t *testing.T) {
	h := start(t, twoPolicies())

	if got := server.ProfilePath("default"); got != "/mcp" || server.EndpointPath != "/mcp" {
		t.Errorf("default path = %q, want /mcp", got)
	}
	if got := server.ProfilePath("small"); got != "/profiles/small/mcp" {
		t.Errorf("small path = %q, want /profiles/small/mcp", got)
	}
	for _, session := range []string{h.url, h.base + "/profiles/small/mcp"} {
		status, _ := post(t, session, "")
		if status != http.StatusOK {
			t.Errorf("POST %s = %d, want 200 with no tokens configured", session, status)
		}
	}
}

func TestUnprotectedListsTheEndpointsThatNeedNoToken(t *testing.T) {
	s := twoPolicies()
	s.profiles[0].token = smallToken
	h := start(t, s)

	got := h.srv.Unprotected()

	if len(got) != 1 || got[0] != "/mcp" {
		t.Fatalf("unprotected = %v, want only the default endpoint", got)
	}
}

func TestCheckEndpointsRefusesANonLoopbackAddressWhileAnyEndpointHasNoTokenAndNamesIt(t *testing.T) {
	err := server.CheckEndpoints("0.0.0.0:8787", []string{"/mcp", "/profiles/small/mcp"})

	for _, want := range []string{"refusing to listen on 0.0.0.0:8787 without an inbound token", "/mcp and /profiles/small/mcp", "server.token", "127.0.0.1:8787"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if err := server.CheckEndpoints("0.0.0.0:8787", nil); err != nil {
		t.Errorf("every endpoint protected: %v, want no error", err)
	}
	if err := server.CheckEndpoints("127.0.0.1:8787", []string{"/mcp"}); err != nil {
		t.Errorf("loopback with open endpoints: %v, want no error", err)
	}
}

func TestEachProfileUsesItsOwnDefaultLanguageAndStubFormat(t *testing.T) {
	s := twoPolicies()
	s.withPython = true
	s.profiles[0].defaultLanguage = catalogue.Python
	s.profiles[0].stubs = catalogue.FormatCompact
	h := start(t, s)
	full := h.connect(t, "")
	small := h.connectProfile(t, "small", "")

	inFull := text(t, call(t, full, server.ToolDescribe, map[string]any{"names": []string{"get_user"}}))
	inSmall := text(t, call(t, small, server.ToolDescribe, map[string]any{"names": []string{"get_user"}}))
	ran := execute(t, small, "r = await list_items(status=\"open\")\nlen(r[\"items\"])")
	tools, err := small.ListTools(context.Background(), nil)

	if !strings.Contains(inFull, "declare function get_user(args: GetUserArgs)") {
		t.Errorf("default describe =\n%s\nwant the full TypeScript stub", inFull)
	}
	if want := "get_user(id: int) -> unknown - Look up one user by id.\n"; !strings.Contains(inSmall, want) || strings.Contains(inSmall, "async def") {
		t.Errorf("small describe =\n%s\nwant the compact Python line %q", inSmall, want)
	}
	if !ran.OK || string(ran.Result) != "2" {
		t.Errorf("a Python script without a language argument = %+v, want 2 from the profile's default language", ran)
	}
	listed, _ := json.Marshal(tools)
	if err != nil || !strings.Contains(string(listed), "default python") || !strings.Contains(string(listed), "default compact") {
		t.Errorf("small tool list = %s (err %v), want its schemas to name python and compact as the defaults", listed, err)
	}
}

func TestEachProfileAppliesItsOwnHints(t *testing.T) {
	hints, err := catalogue.ParseHints([]byte("functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := twoPolicies()
	s.profiles[0].hints = hints
	h := start(t, s)

	inFull := text(t, call(t, h.connect(t, ""), server.ToolDescribe, map[string]any{"names": []string{"get_user"}}))
	inSmall := text(t, call(t, h.connectProfile(t, "small", ""), server.ToolDescribe, map[string]any{"names": []string{"get_user"}}))

	if strings.Contains(inFull, "{ id, name }") || !strings.Contains(inSmall, "Returns: json: { id, name }") {
		t.Fatalf("default describe =\n%s\nsmall describe =\n%s\nwant the hint in small only", inFull, inSmall)
	}
}

func TestScriptAndCallLogLinesCarryTheProfile(t *testing.T) {
	h := start(t, twoPolicies())

	execute(t, h.connectProfile(t, "small", ""), `return await get_user({id: 7});`)
	execute(t, h.connect(t, ""), `return await get_user({id: 8});`)

	scripts := h.logs.linesWithMsg(t, "script")
	calls := h.logs.linesWithMsg(t, "call")
	if len(scripts) != 2 || len(calls) != 2 {
		t.Fatalf("got %d script and %d call lines, want 2 and 2:\n%s", len(scripts), len(calls), h.logs.String())
	}
	if scripts[0]["profile"] != "small" || calls[0]["profile"] != "small" || scripts[1]["profile"] != "default" || calls[1]["profile"] != "default" {
		t.Errorf("profiles on the lines: scripts %v %v, calls %v %v, want small then default", scripts[0]["profile"], scripts[1]["profile"], calls[0]["profile"], calls[1]["profile"])
	}
	loaded := h.logs.linesWithMsg(t, "catalogue loaded")
	if len(loaded) != 2 || loaded[0]["profile"] != "default" || loaded[1]["profile"] != "small" || loaded[0]["visible"] == loaded[1]["visible"] {
		t.Errorf("catalogue lines = %v, want one per profile with its own count", loaded)
	}
}

func TestARefreshUpdatesEveryProfilesCatalogue(t *testing.T) {
	s := twoPolicies()
	s.profiles[0].policy = policy.Config{Allow: []string{"list_*"}}
	h := start(t, s)
	added := upstream.Tool{
		Name: "list_projects", Description: "List projects.", HasAnnotations: true,
		Annotations: upstream.Annotations{ReadOnly: true}, InputSchema: map[string]any{"type": "object"},
	}
	lister := &scriptedLister{outcomes: []listOutcome{{tools: append(append([]upstream.Tool(nil), h.tools...), added)}}}

	if err := h.srv.Refresh(context.Background(), lister); err != nil {
		t.Fatal(err)
	}

	if got := searchNames(t, h.connect(t, ""), "projects"); got != "list_projects" {
		t.Errorf("default search after the refresh = %q, want list_projects", got)
	}
	if got := searchNames(t, h.connectProfile(t, "small", ""), "projects"); got != "list_projects" {
		t.Errorf("small search after the refresh = %q, want list_projects", got)
	}
}

func TestAProfileCapAnswersBusyForThatProfileOnly(t *testing.T) {
	started := make(chan struct{}, 4)
	s := twoPolicies()
	s.maxConcurrent = 3
	s.profiles[0].policy = policy.Config{Allow: []string{"slow_tool"}, AllowWrites: []string{"slow_tool"}}
	s.profiles[0].maxConcurrent = 1
	s.wrapExecutor = func(inner server.Executor) server.Executor { return startSignal{inner: inner, started: started} }
	h := start(t, s)
	small := h.connectProfile(t, "small", "")
	other := h.connect(t, "")
	running := executeInBackground(small, `await slow_tool({ms: 1500}); return "slow done";`)
	within(t, waitTimeout, "the slow script to start", started)

	busy := execute(t, small, `return 1;`)
	elsewhere := execute(t, other, `return 2;`)
	finished := within(t, waitTimeout, "the slow script's reply", running)

	if busy.OK || busy.Error == nil || busy.Error.Type != "busy" || !strings.Contains(busy.Error.Message, "of this profile") {
		t.Errorf("second small script = %+v error=%+v, want busy naming the profile's limit", busy, busy.Error)
	}
	if !elsewhere.OK {
		t.Errorf("a script in the default profile = %+v, want it to run while small is at its cap", elsewhere)
	}
	if finished.err != nil || !finished.reply.OK {
		t.Errorf("the slow script = %+v, want it to finish", finished)
	}
}

func TestNewRefusesAProfileWithADuplicateNameAnEmptyNameOrALanguageThatCannotRun(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	base := server.Options{
		Languages: []catalogue.Language{catalogue.TypeScript}, DefaultLanguage: catalogue.TypeScript, Filter: filter,
		MaxConcurrent: 1, Caller: nil, Executor: unavailable{},
	}
	tests := []struct {
		name    string
		profile server.Profile
		want    string
	}{
		{"duplicate of the default", server.Profile{Name: "default", DefaultLanguage: catalogue.TypeScript, Filter: filter}, `the profile name "default" is used twice`},
		{"no name", server.Profile{DefaultLanguage: catalogue.TypeScript, Filter: filter}, "a profile needs a name"},
		{"a language that cannot run", server.Profile{Name: "py", DefaultLanguage: catalogue.Python, Filter: filter}, `profile "py": default_language "python" cannot run`},
		{"no filter", server.Profile{Name: "nofilter", DefaultLanguage: catalogue.TypeScript}, `profile "nofilter": a policy filter is required`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := base
			opts.Profiles = []server.Profile{tt.profile}

			_, err := server.New(opts, nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}
