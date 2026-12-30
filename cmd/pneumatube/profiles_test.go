package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	// Placeholder tokens: plain words, so that no secret scanner reads them as real.
	profileDefaultToken = "placeholder-default-token"
	profileSmallToken   = "placeholder-small-token"
)

// smallProfile is a profile that shows two functions, in compact stubs, with a hint for one of
// them and one hint that matches nothing.
func smallProfile(t *testing.T, extra string) string {
	t.Helper()
	hints := writeTemp(t, t.TempDir(), "small-hints.yaml", "functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n  removed_tool:\n    returns: x\n")
	return "profiles:\n  small:\n    stubs: compact\n    hints_file: " + hints + "\n    policy:\n      allow: [list_items, get_user]\n" + extra
}

func TestCheckListsEachProfileWithItsCountsLanguageStubsAndHintWarnings(t *testing.T) {
	extra := smallProfile(t, "    default_language: javascript\n")
	cfg := writeConfig(t, startFake(t, cliSecret), extra)
	_, afterKey, _ := strings.Cut(extra, "hints_file: ")
	hintsPath, _, _ := strings.Cut(afterKey, "\n")

	_, stdout, _ := runCLI("check", "--config", cfg)

	want := "profiles:\n" +
		"  default: 19 functions visible, 1 hidden; default language typescript, stubs full\n" +
		"  small: 2 functions visible, 18 hidden; default language javascript, stubs compact\n" +
		"    hints: 2 from " + hintsPath + ", 1 match no function\n" +
		"    warning: hint \"removed_tool\" matches no function\n" +
		"runners:\n"
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout =\n%s\nwant it to contain\n%s", stdout, want)
	}
}

func TestCheckWithoutNamedProfilesPrintsNoProfilesSection(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	_, stdout, _ := runCLI("check", "--config", cfg)

	if strings.Contains(stdout, "profiles:") {
		t.Fatalf("stdout =\n%s\nwant no profiles section when only the default profile exists", stdout)
	}
}

func TestCheckWithAProfileFlagChecksThatProfileAlone(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, "    default_language: javascript\n"))

	code, stdout, stderr := runCLI("check", "--config", cfg, "--profile", "small")

	if !strings.Contains(stdout, "profile: small\nvisible to a model: 2\nhidden by policy: 18\n") || strings.Contains(stdout, "profiles:") {
		t.Fatalf("code=%d stdout=\n%s\nstderr=%s\nwant the counts of small alone", code, stdout, stderr)
	}
}

// idleExecutor stands in for a runner that is never asked to run anything.
type idleExecutor struct{}

func (idleExecutor) Execute(context.Context, runner.Request) (runner.Result, error) {
	return runner.Result{}, nil
}

func TestRequireProfilesServingNamesTheProfileWhoseDefaultLanguageCannotRun(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, startFake(t, cliSecret), smallProfile(t, "    default_language: python\n")), nil)
	if err != nil {
		t.Fatal(err)
	}
	onlyTypeScript := &runnerSet{router: runner.NewRouter(map[runner.Language]runner.Executor{runner.TypeScript: idleExecutor{}})}

	err = requireProfilesServing(onlyTypeScript, cfg.Profiles())
	defaultOnly := requireProfilesServing(onlyTypeScript, cfg.Profiles()[:1])

	if err == nil || !strings.Contains(err.Error(), `profile "small": default_language "python": python cannot run`) {
		t.Errorf("err = %v, want the profile and its default language named", err)
	}
	if defaultOnly != nil {
		t.Errorf("the default profile alone: %v, want no error, since it runs TypeScript", defaultOnly)
	}
}

