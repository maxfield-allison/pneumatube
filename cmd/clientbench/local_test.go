package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/bench"
	"github.com/maxfield-allison/pneumatube/internal/clientbench"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const localQuestion = "Which invented word goes in the receipt?"
const localTasks = "tasks:\n  - id: invented\n    prompt: " + localQuestion + "\n    expect: {contains: [fable]}\n"

func TestProfileOnlyRunsTheProfiledCodeMode(t *testing.T) {
	profile := writeFixture(t, t.TempDir(), "profile.yaml", "server:\n  status_tool: true\n")
	args := []string{"--client", "local", "--models", "m", "--pneumatube", "p", "--out", "o",
		"--endpoint", "http://127.0.0.1:1/v1", "--profile-only"}
	if _, err := parseOptions(args, io.Discard); err == nil {
		t.Fatal("--profile-only needs a profile")
	}
	opts, err := parseOptions(append(args, "--pneumatube-profile-file", profile), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	variants, err := opts.localVariants()
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) != 1 || variants[0].name != "profile" || !slices.Equal(variants[0].modes, []bench.Mode{bench.ModeCodeTypeScript}) {
		t.Errorf("want only the profiled TypeScript arm, got %+v", variants)
	}
}

func writeFixture(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type observedRequest struct {
	Model    string
	Messages []bench.Message
	Tools    []struct {
		Function struct {
			Name string
		}
	}
}

func (r observedRequest) hasTool(name string) bool {
	return slices.ContainsFunc(r.Tools, func(t struct{ Function struct{ Name string } }) bool {
		return t.Function.Name == name
	})
}

func TestLocalBenchmarkOffersTheWholeFixtureAndMeasuresProfileAndInstructions(t *testing.T) {
	t.Setenv(runner.DenoEnvVar, denotest.Require(t))
	dir := t.TempDir()
	binary := filepath.Join(dir, "pneumatube")
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-ldflags", "-X github.com/maxfield-allison/pneumatube/internal/version.Version=fixture-build", "-o", binary, "../pneumatube")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the benchmark binary: %v\n%s", err, output)
	}
	t.Setenv("PNEUMATUBE_UPSTREAM_URL_FILE", filepath.Join(dir, "missing-url"))
	t.Setenv("PNEUMATUBE_SERVER_TOKEN_FILE", filepath.Join(dir, "missing-token"))
	t.Run("client server uses the fixture despite ambient configuration", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		servers, err := startServers(ctx, binary, t.TempDir(), upstreamSize{}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer servers.stop()
	})

	taskFile := writeFixture(t, dir, "tasks.yaml", localTasks)
	libraryDir := t.TempDir()
	profile := writeFixture(t, libraryDir, "profile.yaml", "server:\n  status_tool: true\n  instructions: |\n    Invented initialization marker.\n\n    {saved_scripts}\nscript_library_file: library.json\n")
	const script = "return {word: 'fable'};\n"
	writeFixture(t, libraryDir, "word.ts", script)
	library := writeFixture(t, libraryDir, "library.json", fmt.Sprintf(`{
		"version":1,
		"scripts":[{"name":"script_word","description":"Find the receipt word.","owner":"Fixture",
			"source":"word.ts","sha256":%q,"functions":["get_alert"],
			"input_schema":{"type":"object","properties":{}},
			"output_schema":{"type":"object","properties":{"word":{"type":"string"}}}}]
	}`, digestBytes([]byte(script))))
	requests := make(chan observedRequest, 32)
	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request observedRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		select {
		case requests <- request:
		default:
			t.Error("too many completion requests")
		}
		w.Header().Set("Content-Type", "application/json")
		choice := `{"content":"fable"}`
		switch {
		case len(request.Messages) != 2:
			// A tool's result must make it back to the stand-in before it answers.
			if !strings.Contains(request.Messages[len(request.Messages)-1].Content, `"result":{"word":"fable"}`) {
				t.Errorf("unexpected execute result: %v", request.Messages[len(request.Messages)-1])
			}
		case request.hasTool("status"):
			choice = toolChoice(t, `{"script":"script_word","arguments":{}}`)
		case strings.Contains(request.Messages[0].Content, "short python script"):
			choice = toolChoice(t, `{"code":"{'word': 'fable'}"}`)
		}
		fmt.Fprintf(w, `{"choices":[{"message":%s,"finish_reason":"stop"}]}`, choice)
	}))
	defer chat.Close()

	runLocalCLI := func(t *testing.T, flags ...string) (*clientbench.File, string) {
		t.Helper()
		t.Cleanup(func() {
			for len(requests) > 0 {
				<-requests
			}
		})
		out := t.TempDir()
		args := []string{"run", "--client", "local", "--pneumatube", binary, "--endpoint", chat.URL,
			"--out", out, "--models", "fixture-model", "--repeat", "1", "--task-file", taskFile}
		var stderr bytes.Buffer
		if code := run(t.Context(), append(args, flags...), io.Discard, &stderr); code != 0 {
			t.Fatalf("clientbench exited %d: %s", code, stderr.String())
		}
		file, err := clientbench.Load(filepath.Join(out, "local.json"))
		if err != nil {
			t.Fatal(err)
		}
		return file, stderr.String()
	}

	t.Run("30 and 370 with a profile adding status and a saved script", func(t *testing.T) {
		file, _ := runLocalCLI(t, "--extra-tools", "0,340", "--plain-max-tools", "370",
			"--pneumatube-profile-file", profile, "--arm-label", "saved")
		if len(file.Runs) != 12 || len(requests) != 16 {
			t.Fatalf("got %d runs and %d requests", len(file.Runs), len(requests))
		}
		for _, run := range file.Runs {
			offered := map[string]int{"direct": 30 + run.ExtraTools, "pneumatube": 3, "saved": 4}[run.Arm]
			if !run.Passed || run.Model != "fixture-model" || run.Task != "invented" || run.BuildVersion != "fixture-build" ||
				run.OfferedTools != offered || run.VisibleTools == nil || *run.VisibleTools != 30+run.ExtraTools ||
				len(run.SettingsDigest) != 64 || run.ServerInstructions == nil || *run.ServerInstructions != (run.Arm != "direct") {
				t.Errorf("unexpected result: %+v", run)
			}
		}
		seen := map[int]int{}
		for range 16 {
			request := <-requests
			if request.Model != "fixture-model" || request.Messages[1].Content != localQuestion {
				t.Errorf("unexpected model or task: %s %s", request.Model, request.Messages[1].Content)
			}
			prompt := request.Messages[0].Content
			count := len(request.Tools)
			seen[count]++
			if request.hasTool("status") && (!strings.Contains(prompt, "Invented initialization marker.") || !strings.Contains(prompt, "script_word")) {
				t.Errorf("profile initialize instructions missing from %q", prompt)
			}
			if count == 3 && !strings.Contains(prompt, "Decide again at the second read.") {
				t.Errorf("default initialize instructions missing from %q", prompt)
			}
		}
		if seen[30] != 2 || seen[370] != 2 || seen[3] != 4 || seen[4] != 8 {
			t.Errorf("unexpected tool counts on the wire: %v", seen)
		}
		var table bytes.Buffer
		file.WriteTable(&table)
		if !strings.Contains(table.String(), "correct (direct / pneumatube / saved)") {
			t.Error("table is missing the saved arm")
		}
	})

	t.Run("64 cap is visible and instructions can be disabled", func(t *testing.T) {
		file, stderr := runLocalCLI(t, "--extra-tools", "340", "--no-server-instructions")
		if len(file.Runs) != 4 || len(requests) != 4 || !strings.Contains(stderr, "plain offers 64 of 370 visible tools") {
			t.Fatalf("got %d runs and %d requests, stderr=%q", len(file.Runs), len(requests), stderr)
		}
		for _, run := range file.Runs {
			request := <-requests
			if run.ServerInstructions == nil || *run.ServerInstructions || strings.Contains(request.Messages[0].Content, "Decide again at the second read.") {
				t.Errorf("instructions were enabled for %s", run.Arm)
			}
			if run.Arm == "direct" && (run.OfferedTools != 64 || len(request.Tools) != 64) {
				t.Errorf("recorded %d tools and sent %d, want 64", run.OfferedTools, len(request.Tools))
			}
		}
	})

	t.Run("library flag applies to the separate arm", func(t *testing.T) {
		file, _ := runLocalCLI(t, "--modes", "code-typescript", "--script-library-file", library)
		if len(file.Runs) != 4 || len(requests) != 4 {
			t.Fatalf("got %d runs and %d requests", len(file.Runs), len(requests))
		}
		for _, run := range file.Runs {
			request := <-requests
			if strings.Contains(request.Messages[0].Content, "script_word") != (run.Arm == "profiled") {
				t.Errorf("unexpected saved-script instruction for %s", run.Arm)
			}
		}
	})

	t.Run("Python arm executes Python", func(t *testing.T) {
		t.Setenv(runner.PythonEnvVar, pythontest.Require(t))
		file, _ := runLocalCLI(t, "--modes", "code-python")
		if len(file.Runs) != 2 || len(requests) != 4 {
			t.Fatalf("got %d runs and %d requests", len(file.Runs), len(requests))
		}
		for _, run := range file.Runs {
			if run.Arm != "code-python" || !run.Passed || run.ToolCalls == nil || *run.ToolCalls != 1 {
				t.Errorf("unexpected Python result: %+v", run)
			}
		}
	})
}

