package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// fakeService stands in for a runner service client: it answers a probe as set says and counts
// the probes and the scripts it was given.
type fakeService struct {
	mu        sync.Mutex
	probeErr  error
	languages []runner.Language
	probes    int
	executed  int
}

func (f *fakeService) Probe(context.Context) ([]runner.Language, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probes++
	return f.languages, f.probeErr
}

func (f *fakeService) Execute(context.Context, runner.Request) (runner.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.executed++
	return runner.Result{OK: true}, nil
}

func (f *fakeService) set(err error, languages ...runner.Language) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probeErr, f.languages = err, languages
}

func (f *fakeService) counts() (probes, executed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probes, f.executed
}

func newLateRunnerForTest(service *fakeService) (*lateRunner, *lockedBuffer) {
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	return newLateRunner(runner.EngineDeno, "runner-deno:7600", service, logger), logs
}

// linesWith returns the lines of a log that carry text.
func linesWith(logs *lockedBuffer, text string) []string {
	var found []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, text) {
			found = append(found, line)
		}
	}
	return found
}

func TestLateRunnerRunsNothingWhileTheServiceIsAwayAndRunsTheNextScriptOnceItAnswers(t *testing.T) {
	service := &fakeService{probeErr: remote.ErrUnavailable}
	late, logs := newLateRunnerForTest(service)
	request := runner.Request{Language: runner.TypeScript, Code: "1"}

	_, awayErr := late.Execute(t.Context(), request)
	_, stillAwayErr := late.Execute(t.Context(), request)
	_, runWhileAway := service.counts()
	service.set(nil, runner.TypeScript, runner.JavaScript)
	res, backErr := late.Execute(t.Context(), request)
	_, runAfter := service.counts()

	for _, err := range []error{awayErr, stillAwayErr} {
		if !errors.Is(err, remote.ErrUnavailable) || !strings.Contains(err.Error(), "runners.deno is runner-deno:7600: unreachable") {
			t.Errorf("error while the service is away = %v, want unavailable naming the engine and address", err)
		}
	}
	if runWhileAway != 0 {
		t.Errorf("the service was given %d scripts while it did not answer, want 0", runWhileAway)
	}
	if backErr != nil || !res.OK || runAfter != 1 {
		t.Errorf("after the service answered: err=%v ok=%v scripts run=%d, want the script to run once", backErr, res.OK, runAfter)
	}
	if got := linesWith(logs, "does not answer"); len(got) != 0 {
		t.Errorf("the runner logged %q for an outage serve had already reported, want nothing", got)
	}
	if got := linesWith(logs, "scripts run in it again"); len(got) != 1 {
		t.Errorf("the runner logged %q on recovery, want one line", got)
	}
}

func TestLateRunnerStopsProbingOnceTheServiceHasAnswered(t *testing.T) {
	service := &fakeService{languages: []runner.Language{runner.TypeScript}}
	late, _ := newLateRunnerForTest(service)

	for range 3 {
		if _, err := late.Execute(t.Context(), runner.Request{Language: runner.TypeScript, Code: "1"}); err != nil {
			t.Fatal(err)
		}
	}

	if probes, ran := service.counts(); probes != 1 || ran != 3 {
		t.Fatalf("probes=%d scripts=%d, want one probe and three scripts: after the first answer the client reports outages itself", probes, ran)
	}
}