func TestAnUnknownProfileIsAUsageErrorThatListsTheKnownNames(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, ""))
	script := writeTemp(t, t.TempDir(), "s.ts", "return 1;")
	tasks := filepath.Join("..", "..", "examples", "bench", "fake-tasks.yaml")
	tests := map[string][]string{
		"check":         {"check", "--config", cfg, "--profile", "nosuch"},
		"inspect":       {"inspect", "--config", cfg, "--profile", "nosuch"},
		"run":           {"run", "--config", cfg, "--profile", "nosuch", script},
		"bench":         {"bench", "--config", cfg, "--profile", "nosuch", "--endpoint", "http://127.0.0.1:1/v1", "--model", "m", "--tasks", tasks},
		"serve (stdio)": {"serve", "--config", cfg, "--stdio", "--profile", "nosuch"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runCLI(args...)

			if code != 2 || stdout != "" || !strings.Contains(stderr, `unknown profile "nosuch"; known profiles: default, small`) {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and the known profiles listed", code, stdout, stderr)
			}
		})
	}
}

func TestServeAndRunRefuseAProfileFlagWhereItHasNoMeaning(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, ""))
	script := writeTemp(t, t.TempDir(), "s.ts", "return 1;")

	serveCode, _, serveErr := runCLI("serve", "--config", cfg, "--profile", "small")
	runCode, _, runErr := runCLI("run", "--language", "typescript", "--profile", "small", script)

	if serveCode != 2 || !strings.Contains(serveErr, "--profile needs --stdio") {
		t.Errorf("serve: code=%d stderr=%q, want 2 and --stdio named", serveCode, serveErr)
	}
	if runCode != 2 || !strings.Contains(runErr, "--profile needs --config") {
		t.Errorf("run: code=%d stderr=%q, want 2 and --config named", runCode, runErr)
	}
}

func TestInspectWithAProfileShowsThatProfilesFunctionsLanguageAndStubFormat(t *testing.T) {
	pythontest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, "    default_language: python\n"))

	_, list, _ := runCLI("inspect", "--config", cfg, "--profile", "small")
	_, described, _ := runCLI("inspect", "--config", cfg, "--profile", "small", "--describe", "get_user")
	_, fullList, _ := runCLI("inspect", "--config", cfg)

	if !strings.HasPrefix(list, "2 functions\nget_user(id: int) -> json: { id, name } - ") || strings.Contains(list, "echo") {
		t.Errorf("small list =\n%s\nwant two Python signatures", list)
	}
	if want := "get_user(id: int) -> json: { id, name } - Look up one user by id."; !strings.Contains(described, want) {
		t.Errorf("small describe =\n%s\nwant the compact line %q", described, want)
	}
	if !strings.HasPrefix(fullList, "19 functions\n") {
		t.Errorf("default list =\n%s\nwant the whole visible catalogue", fullList)
	}
}

func TestRunWithConfigAndAProfileRunsUnderThatProfilesPolicy(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, ""))
	script := writeTemp(t, t.TempDir(), "echo.ts", "return await echo({ text: \"hi\" });\n")

	inSmall, smallOut, _ := runCLI("run", "--config", cfg, "--profile", "small", "--language", "typescript", script)
	inDefault, defaultOut, _ := runCLI("run", "--config", cfg, "--language", "typescript", script)

	smallErr, _ := decodeResult(t, []byte(smallOut))["error"].(map[string]any)
	if inSmall != 1 || smallErr["hint"] != "echo is not defined or not available here; call search to find the function you need." {
		t.Errorf("small: code=%d reply=%s, want the quiet not-defined reply", inSmall, smallOut)
	}
	if inDefault != 0 || decodeResult(t, []byte(defaultOut))["result"] != "echo: hi" {
		t.Errorf("default: code=%d reply=%s, want the echo", inDefault, defaultOut)
	}
}

func TestServeRefusesANonLoopbackAddressWhenAnEndpointWouldBeOpen(t *testing.T) {
	t.Setenv("CLI_SMALL_TOKEN", profileSmallToken)
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, "    token:\n      env: CLI_SMALL_TOKEN\n"))

	code, stdout, stderr := runCLI("serve", "--config", cfg, "--listen", "0.0.0.0:0")

	if code != 2 || stdout != "" || !strings.Contains(stderr, "without an inbound token: /mcp would answer a request with no token") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and the open default endpoint named", code, stdout, stderr)
	}
}

