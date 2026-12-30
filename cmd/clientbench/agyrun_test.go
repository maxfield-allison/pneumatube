package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

func TestAgyDryRunPrintsBothArmsWithoutMakingAnOutputDirectory(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "uncreated")
	var commands strings.Builder
	code := run(t.Context(), []string{"run", "--client", "agy", "--models", "fixture", "--pneumatube", "not-a-program",
		"--out", out, "--repeat", "1", "--task-file", writeFixture(t, dir, "tasks.yaml", localTasks)},
		&commands, io.Discard)
	if code != 0 || strings.Count(commands.String(), "\n") != 4 ||
		!strings.Contains(commands.String(), `"--arm","direct"`) ||
		!strings.Contains(commands.String(), `"--arm","pneumatube"`) {
		t.Fatalf("exit=%d commands=%s", code, &commands)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("dry run created the output directory: %v", err)
	}
}

func TestAgyBoxRefusesMissingKeyBeforeDocker(t *testing.T) {
	t.Setenv(agyKeyEnv, "")
	t.Setenv("AGY_BIN", "")
	cmd := exec.CommandContext(t.Context(), "./agy-isolated.sh", "--version")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "GEMINI_API_KEY is required") {
		t.Fatalf("missing key: %v %s", err, out)
	}
}

func TestAgyBoxPassesTheCredentialToDockerOnlyOnStdin(t *testing.T) {
	const marker = "synthetic-stdin-marker"
	dir := t.TempDir()
	docker := writeExecutable(t, dir, "docker", `#!/bin/sh
set -eu
test -z "${GEMINI_API_KEY:-}"
case "$*" in *synthetic-stdin-marker*) exit 3;; esac
shift 2
case "$1:$2" in
  volume:create)
    for last do :; done
    printf '%s\n' "$last";;
  exec:-i)
    input=$(cat)
    test "$input" = synthetic-stdin-marker
    printf '{"response":"%s"}\n' "$input";;
  *) printf 'test-docker-object\n';;
esac
`)
	// The stub only checks Docker's command and input. No daemon or API is called.
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(agyKeyEnv, marker)
	t.Setenv("AGY_BIN", docker)
	t.Setenv("AGY_DENO", docker)
	t.Setenv("AGY_FAKEMCP", docker)
	t.Setenv("AGY_BOX_SUFFIX", "stdin-test")
	cmd := exec.CommandContext(t.Context(), "./agy-isolated.sh", "--arm", "direct",
		"--pneumatube", docker, "--model", "fixture", "--prompt", "question")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), marker) || !strings.Contains(string(out), "[redacted]") {
		t.Fatalf("expected a successful redacted turn, got exit=%v, redacted=%v", err, strings.Contains(string(out), "[redacted]"))
	}
}

func TestAgyBoxKeepsTheAnswerWhenCleanupFails(t *testing.T) {
	dir := t.TempDir()
	docker := writeExecutable(t, dir, "docker", `#!/bin/sh
shift 2
case "$1" in
  exec) printf 'client-version\n';;
  rm) exit 1;;
  *) printf 'test-docker-object\n';;
esac
`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(agyKeyEnv, "synthetic")
	t.Setenv("AGY_BIN", docker)
	t.Setenv("AGY_BOX_SUFFIX", "cleanup-test")
	cmd := exec.CommandContext(t.Context(), "./agy-isolated.sh", "--version")
	var diagnostics strings.Builder
	cmd.Stderr = &diagnostics
	out, err := cmd.Output()
	if err != nil || string(out) != "client-version\n" || !strings.Contains(diagnostics.String(), "Docker rm failed") {
		t.Fatalf("exit=%v answer=%q diagnostics=%q", err, out, diagnostics.String())
	}
}

func TestAgyBenchPausesOnRateLimitAndResumesWithoutLeakingCredential(t *testing.T) {
	const marker = "invented-credential-for-test"
	t.Setenv(agyKeyEnv, marker)
	dir := t.TempDir()
	out := filepath.Join(dir, "results")
	driver := writeExecutable(t, dir, "launcher", `#!/bin/sh
case "$*" in *"$GEMINI_API_KEY"*) exit 3;; esac
if [ "$1" = --version ]; then
  printf 'launcher %s\n' "$GEMINI_API_KEY"
elif [ -f "$(dirname "$0")/rate" ]; then
  printf '{"status":"RATE_LIMITED","response":"%s"}\n' "$GEMINI_API_KEY"
else
  printf '{"status":"SUCCESS","response":"fable %s"}\n' "$GEMINI_API_KEY"
fi
`)
	binary := writeExecutable(t, dir, "pneumatube", "#!/bin/sh\necho fixture-version\n")
	task := writeFixture(t, dir, "tasks.yaml", localTasks)
	rateFlag := writeFixture(t, dir, "rate", "rate limited")
	args := []string{"run", "--client", "agy", "--models", "fixture", "--agy-launcher", driver, "--pneumatube",
		binary, "--out", out, "--repeat", "1", "--arms", "direct", "--task-file", task}
	var diagnostics strings.Builder
	if code := run(t.Context(), args, io.Discard, &diagnostics); code != 0 {
		t.Fatalf("pause returned exit %d: %s", code, &diagnostics)
	}
	path := filepath.Join(out, agyResults)
	results, err := clientbench.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if results.Attempts != 1 || len(results.Runs) != 1 || results.Runs[0].Outcome != clientbench.OutcomeRateLimited ||
		results.Runs[0].Passed || !strings.Contains(diagnostics.String(), "resume") {
		t.Fatalf("rate limit did not pause at one rejected attempt: results=%+v diagnostics=%s", results, &diagnostics)
	}
	if err := os.Remove(rateFlag); err != nil {
		t.Fatal(err)
	}
	if code := run(t.Context(), args, io.Discard, &diagnostics); code != 0 {
		t.Fatalf("resume returned exit %d: %s", code, &diagnostics)
	}
	results, err = clientbench.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if results.Attempts != 3 || len(results.Runs) != 2 || !results.Runs[0].Passed || !results.Runs[1].Passed {
		t.Fatalf("resume did not replace the rate-limited cell and finish: %+v", results)
	}
	for _, file := range []string{path, filepath.Join(out, "raw", "agy-001.json"), filepath.Join(out, results.Runs[0].Raw)} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), marker) {
			t.Errorf("test credential leaked in %s", file)
		}
	}
	if strings.Contains(diagnostics.String(), marker) {
		t.Error("test credential leaked in diagnostics")
	}
}

func writeExecutable(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := writeFixture(t, dir, name, script)
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