func TestLateRunnerKeepsRefusingAServiceThatServesOtherLanguagesAndLogsEachChangeOnce(t *testing.T) {
	service := &fakeService{languages: []runner.Language{runner.Python}}
	late, logs := newLateRunnerForTest(service)
	call := func() error {
		_, err := late.Execute(t.Context(), runner.Request{Language: runner.TypeScript, Code: "1"})
		return err
	}

	first, second := call(), call()
	service.set(remote.ErrUnavailable)
	away := call()
	service.set(nil, runner.Python)
	wrongAgain := call()
	service.set(nil, runner.Python, runner.TypeScript)
	recovered := call()

	for name, err := range map[string]error{"first": first, "second": second, "wrong again": wrongAgain} {
		if !errors.Is(err, remote.ErrUnavailable) || !strings.Contains(err.Error(), "serves python, not typescript, javascript") {
			t.Errorf("%s call error = %v, want unavailable with the fixed reason", name, err)
		}
	}
	if !errors.Is(away, remote.ErrUnavailable) || !strings.Contains(away.Error(), "unreachable") {
		t.Errorf("call while away = %v, want unreachable", away)
	}
	if recovered != nil {
		t.Errorf("call once it serves typescript = %v, want it to run", recovered)
	}
	// Two stretches of the wrong languages, one line each; one stretch away; one recovery.
	if got := linesWith(logs, "serves other languages"); len(got) != 2 {
		t.Errorf("wrong-language lines = %q, want one per stretch", got)
	}
	if got := linesWith(logs, "does not answer"); len(got) != 1 {
		t.Errorf("unreachable lines = %q, want 1", got)
	}
}

func TestLateRunnerTakesAServiceThatNamesNoLanguagesToServeWhatTheEngineRuns(t *testing.T) {
	service := &fakeService{}
	late, _ := newLateRunnerForTest(service)

	_, err := late.Execute(t.Context(), runner.Request{Language: runner.TypeScript, Code: "1"})

	if _, ran := service.counts(); err != nil || ran != 1 {
		t.Fatalf("err=%v scripts=%d, want the script to run: an older service names no languages", err, ran)
	}
}

// serveBeforeTheRunnerService starts a dispatcher whose Deno runner service is at addr, where
// nothing listens yet, with a metrics listener, and returns it with the listener's base URL.
func serveBeforeTheRunnerService(t *testing.T, addr string) (*serving, string) {
	t.Helper()
	withoutPython(t)
	port := strconv.Itoa(freePort(t))
	cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  connect_timeout: 2s\nrunners:\n  deno: "+addr+"\n"+
		"observability:\n  metrics_listen: 127.0.0.1:"+port+"\n")
	return startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0"), "http://127.0.0.1:" + port
}

func loopbackClient(t *testing.T, s *serving) *mcp.ClientSession {
	t.Helper()
	return connectClient(t, &mcp.StreamableClientTransport{Endpoint: s.endpoint(t), HTTPClient: http.DefaultClient, DisableStandaloneSSE: true})
}

// forSeconds matches how long the upstream has held its state, which depends on the clock.
var forSeconds = regexp.MustCompile(`"for_s":\d+`)