func TestServeAcceptsANonLoopbackAddressWhenEveryEndpointHasAToken(t *testing.T) {
	t.Setenv("CLI_SMALL_TOKEN", profileSmallToken)
	cfg := writeConfig(t, startFake(t, cliSecret), "server:\n  token:\n    env: CLI_SERVE_TOKEN\n"+smallProfile(t, "    token:\n      env: CLI_SMALL_TOKEN\n"))
	t.Setenv("CLI_SERVE_TOKEN", profileDefaultToken)

	setup, err := loadServeConfig(serveOptions{configPath: cfg, listen: "0.0.0.0:0"})

	if err != nil || len(setup.profiles) != 2 || setup.tokens["small"].Reveal() != profileSmallToken || setup.tokens["default"].Reveal() != profileDefaultToken {
		t.Fatalf("setup = %+v, err = %v, want both profiles with their own tokens", setup, err)
	}
}

func TestServeServesEachProfileAtItsOwnPathWithItsOwnTokenAndView(t *testing.T) {
	denotest.Require(t)
	t.Setenv("CLI_SERVE_TOKEN", profileDefaultToken)
	t.Setenv("CLI_SMALL_TOKEN", profileSmallToken)
	cfg := writeConfig(t, startFake(t, cliSecret), "server:\n  token:\n    env: CLI_SERVE_TOKEN\n"+smallProfile(t, "    token:\n      env: CLI_SMALL_TOKEN\n"))
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	url := s.endpoint(t)
	smallURL := strings.TrimSuffix(url, "/mcp") + "/profiles/small/mcp"

	crossed := postStatus(t, smallURL, profileDefaultToken)
	own := postStatus(t, smallURL, profileSmallToken)
	crossedDefault := postStatus(t, url, profileSmallToken)
	small := connectClient(t, &mcp.StreamableClientTransport{Endpoint: smallURL, HTTPClient: &http.Client{Transport: bearer{profileSmallToken}}, DisableStandaloneSSE: true})
	def := connectClient(t, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer{profileDefaultToken}}, DisableStandaloneSSE: true})
	inSmall := callTool(t, small, "search", map[string]any{"query": "", "limit": 25})
	inDefault := callTool(t, def, "search", map[string]any{"query": "", "limit": 25})
	code := s.stopAndWait(t)

	if crossed != http.StatusUnauthorized || crossedDefault != http.StatusUnauthorized || own != http.StatusOK {
		t.Errorf("small path with the default token = %d, default path with the small token = %d, small path with its own = %d; want 401, 401, 200", crossed, crossedDefault, own)
	}
	if strings.Count(inSmall, "\n") > 3 || !strings.Contains(inSmall, "get_user(") || strings.Contains(inSmall, "echo(") || !strings.Contains(inDefault, "echo(") {
		t.Errorf("small search =\n%s\ndefault search =\n%s\nwant small to show two functions and default the rest", inSmall, inDefault)
	}
	if !strings.Contains(s.stdout.String(), "pneumatube: profile small at "+smallURL+"\n") || code != 0 {
		t.Errorf("code=%d stdout=%q, want the profile's address printed after the default's", code, s.stdout.String())
	}
	for _, secretText := range []string{profileDefaultToken, profileSmallToken, cliSecret} {
		if strings.Contains(s.stderr.String(), secretText) || strings.Contains(s.stdout.String(), secretText) {
			t.Errorf("the output carries %q", secretText)
		}
	}
}

func TestServeStdioWithAProfileServesThatProfileAlone(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), smallProfile(t, ""))
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stderr := &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- serveWithInput(ctx, []string{"--config", cfg, "--stdio", "--profile", "small"}, serverIn, serverOut, stderr)
	}()
	session := connectClient(t, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})

	found := callTool(t, session, "search", map[string]any{"query": "", "limit": 25})
	described := callTool(t, session, "describe", map[string]any{"names": []string{"get_user"}})
	stop()

	if exit := <-done; exit != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", exit, stderr.String())
	}
	if strings.Contains(found, "echo(") || !strings.Contains(found, "get_user(") || !strings.Contains(described, "-> json: { id, name } - ") {
		t.Errorf("search =\n%s\ndescribe =\n%s\nwant the small profile's two functions in compact stubs", found, described)
	}
	var line map[string]any
	for _, raw := range strings.Split(stderr.String(), "\n") {
		if strings.Contains(raw, `"serving"`) {
			_ = json.Unmarshal([]byte(raw), &line) // a line that does not parse leaves line empty and fails below
		}
	}
	if line["profile"] != "small" {
		t.Errorf("serving line = %v, want it to name the small profile", line)
	}
}

