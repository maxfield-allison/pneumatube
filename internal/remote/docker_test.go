package remote_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// These tests build the runner, Python runner, dispatcher and fake upstream images and run them with
// Docker. They are skipped unless PNEUMATUBE_DOCKER_TESTS=1 and the Docker daemon answers.
//
// Everything they create carries a suffix: PNEUMATUBE_DOCKER_TEST_SUFFIX, or a random one for
// containers and networks and "test" for image tags. They remove their containers and network
// and leave the images (pneumatube-runner, pneumatube-runner-python, pneumatube-dispatcher and
// pneumatube-fake-upstream, each tagged with the suffix), so a rerun reuses the build cache. The
// compose test runs under the project "pneumatube-smoke-<suffix>".
//
// PNEUMATUBE_DOCKER_RUNTIME names another container runtime for the runner (for example runsc).
// PNEUMATUBE_DOCKER_MEASURE=1 also runs the latency measurement.
const (
	dockerTestsEnv   = "PNEUMATUBE_DOCKER_TESTS"
	dockerSuffixEnv  = "PNEUMATUBE_DOCKER_TEST_SUFFIX"
	dockerRuntimeEnv = "PNEUMATUBE_DOCKER_RUNTIME"
	dockerMeasureEnv = "PNEUMATUBE_DOCKER_MEASURE"

	imageBuildTimeout = 20 * time.Minute
	commandTimeout    = 2 * time.Minute
	runnerPort        = "7600"
	runnerAlias       = "runner"
	pythonRunnerAlias = "runner-python"
	measuredRuns      = 25
)

// containerFixture is a running TypeScript and JavaScript runner container and a running Python
// runner container on a network with no route out.
type containerFixture struct {
	dispatcherImage  string
	runnerKey        string
	network          string
	runnerName       string
	runnerIP         string
	pythonRunnerName string
	pythonRunnerIP   string
}

// dockerCmd runs the docker CLI and returns stdout and stderr separately.
func dockerCmd(ctx context.Context, stdin string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	err = cmd.Run()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errOut.String()), err
}

// mustDocker runs the docker CLI and fails the test with its output when it fails.
func mustDocker(t *testing.T, timeout time.Duration, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stdout, stderr, err := dockerCmd(ctx, "", args...)
	if err != nil {
		t.Fatalf("docker %s: %v\n%s\n%s", strings.Join(args, " "), err, stdout, stderr)
	}
	return stdout
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// requireDocker skips the test unless the container tests are enabled and the Docker daemon
// answers. It returns the suffix that names every container, network and project the test
// creates, and the tag of the images it builds.
func requireDocker(t *testing.T) (suffix, tag string) {
	t.Helper()
	if os.Getenv(dockerTestsEnv) != "1" {
		t.Skipf("set %s=1 to build the images and run the container tests", dockerTestsEnv)
	}
	infoCtx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, stderr, err := dockerCmd(infoCtx, "", "info", "--format", "{{.ServerVersion}}"); err != nil {
		t.Skipf("the Docker daemon does not answer: %v %s", err, stderr)
	}
	suffix, tag = os.Getenv(dockerSuffixEnv), os.Getenv(dockerSuffixEnv)
	if suffix == "" {
		random := make([]byte, 4)
		if _, err := rand.Read(random); err != nil {
			t.Fatalf("rand: %v", err)
		}
		suffix, tag = hex.EncodeToString(random), "test"
	}
	return suffix, tag
}

// startContainerFixture builds the three images, creates an internal network and starts both
// runners on it with the isolation settings of the compose example. It skips the test when Docker is not enabled.
func startContainerFixture(t *testing.T) *containerFixture {
	t.Helper()
	suffix, tag := requireDocker(t)
	root := moduleRoot(t)
	runnerImage, pythonImage, dispatcherImage := "pneumatube-runner:"+tag, "pneumatube-runner-python:"+tag, "pneumatube-dispatcher:"+tag
	mustDocker(t, imageBuildTimeout, "build", "--quiet", "--target", "runner", "--tag", runnerImage, root)
	mustDocker(t, imageBuildTimeout, "build", "--quiet", "--target", "runner-python", "--tag", pythonImage, root)
	mustDocker(t, imageBuildTimeout, "build", "--quiet", "--target", "dispatcher", "--tag", dispatcherImage, root)

	var random [32]byte
	_, _ = rand.Read(random[:])
	f := &containerFixture{
		runnerKey:        hex.EncodeToString(random[:]),
		dispatcherImage:  dispatcherImage,
		network:          "pneumatube-test-" + suffix,
		runnerName:       "pneumatube-test-runner-" + suffix,
		pythonRunnerName: "pneumatube-test-runner-python-" + suffix,
	}
	t.Setenv(config.RunnerSecretEnv, f.runnerKey)
	mustDocker(t, commandTimeout, "network", "create", "--internal", f.network)
	t.Cleanup(func() { removeNetwork(t, f.network) })
	if got := mustDocker(t, commandTimeout, "network", "inspect", "--format", "{{.Internal}}", f.network); got != "true" {
		t.Fatalf("network %s internal = %q, want true", f.network, got)
	}

	f.runnerIP = f.startRunner(t, runnerImage, f.runnerName, runnerAlias)
	f.pythonRunnerIP = f.startRunner(t, pythonImage, f.pythonRunnerName, pythonRunnerAlias)
	return f
}

// startRunner starts a runner container from image on the fixture's network with the same
// isolation as deploy/compose/docker-compose.yml, waits until it answers its health check and
// returns its address on the network. The container is removed when the test ends.
func (f *containerFixture) startRunner(t *testing.T, image, name, alias string) string {
	t.Helper()
	args := []string{
		"run", "--detach", "--env", config.RunnerSecretEnv + "=" + f.runnerKey, "--name", name, "--network", f.network, "--network-alias", alias,
		"--init", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--memory", "1536m", "--memory-swap", "1536m", "--pids-limit", "128",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m,uid=65532,gid=65532,mode=0700",
	}
	if runtime := os.Getenv(dockerRuntimeEnv); runtime != "" {
		args = append(args, "--runtime", runtime)
	}
	mustDocker(t, commandTimeout, append(args, image)...)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _, _ := dockerCmd(context.Background(), "", "logs", name)
			t.Logf("container %s log:\n%s", name, logs)
		}
		removeContainer(t, name)
	})
	waitUntilReady(t, name)
	return mustDocker(t, commandTimeout, "inspect", "--format",
		fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, f.network), name)
}