func TestServeStartsWhileARunnerServiceIsAwayAnswersUnavailableAndRunsScriptsOnceItIsBack(t *testing.T) {
	denotest.Require(t)
	addr := freeAddress(t)
	s, metrics := serveBeforeTheRunnerService(t, addr)
	session := loopbackClient(t, s)
	execute := func() string {
		return callTool(t, session, "execute", map[string]any{"code": `return 1 + 1;`})
	}

	searched := callTool(t, session, "search", map[string]any{"query": "list items"})
	away := execute()
	awayAgain := execute()
	healthz, _ := getBody(t, metrics+"/healthz")
	readyz, _ := getBody(t, metrics+"/readyz")
	startRunnerServiceAt(t, addr, "deno")
	back := execute()
	code := s.stopAndWait(t)

	if !strings.HasPrefix(searched, "list_items(") {
		t.Errorf("search while the runner is away = %q, want it to answer from the catalogue", searched)
	}
	// The status block names the upstream, which is fine: the health record models no runner.
	wantAway := `{"ok":false,"result":null,"logs":[],"error":{"type":"unavailable","message":"the server could not start the script runner","retry":"later","retry_after_ms":5000,` +
		`"status":{"upstream":"demo","state":"ok","for_s":N},` +
		`"hint":"The server could not start the script runner; wait 5000 ms, then run the script again."},"calls":[],"result_truncated":false,"logs_truncated":false}`
	for name, reply := range map[string]string{"first": away, "second": awayAgain} {
		if got := forSeconds.ReplaceAllString(reply, `"for_s":N`); got != wantAway {
			t.Errorf("%s execute while the runner is away = %s, want %s", name, got, wantAway)
		}
	}
	if healthz != http.StatusOK || readyz != http.StatusOK {
		t.Errorf("/healthz=%d /readyz=%d while a runner is away, want 200 for both: neither models a runner", healthz, readyz)
	}
	if !strings.Contains(back, `"ok":true`) || !strings.Contains(back, `"result":2`) {
		t.Errorf("execute once the service is up = %s, want result 2 without a restart", back)
	}
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if got := linesWith(s.stderr, "runner service does not answer; offering its languages"); len(got) != 1 ||
		!strings.Contains(got[0], `"engine":"deno"`) || !strings.Contains(got[0], addr) || !strings.Contains(got[0], `"level":"WARN"`) {
		t.Errorf("start-up warnings = %q, want one warn line naming the engine and the address", got)
	}
	if got := linesWith(s.stderr, "scripts run in it again"); len(got) != 1 {
		t.Errorf("recovery lines = %q, want one", got)
	}
	if !strings.Contains(s.stderr.String(), `"offered":"typescript, javascript"`) {
		t.Errorf("the log does not say typescript and javascript are offered:\n%s", s.stderr.String())
	}
}

func TestServeWithRequireAtStartExitsThreeNamingARunnerServiceThatDoesNotAnswer(t *testing.T) {
	addr := freeAddress(t)
	for name, setup := range map[string]struct{ extra, env string }{
		"in the file":        {extra: "  require_at_start: true\n"},
		"in the environment": {env: "true"},
	} {
		t.Run(name, func(t *testing.T) {
			if setup.env != "" {
				t.Setenv("PNEUMATUBE_RUNNERS_REQUIRE_AT_START", setup.env)
			}
			cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  connect_timeout: 1s\nrunners:\n  deno: "+addr+"\n"+setup.extra)
			began := time.Now()

			code, stdout, stderr := runCLI("serve", "--config", cfg)

			if code != 3 || stdout != "" || !strings.Contains(stderr, "pneumatube: cannot run scripts: runners.deno is "+addr+": unreachable") {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 3 naming the unreachable runner", code, stdout, stderr)
			}
			// The retries run to the last pause that fits in connect_timeout, 750 ms after the first try.
			if waited := time.Since(began); waited < 500*time.Millisecond {
				t.Errorf("serve gave up after %s, want it to keep trying for most of limits.connect_timeout", waited)
			}
		})
	}
}

const (
	testRunnerKey       = "fixture-service-authentication"
	testDispatcherKey   = "fixture-dispatcher-authentication"
	testRunnerSecretEnv = "TEST_RELEASE_RUNNER_KEY"
)