// postStatus sends one MCP request with the token and returns the status.
func postStatus(t *testing.T, url, token string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body) // drain so the connection can be reused
	return resp.StatusCode
}

func TestBenchWithAProfileShowsTheModelThatProfilesPolicyHintsAndStubFormat(t *testing.T) {
	denotest.Require(t)
	const prompt = "Describe get_user."
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"describe", `{"names":["get_user"]}`}}},
		{content: "done"},
	}})

	code, _, stderr, results := benchRunWithConfig(t, chat, writeTasks(t, map[string]string{"look": prompt}), smallProfile(t, ""),
		"--profile", "small", "--modes", "code-typescript", "--model", "m")

	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	second := chat.seenRequests()[1].messages
	described, _ := second[len(second)-1]["content"].(string)
	want := "get_user({ id: number }) -> json: { id, name } - Look up one user by id."
	if !strings.Contains(described, want) || strings.Contains(described, "declare function") {
		t.Errorf("the model was handed %q, want the compact line with the profile's hint", described)
	}
	if run := runsOf(t, results)[0]; run["tools_visible"] != 2.0 {
		t.Errorf("run = %v, want the small profile's two visible tools", run)
	}
}

func TestBenchWithoutAProfileStillShowsTheFullStubWithTheTopLevelHints(t *testing.T) {
	denotest.Require(t)
	const prompt = "Describe get_user."
	hints := writeTemp(t, t.TempDir(), "hints.yaml", "functions:\n  get_user:\n    returns: \"{ id, name }\"\n    kind: json\n")
	chat := startChat(t, map[string][]say{prompt: {
		{calls: []call{{"describe", `{"names":["get_user"]}`}}},
		{content: "done"},
	}})

	code, _, stderr, _ := benchRunWithConfig(t, chat, writeTasks(t, map[string]string{"look": prompt}), "hints_file: "+hints+"\n",
		"--modes", "code-typescript", "--model", "m")

	second := chat.seenRequests()[1].messages
	described, _ := second[len(second)-1]["content"].(string)
	if code != 0 || !strings.Contains(described, "declare function get_user(") || !strings.Contains(described, "Returns: json: { id, name }") {
		t.Fatalf("code=%d stderr=%s the model was handed %q, want the full stub with the top-level hint", code, stderr, described)
	}
}

func TestTheExampleProfilesConfigurationLoadsAndFitsTheBundledFake(t *testing.T) {
	t.Setenv("PNEUMATUBE_SERVER_TOKEN", profileDefaultToken)
	t.Setenv("PNEUMATUBE_SMALL_TOKEN", profileSmallToken)
	example, err := os.ReadFile(filepath.Join("..", "..", "examples", "profiles", "pneumatube.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	hints, err := filepath.Abs(filepath.Join("..", "..", "deploy", "hints.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Point the example at the test's fake upstream and at the hints file by absolute path.
	text := strings.Replace(string(example), "http://127.0.0.1:8099/mcp", startFake(t, ""), 1)
	text = strings.Replace(text, "../../deploy/hints.example.yaml", hints, 1)
	cfg := writeTemp(t, t.TempDir(), "pneumatube.yaml", text)

	code, stdout, _ := runCLI("check", "--config", cfg)

	want := "profiles:\n" +
		"  default: 20 functions visible, 0 hidden; default language typescript, stubs full\n" +
		"    hints: 4 from " + hints + ", 0 match no function\n" +
		"  small: 3 functions visible, 17 hidden; default language python, stubs compact\n" +
		"    hints: 4 from " + hints + ", 0 match no function\n"
	if !strings.Contains(stdout, want) {
		t.Fatalf("code=%d stdout =\n%s\nwant it to contain\n%s", code, stdout, want)
	}
}