func toolChoice(t *testing.T, args string) string {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Error(err)
	}
	return fmt.Sprintf(`{"tool_calls":[{"id":"e1","type":"function","function":{"name":"execute","arguments":%s}}]}`, data)
}

func TestCodexNativeShellDryRunUsesTheNamedSuiteAndKeepsTheShell(t *testing.T) {
	dir := t.TempDir()
	taskFile := writeFixture(t, dir, "tasks.yaml", localTasks)
	var out, stderr bytes.Buffer
	code := run(t.Context(), []string{"run", "--client", "codex", "--codex-native-shell", "--models", "fixture-model",
		"--out", dir, "--pneumatube", "unused", "--task-file", taskFile, "--only", "invented"}, &out, &stderr)
	if code != 0 {
		t.Fatalf("Codex dry run exited %d: %s", code, stderr.String())
	}
	var args []string
	if err := json.NewDecoder(&out).Decode(&args); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if args[len(args)-1] != localQuestion || strings.Contains(joined, "--disable shell_tool") ||
		strings.Contains(joined, "--disable unified_exec") || !strings.Contains(joined, `"/codex"="deny"`) ||
		!slices.Contains(args, "--ignore-user-config") || !slices.Contains(args, "--native-shell") {
		t.Errorf("unexpected Codex native shell argv: %v", args)
	}
	t.Setenv("CODEX_BENCH_DRY_RUN", "1")
	t.Setenv("CODEX_BIN_DIR", dir)
	t.Setenv("CODEX_BENCH_LOGIN", t.TempDir())
	cmd := exec.CommandContext(t.Context(), "bash", append([]string{"codex-isolated.sh"}, args[1:]...)...)
	argv, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(argv), "--unshare-pid") || !strings.Contains(string(argv), "--clearenv") {
		t.Fatalf("launcher dry run: %v, %s", err, argv)
	}
}