func startAuthenticatedRunner(t *testing.T, addr string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	service, err := remote.NewService(&fakeService{}, remote.ServiceConfig{Secret: secret.New(testRunnerKey)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return ln.Addr().String()
}

func TestServeAndCheckReportRunnerAuthRefusal(t *testing.T) {
	withoutPython(t)
	t.Setenv(testRunnerSecretEnv, testDispatcherKey)
	addr := startAuthenticatedRunner(t, "127.0.0.1:0")
	upstream := startFake(t, cliSecret)
	for _, required := range []bool{false, true} {
		cfg := writeConfig(t, upstream, fmt.Sprintf("runners:\n  deno: %s\n  deno_secret: {env: %s}\n  require_at_start: %t\n",
			addr, testRunnerSecretEnv, required))
		for _, command := range []string{"serve", "check"} {
			t.Run(fmt.Sprintf("%s/required=%t", command, required), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
				defer cancel()
				var stdout, stderr bytes.Buffer
				args := []string{command, "--config", cfg}
				if command == "serve" {
					args = append(args, "--listen", "127.0.0.1:0")
				}

				exit := run(ctx, args, &stdout, &stderr)

				output := stdout.String() + stderr.String()
				if exit == 0 || !strings.Contains(output, "the runner refused the shared secret") || strings.Contains(output, "unreachable") {
					t.Errorf("exit = %d, want failure with the shared-secret diagnosis", exit)
				}
				if strings.Contains(output, testRunnerKey) || strings.Contains(output, testDispatcherKey) {
					t.Error("command output includes a fixture credential")
				}
			})
		}
	}
}

func TestExecuteReportsAuthRefusalFromARunnerThatStartsLate(t *testing.T) {
	withoutPython(t)
	t.Setenv(testRunnerSecretEnv, testDispatcherKey)
	addr := freeAddress(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n  deno_secret: {env: "+testRunnerSecretEnv+"}\n")
	s := startServe(t, strings.NewReader(""), "--config", cfg, "--listen", "127.0.0.1:0")
	session := loopbackClient(t, s)
	startAuthenticatedRunner(t, addr)

	reply := callTool(t, session, "execute", map[string]any{"code": "return 1;"})
	s.stopAndWait(t)

	if !strings.Contains(reply, "the runner refused the shared secret") ||
		!strings.Contains(reply, `"retry":"no"`) || strings.Contains(reply, "retry_after_ms") {
		t.Error("execute did not report the shared-secret refusal with retry disabled")
	}
	if strings.Contains(reply+s.stderr.String(), testRunnerKey) || strings.Contains(reply+s.stderr.String(), testDispatcherKey) {
		t.Error("execute output or dispatcher logs include a fixture credential")
	}
}

// timeToListen returns how long serve took to print its endpoint after it started.
func timeToListen(t *testing.T, args ...string) (*serving, time.Duration) {
	t.Helper()
	began := time.Now()
	s := startServe(t, strings.NewReader(""), args...)
	s.endpoint(t)
	return s, time.Since(began)
}

// startSilentService accepts connections at a new loopback address and never answers them, as a
// service does that has stalled or whose route drops what it is sent, until the test ends.
func startSilentService(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // the listener was closed
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return ln.Addr().String()
}

func TestServeListensAtOnceWhenBothRunnerServicesAreAway(t *testing.T) {
	cases := map[string]func(t *testing.T) (deno, python string){
		"nothing listens at either address": func(t *testing.T) (string, string) { return freeAddress(t), freeAddress(t) },
		"both accept and stay silent":       func(t *testing.T) (string, string) { return startSilentService(t), startSilentService(t) },
	}
	for name, addresses := range cases {
		t.Run(name, func(t *testing.T) {
			deno, python := addresses(t)
			cfg := writeConfig(t, startFake(t, cliSecret), "limits:\n  connect_timeout: 10s\nrunners:\n  deno: "+deno+"\n  python: "+python+"\n")

			s, listening := timeToListen(t, "--config", cfg, "--listen", "127.0.0.1:0")
			code := s.stopAndWait(t)

			t.Logf("serve listened after %s with limits.connect_timeout of 10s", listening)
			if listening > 2*time.Second {
				t.Errorf("serve listened after %s, want well under limits.connect_timeout of 10s", listening)
			}
			if code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			if got := linesWith(s.stderr, "runner service does not answer; offering its languages"); len(got) != 2 {
				t.Fatalf("start-up warnings = %q, want one for each engine", got)
			}
			for engine, addr := range map[string]string{"deno": deno, "python": python} {
				if !strings.Contains(s.stderr.String(), `"engine":"`+engine+`","address":"`+addr+`"`) {
					t.Errorf("no warning names engine %s at %s:\n%s", engine, addr, s.stderr.String())
				}
			}
		})
	}
}

func TestServeFindsRunnerServicesThatAnswerAtStartWithoutAWarning(t *testing.T) {
	deno := startPongService(t, freeAddress(t), `"typescript","javascript"`)
	python := startPongService(t, freeAddress(t), `"python"`)
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+deno+"\n  python: "+python+"\n")

	s, _ := timeToListen(t, "--config", cfg, "--listen", "127.0.0.1:0")
	code := s.stopAndWait(t)

	if got := linesWith(s.stderr, "does not answer"); len(got) != 0 || code != 0 {
		t.Errorf("code=%d unreachable lines=%q, want 0 and none: both services answered", code, got)
	}
	if !strings.Contains(s.stderr.String(), `"offered":"typescript, javascript, python"`) {
		t.Errorf("the log does not say all three languages are offered:\n%s", s.stderr.String())
	}
}

func TestServeStillExitsThreeWhenALocalEngineIsMissingEvenIfAnotherRunnerServiceIsAway(t *testing.T) {
	withoutPython(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "default_language: python\nlimits:\n  connect_timeout: 500ms\nrunners:\n  deno: "+freeAddress(t)+"\n")

	code, stdout, stderr := runCLI("serve", "--config", cfg)

	if code != 3 || stdout != "" || !strings.Contains(stderr, `default_language "python": python cannot run`) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 3 for the missing local Python runner", code, stdout, stderr)
	}
}