func removeContainer(t *testing.T, name string) {
	t.Helper()
	if _, stderr, err := dockerCmd(context.Background(), "", "rm", "--force", name); err != nil {
		t.Errorf("removing container %s: %v %s", name, err, stderr)
	}
}

func removeNetwork(t *testing.T, name string) {
	t.Helper()
	if _, stderr, err := dockerCmd(context.Background(), "", "network", "rm", name); err != nil {
		t.Errorf("removing network %s: %v %s", name, err, stderr)
	}
}

// waitUntilReady runs the image's own health-check command until the service answers.
func waitUntilReady(t *testing.T, container string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, stderr, err := dockerCmd(ctx, "", "exec", container, "/usr/local/bin/pneumatube", "runner", "--probe", "127.0.0.1:"+runnerPort)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runner did not answer its health check: %v %s", err, stderr)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// runDispatcher runs `pneumatube run` against the TypeScript and JavaScript runner in a
// dispatcher container on the internal network, with dir mounted read-only at /work, and decodes
// the result it prints.
func (f *containerFixture) runDispatcher(t *testing.T, dir string, args ...string) runner.Result {
	t.Helper()
	return f.runDispatcherAt(t, runnerAlias, dir, args...)
}

// runDispatcherAt is runDispatcher against the runner container with the given network alias.
func (f *containerFixture) runDispatcherAt(t *testing.T, alias, dir string, args ...string) runner.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	cmdArgs := append([]string{
		"run", "--rm", "--env", config.RunnerSecretEnv + "=" + f.runnerKey, "--network", f.network, "--read-only", "--cap-drop", "ALL",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--volume", dir + ":/work:ro", f.dispatcherImage,
		"run", "--runner", alias + ":" + runnerPort,
	}, args...)
	stdout, stderr, err := dockerCmd(ctx, "", cmdArgs...)
	// Exit code 1 means the script ran and failed; its result is still printed.
	var exitErr *exec.ExitError
	if scriptFailed := errors.As(err, &exitErr) && exitErr.ExitCode() == 1; err != nil && !scriptFailed {
		t.Fatalf("dispatcher container: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	var res runner.Result
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("the dispatcher printed %q, which is not a result: %v", stdout, err)
	}
	return res
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the dispatcher container's user must read it
		t.Fatalf("Chmod: %v", err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil { //nolint:gosec // read by the container's user
			t.Fatalf("WriteFile: %v", err)
		}
	}
	return dir
}

func TestContainerRunner(t *testing.T) {
	f := startContainerFixture(t)

	t.Run("a script runs end to end through the container", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"tools.json": `{"list_issues": [{"id": 1, "state": "opened"}, {"id": 2, "state": "closed"}]}`,
			"script.ts":  `const issues: { state: string }[] = await list_issues({}); console.log("counted"); return issues.filter((i) => i.state === "opened").length;`,
		})

		res := f.runDispatcher(t, dir, "--language", "typescript", "--fixture", "/work/tools.json", "/work/script.ts")

		if !res.OK || string(res.Value) != "1" {
			t.Fatalf("ok=%v result=%s error=%+v, want ok with result 1", res.OK, res.Value, res.Error)
		}
		if len(res.Calls) != 1 || res.Calls[0].Name != "list_issues" || len(res.Logs) != 1 {
			t.Fatalf("calls=%+v logs=%q, want one list_issues call and one log line", res.Calls, res.Logs)
		}
	})

	t.Run("a network fetch from the script fails", func(t *testing.T) {
		// 192.0.2.1 is reserved for documentation, so nothing answers there even without isolation.
		dir := writeFiles(t, map[string]string{"script.js": `
			const out = {};
			for (const [label, url] of [["address", "http://192.0.2.1/"], ["name", "http://example.invalid/"]]) {
				try { await fetch(url); out[label] = "reached"; } catch (e) { out[label] = e.name; }
			}
			return out;`})

		res := f.runDispatcher(t, dir, "--language", "javascript", "/work/script.js")

		if !res.OK {
			t.Fatalf("the script itself failed: %+v", res.Error)
		}
		var got map[string]string
		if err := json.Unmarshal(res.Value, &got); err != nil {
			t.Fatalf("result %s: %v", res.Value, err)
		}
		for label, outcome := range got {
			if outcome != "NotCapable" && outcome != "PermissionDenied" {
				t.Errorf("fetch by %s ended with %q, want a permission error", label, outcome)
			}
		}
		if len(got) != 2 {
			t.Errorf("got %v, want an outcome for both fetches", got)
		}
	})

	t.Run("the runner container cannot reach an outside address", func(t *testing.T) {
		// Deno is given network permission here, so only the container's network can refuse. The
		// loopback connection shows the same code connects where a route exists.
		const probe = `
			const attempt = (p) => Promise.race([p.then(() => "connected"), new Promise((r) => setTimeout(() => r("no answer in 5s"), 5000))]).catch((e) => e.name);
			const listener = Deno.listen({ hostname: "127.0.0.1", port: 0 });
			const out = {};
			out.loopback = await attempt(Deno.connect({ hostname: "127.0.0.1", port: listener.addr.port }).then((c) => c.close()));
			listener.close();
			out.outside = await attempt(Deno.connect({ hostname: "192.0.2.1", port: 80 }).then((c) => c.close()));
			out.dns = await attempt(Deno.resolveDns("example.com", "A").then((r) => { if (!r.length) throw new Error("none"); }));
			console.log(JSON.stringify(out));`
		ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
		defer cancel()

		stdout, stderr, err := dockerCmd(ctx, "", "exec", f.runnerName, "/usr/local/bin/deno", "eval", "--allow-net", probe)

		if err != nil {
			t.Fatalf("deno eval in the runner container: %v\n%s\n%s", err, stdout, stderr)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("probe printed %q: %v", stdout, err)
		}
		t.Logf("outside attempts: %v", got)
		if got["loopback"] != "connected" {
			t.Errorf("loopback = %q, want connected: the probe is not exercising the network", got["loopback"])
		}
		if got["outside"] == "connected" || got["dns"] == "connected" {
			t.Errorf("the runner container reached the outside: %v", got)
		}
	})
}

