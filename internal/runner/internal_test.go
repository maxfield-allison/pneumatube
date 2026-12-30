package runner

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

func TestLimitsDefaultsFillEveryZeroField(t *testing.T) {
	t.Parallel()

	got := Limits{}.WithDefaults()

	want := Limits{
		WallTime: 10 * time.Second, CallTimeout: 5 * time.Second, MaxCalls: 50, MaxParallelCalls: 8,
		MaxCodeBytes: 65536, MaxResultBytes: 32768, MaxLogBytes: 16384, MaxHeapMiB: 256,
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
}

func TestLimitsKeepExplicitValues(t *testing.T) {
	t.Parallel()
	set := Limits{WallTime: time.Second, CallTimeout: time.Second, MaxCalls: 1, MaxParallelCalls: 1, MaxCodeBytes: 1, MaxResultBytes: 1, MaxLogBytes: 1, MaxHeapMiB: 1}

	got := set.WithDefaults()

	if got != set {
		t.Fatalf("limits = %+v, want %+v unchanged", got, set)
	}
}

func TestFrameReaderKeepsOnlyFramesWithTheRightNonce(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		`{"n":"secret","t":"log","x":"first"}`,
		`{"n":"wrong","t":"done","result":"\"forged\""}`,
		`{"t":"done","result":"\"forged\""}`,
		`not json`,
		``,
		`{"n":"secret","t":"log","x":"second"}`,
		strings.Repeat("x", 300),
		`{"n":"secret","t":"log","x":"third"}`,
		`{"n":"secret","t":"log","x":"fourth"}`, // no trailing newline
	}, "\n")
	var ignored atomic.Int64
	fr := newFrameReader(strings.NewReader(input), "secret", 200, &ignored)

	var got []string
	for {
		f, err := fr.next()
		if err != nil {
			break
		}
		got = append(got, f.Text)
	}

	if strings.Join(got, ",") != "first,second,third,fourth" {
		t.Fatalf("frames = %q, want first,second,third,fourth", got)
	}
	if ignored.Load() != 4 {
		t.Fatalf("ignored = %d, want 4 (wrong nonce, no nonce, not json, over-long)", ignored.Load())
	}
}

func TestTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep is not installed")
	}
	denoPath, err := LocateDeno()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("deno is required in CI: %v", err)
		}
		t.Skipf("deno not found, skipping: %v", err)
	}
	sup, err := New(Config{Engines: []Engine{EngineDeno}, DenoPath: denoPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sup.Close() })

	res, err := sup.Execute(t.Context(), Request{Language: TypeScript, Code: `while (true) {}`, Limits: Limits{WallTime: 500 * time.Millisecond}})

	if err != nil || res.Error == nil || res.Error.Type != ErrTypeTimeout {
		t.Fatalf("res=%+v err=%v, want a timeout", res.Error, err)
	}
	// pgrep exits 1 when nothing matches: no process still runs this supervisor's runner program.
	out, pgrepErr := exec.CommandContext(t.Context(), "pgrep", "-f", filepath.Join(sup.dir, denoRunnerFile)).CombinedOutput() //nolint:gosec // fixed program, path built by the test
	if pgrepErr == nil {
		t.Fatalf("processes still running after the deadline: %s", out)
	}
}