func TestServeStillExitsTwoForARunnerAddressThatIsNotHostAndPort(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: not-an-address\n")

	code, stdout, stderr := runCLI("serve", "--config", cfg)

	if code != 2 || stdout != "" || !strings.Contains(stderr, `runners.deno: "not-an-address" must be "local" or the host:port of a runner service`) {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2 naming runners.deno", code, stdout, stderr)
	}
}

func TestServeStillExitsThreeWhenARunnerServiceAnswersWithOtherLanguagesAtStart(t *testing.T) {
	addr := startPongService(t, freeAddress(t), `"python"`)
	cfg := writeConfig(t, startFake(t, cliSecret), "runners:\n  deno: "+addr+"\n")

	code, stdout, stderr := runCLI("serve", "--config", cfg)

	if code != 3 || stdout != "" || !strings.Contains(stderr, "serves python, not typescript, javascript") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 3: a service that answers wrongly is a configuration error", code, stdout, stderr)
	}
}

func TestServeKeepsAnsweringUnavailableWhileTheServiceServesOtherLanguagesAndLogsItOnce(t *testing.T) {
	addr := freeAddress(t)
	s, _ := serveBeforeTheRunnerService(t, addr)
	session := loopbackClient(t, s)
	startPongService(t, addr, `"python"`)

	first := callTool(t, session, "execute", map[string]any{"code": `return 1;`})
	second := callTool(t, session, "execute", map[string]any{"code": `return 1;`})
	s.stopAndWait(t)

	for name, reply := range map[string]string{"first": first, "second": second} {
		if !strings.Contains(reply, `"type":"unavailable"`) || !strings.Contains(reply, `"retry_after_ms":5000`) {
			t.Errorf("%s reply = %s, want the unavailable reply", name, reply)
		}
	}
	if got := linesWith(s.stderr, "serves other languages than its engine"); len(got) != 1 || !strings.Contains(got[0], `"serves":"python"`) {
		t.Errorf("wrong-language warnings = %q, want one that names what the service serves", got)
	}
}

// startPongService answers every ping at addr with a pong that names languages (the items of a
// JSON list, such as `"python"`) until the test ends. It runs no script.
func startPongService(t *testing.T, addr, languages string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // the listener was closed
			}
			wg.Go(func() { answerPing(conn, languages) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return addr
}

// answerPing reads one line and answers it with a pong.
func answerPing(conn net.Conn, languages string) {
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}
	if _, err := bufio.NewReader(conn).ReadString('\n'); err != nil {
		return
	}
	// Best effort: a client that went away needs no answer.
	_, _ = fmt.Fprintf(conn, "{\"t\":\"pong\",\"languages\":[%s]}\n", languages)
}