func TestContainerPythonRunner(t *testing.T) {
	f := startContainerFixture(t)

	t.Run("a python script runs end to end through the container", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"tools.json": `{"list_issues": [{"id": 1, "state": "opened"}, {"id": 2, "state": "closed"}]}`,
			"script.py":  "issues = await list_issues(state=\"opened\")\nprint(\"counted\")\nlen([i for i in issues if i[\"state\"] == \"opened\"])\n",
		})

		res := f.runDispatcherAt(t, pythonRunnerAlias, dir, "--language", "python", "--fixture", "/work/tools.json", "/work/script.py")

		if !res.OK || string(res.Value) != "1" {
			t.Fatalf("ok=%v result=%s error=%+v, want ok with result 1", res.OK, res.Value, res.Error)
		}
		if len(res.Calls) != 1 || res.Calls[0].Name != "list_issues" || len(res.Logs) != 1 || res.Logs[0] != "counted" {
			t.Fatalf("calls=%+v logs=%q, want one list_issues call and the log line counted", res.Calls, res.Logs)
		}
	})

	t.Run("a python script cannot use the network, a process or the file system", func(t *testing.T) {
		tests := []struct {
			name, code, wantType string
		}{
			{"network", "import socket\nsocket.socket()", "unsupported_feature"},
			{"process", "import subprocess\nsubprocess.run(['id'])", "unsupported_feature"},
			{"file", "import pathlib\npathlib.Path('/etc/passwd').read_text()", "PermissionError"},
			{"environment", "import os\nos.getenv('PATH')", "RuntimeError"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				dir := writeFiles(t, map[string]string{"script.py": tt.code})

				res := f.runDispatcherAt(t, pythonRunnerAlias, dir, "--language", "python", "/work/script.py")

				if res.OK || res.Error == nil || res.Error.Type != tt.wantType {
					t.Fatalf("ok=%v error=%+v result=%s, want a %s failure", res.OK, res.Error, res.Value, tt.wantType)
				}
			})
		}
	})

	t.Run("the python runner container cannot reach an outside address", func(t *testing.T) {
		// This runs Python itself in the container, outside the sandbox, so only the container's
		// network can refuse. The loopback connection shows the same code connects where a route exists.
		const probe = `
import json, socket
def attempt(host, port):
    try:
        socket.create_connection((host, port), timeout=5).close()
        return "connected"
    except OSError as e:
        return type(e).__name__
listener = socket.socket()
listener.bind(("127.0.0.1", 0))
listener.listen()
out = {"loopback": attempt("127.0.0.1", listener.getsockname()[1]), "outside": attempt("192.0.2.1", 80), "dns": attempt("example.com", 80)}
print(json.dumps(out))`
		ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
		defer cancel()

		stdout, stderr, err := dockerCmd(ctx, "", "exec", f.pythonRunnerName, "/usr/bin/python3", "-I", "-c", probe)

		if err != nil {
			t.Fatalf("python in the runner container: %v\n%s\n%s", err, stdout, stderr)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("probe printed %q: %v", stdout, err)
		}
		t.Logf("outside attempts: %v", got)
		if got["loopback"] != "connected" {
			t.Errorf("loopback = %q, want connected: the probe is not exercising the network", got["loopback"])
		}
		if got["outside"] == "connected" || got["dns"] == "connected" {
			t.Errorf("the python runner container reached the outside: %v", got)
		}
	})
}