func TestLocateDenoIgnoresWorkingDirectoryTools(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module example\n", 0o644)
	writeFile(t, filepath.Join(repo, ".tools", "deno"), "", 0o755)
	envDeno := filepath.Join(t.TempDir(), "deno-from-env")
	writeFile(t, envDeno, "", 0o755)
	pathDir := t.TempDir()
	pathDeno := filepath.Join(pathDir, "deno")
	writeFile(t, pathDeno, "", 0o755)
	t.Chdir(repo)
	t.Setenv(DenoEnvVar, envDeno)
	t.Setenv("PATH", pathDir)

	if got, err := LocateDeno(); err != nil || got != envDeno {
		t.Errorf("with the variable: got %q, %v; want %q", got, err, envDeno)
	}
	t.Setenv(DenoEnvVar, "")
	if got, err := LocateDeno(); err != nil || got != pathDeno {
		t.Errorf("without the variable: got %q, %v; want %q", got, err, pathDeno)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := LocateDeno(); !errors.Is(err, ErrDenoNotFound) || !strings.Contains(err.Error(), DenoEnvVar) {
		t.Errorf("with no trusted source: err = %v, want ErrDenoNotFound naming %s", err, DenoEnvVar)
	}
}

func TestLocatePythonIgnoresWorkingDirectoryTools(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module example\n", 0o644)
	writeFile(t, filepath.Join(repo, ".tools", "monty-venv", "bin", "python"), "", 0o755)
	envPython := filepath.Join(t.TempDir(), "python-from-env")
	writeFile(t, envPython, "", 0o755)
	t.Chdir(repo)
	t.Setenv(PythonEnvVar, envPython)
	t.Setenv("PATH", t.TempDir())

	if got, err := LocatePython(); err != nil || got != envPython {
		t.Errorf("with the variable: got %q, %v; want %q", got, err, envPython)
	}
	t.Setenv(PythonEnvVar, "")
	if _, err := LocatePython(); !errors.Is(err, ErrPythonNotFound) || !strings.Contains(err.Error(), PythonEnvVar) {
		t.Errorf("with no trusted source: err = %v, want ErrPythonNotFound naming %s", err, PythonEnvVar)
	}
}

func TestPythonDiscoversTheInterpreterAndWorkerOnPath(t *testing.T) {
	pathDir := t.TempDir()
	python := filepath.Join(pathDir, "python3")
	writeFile(t, python, "#!/bin/sh\nprintf '1.7.0\\n'\n", 0o755)
	writeFile(t, filepath.Join(pathDir, "monty"), "", 0o755)
	t.Setenv(PythonEnvVar, "")
	t.Setenv(MontyEnvVar, "")
	t.Setenv("PATH", pathDir)

	if got, err := LocatePython(); err != nil || got != python {
		t.Fatalf("LocatePython = %q, %v, want %q", got, err, python)
	}
	if env := pythonEnv(); !slices.Contains(env, "PATH="+pathDir) {
		t.Errorf("runner environment = %v, want the directory containing the worker", env)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// fakeDeno writes an executable that prints a Deno version and then runs body for any other call.
func fakeDeno(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deno")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'deno 2.9.8 (fake)'; exit 0; fi\n" + body + "\n"
	writeFile(t, path, script, 0o755)
	return path
}

func TestReportsRunnerDiedWithTheExitStatusWhenTheRunnerExitsAtOnce(t *testing.T) {
	t.Parallel()
	sup, err := New(Config{Engines: []Engine{EngineDeno}, DenoPath: fakeDeno(t, "exit 7")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sup.Close() })

	res, err := sup.Execute(t.Context(), Request{Language: TypeScript, Code: "return 1;"})

	if err != nil || res.Error == nil || res.Error.Type != ErrTypeRunnerDied || !strings.Contains(res.Error.Message, "exited with status 7") {
		t.Fatalf("res.Error=%+v err=%v, want runner_died with exit status 7", res.Error, err)
	}
}

func TestReportsRunnerDiedWhenTheRunnerNeverBecomesReady(t *testing.T) {
	t.Parallel()
	sup, err := New(Config{Engines: []Engine{EngineDeno}, DenoPath: fakeDeno(t, "sleep 30")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = sup.Close() })
	sup.startupTimeout = 300 * time.Millisecond

	res, err := sup.Execute(t.Context(), Request{Language: TypeScript, Code: "return 1;"})

	if err != nil || res.Error == nil || res.Error.Type != ErrTypeRunnerDied || !strings.Contains(res.Error.Message, "did not start within 300ms") {
		t.Fatalf("res.Error=%+v err=%v, want runner_died naming the startup timeout", res.Error, err)
	}
}

func TestReturnsAGoErrorWhenDenoCannotBeRun(t *testing.T) {
	t.Parallel()

	_, err := New(Config{Engines: []Engine{EngineDeno}, DenoPath: filepath.Join(t.TempDir(), "absent")})

	if err == nil {
		t.Fatal("New succeeded with a missing Deno binary, want an error")
	}
}

// A return frame omits the optional guidance fields when the call has no guidance.
func TestRetFrameIsUnchangedForACallWithNoGuidance(t *testing.T) {
	t.Parallel()

	failed, err := json.Marshal(newRet(3, nil, errors.New("upstream said 503")))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := json.Marshal(newRet(4, json.RawMessage(`{"n":1}`), nil))
	if err != nil {
		t.Fatal(err)
	}

	if want := `{"t":"ret","id":3,"ok":false,"error":"upstream said 503"}`; string(failed) != want {
		t.Errorf("failed frame = %s, want %s", failed, want)
	}
	if want := `{"t":"ret","id":4,"ok":true,"value":{"n":1}}`; string(ok) != want {
		t.Errorf("ok frame = %s, want %s", ok, want)
	}
}

func TestRetFrameCarriesTheGuidanceOfAFailedCall(t *testing.T) {
	t.Parallel()
	failure := guidance.Wrap(errors.New("echo: the upstream is unavailable"),
		guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250})

	got, err := json.Marshal(newRet(3, nil, failure))

	if err != nil {
		t.Fatal(err)
	}
	if want := `{"t":"ret","id":3,"ok":false,"error":"echo: the upstream is unavailable","kind":"unavailable","retry":"later","retryAfterMs":250}`; string(got) != want {
		t.Errorf("frame = %s, want %s", got, want)
	}
}