// TestContainerRunnerLatency reports the time of one execution through the container, beside the
// same script in a local process. It makes no assertion about speed, since that depends on the
// machine and the container runtime.
func TestContainerRunnerLatency(t *testing.T) {
	if os.Getenv(dockerMeasureEnv) != "1" {
		t.Skipf("set %s=1 to measure latency", dockerMeasureEnv)
	}
	local := newSupervisor(t)
	f := startContainerFixture(t)
	client, err := remote.NewClient(remote.ClientConfig{Addr: f.runnerIP + ":" + runnerPort, Secret: secret.New(f.runnerKey)})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(t.Context()); errors.Is(err, remote.ErrUnavailable) {
		t.Skipf("the host cannot reach the container at %s (some Docker setups hide container addresses): %v", f.runnerIP, err)
	}
	runtime := cmp.Or(os.Getenv(dockerRuntimeEnv), "default")
	measure(t, "typescript, container, runtime "+runtime, client, runner.TypeScript, "return 1;")
	measure(t, "typescript, local process", local, runner.TypeScript, "return 1;")
	measure(t, "python, container, runtime "+runtime, newClient(t, f.pythonRunnerIP+":"+runnerPort), runner.Python, "1")
	if python, err := runner.LocatePython(); err == nil {
		pythonLocal, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EnginePython}, PythonPath: python})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = pythonLocal.Close() })
		measure(t, "python, local process", pythonLocal, runner.Python, "1")
	}
}

// measure runs a trivial script measuredRuns times after one warm-up and logs the distribution.
func measure(t *testing.T, label string, exec runner.Executor, language runner.Language, code string) {
	t.Helper()
	run := func() (time.Duration, runner.Result) {
		start := time.Now()
		res, err := exec.Execute(t.Context(), runner.Request{Language: language, Code: code})
		took := time.Since(start)
		if err != nil || !res.OK {
			t.Fatalf("Execute: %v, result %+v", err, res.Error)
		}
		return took, res
	}
	first, firstRes := run()
	took := make([]time.Duration, measuredRuns)
	startup := make([]float64, measuredRuns)
	for i := range took {
		var res runner.Result
		took[i], res = run()
		startup[i] = res.StartupMS
	}
	slices.Sort(took)
	slices.Sort(startup)
	t.Logf("%s: first run %s (runner startup %.0f ms); then %d runs: min %s, median %s, p95 %s, max %s; runner startup median %.0f ms",
		label, first.Round(time.Millisecond), firstRes.StartupMS, measuredRuns, took[0].Round(time.Millisecond),
		took[measuredRuns/2].Round(time.Millisecond), took[measuredRuns*95/100].Round(time.Millisecond),
		took[measuredRuns-1].Round(time.Millisecond), startup[measuredRuns/2])
}
