package cpython_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/pythontest"
	"github.com/maxfield-allison/pneumatube/internal/runner/cpython"
)

type guest struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Scanner
	stderr *bytes.Buffer
}

func startGuest(t *testing.T, code string, functions []string, change func(map[string]any)) *guest {
	t.Helper()
	program := filepath.Join(t.TempDir(), "guest.py")
	if err := os.WriteFile(program, cpython.Source, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, pythontest.Require(t), "-I", "-u", program)
	cmd.Env = []string{}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := new(bytes.Buffer)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	g := &guest{cmd: cmd, in: input, out: scanner, stderr: stderr}
	init := map[string]any{"language": "python", "code": code, "functions": functions,
		"limits": map[string]any{"wallMs": 5000, "maxResultChars": 4096, "maxLogChars": 1024, "maxArgsChars": 1024, "maxHeapMiB": 128, "maxCalls": 10}}
	if functions == nil {
		init["functions"] = []string{}
	}
	if change != nil {
		change(init)
	}
	g.send(t, init)
	return g
}

func (g *guest) send(t *testing.T, frame any) {
	t.Helper()
	if err := json.NewEncoder(g.in).Encode(frame); err != nil {
		t.Fatal(err)
	}
}

func (g *guest) frame(t *testing.T, kind string) map[string]any {
	t.Helper()
	if !g.out.Scan() {
		t.Fatalf("wanted %s frame; scan: %v", kind, g.out.Err())
	}
	var frame map[string]any
	if err := json.Unmarshal(g.out.Bytes(), &frame); err != nil {
		t.Fatal(err)
	}
	if frame["t"] != kind {
		t.Fatalf("wanted %s, got %v", kind, frame)
	}
	if _, ok := frame["n"]; ok {
		t.Fatal("guest emitted a supervisor nonce")
	}
	return frame
}

func (g *guest) wait(t *testing.T, success bool) {
	t.Helper()
	err := g.cmd.Wait()
	if (err == nil) != success {
		t.Fatalf("exit: %v; stderr: %s", err, g.stderr)
	}
}

func TestFullPythonBody(t *testing.T) {
	// All scripts in this package are handwritten trusted fixtures, never model-written input.
	g := startGuest(t, "import statistics\nclass Sample:\n    def values(self):\n        yield from [2, 4, 6]\nvalues = list(Sample().values())\ndel values[0]\nreturn {'mean': statistics.mean(values), 'squares': [x*x for x in values]}", nil, nil)
	g.frame(t, "ready")
	done := g.frame(t, "done")
	if done["result"] != `{"mean":5,"squares":[16,36]}` || done["cut"] != false {
		t.Fatalf("result: %v", done)
	}
	g.wait(t, true)
}

func TestEmptyFunctionsAndBody(t *testing.T) {
	g := startGuest(t, "", nil, func(init map[string]any) { init["functions"] = nil })
	g.frame(t, "ready")
	if result := g.frame(t, "done")["result"]; result != "null" {
		t.Fatalf("result: %v", result)
	}
	g.wait(t, true)
}

func TestAsyncCallsAndReverseReplies(t *testing.T) {
	g := startGuest(t, "import asyncio\nresults = await asyncio.gather(lookup(value=1), lookup(value=2))\nresults", []string{"lookup"}, nil)
	g.frame(t, "ready")
	a, b := g.frame(t, "call"), g.frame(t, "call")
	if a["id"] != float64(1) || b["id"] != float64(2) || a["args"] != `{"value":1}` || b["args"] != `{"value":2}` || a["name"] != "lookup" {
		t.Fatalf("calls: %v %v", a, b)
	}
	g.send(t, map[string]any{"t": "ret", "id": 2, "ok": true, "value": "second"})
	g.send(t, map[string]any{"t": "ret", "id": 1, "ok": true, "value": "first"})
	if result := g.frame(t, "done")["result"]; result != `["first","second"]` {
		t.Fatalf("result: %v", result)
	}
	g.wait(t, true)
}

func TestGuestErrorFrames(t *testing.T) {
	tests := []struct {
		name, code, kind string
		line             int
		ready            bool
	}{
		{"runtime", "x = 1\nraise ValueError('fixture failure')", "ValueError", 2, true},
		{"syntax", "if :", "SyntaxError", 1, false},
		{"invalid-result", "float('nan')", "invalid_result", 0, true},
		{"system-exit", "raise SystemExit('fixture exit')", "SystemExit", 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := startGuest(t, tt.code, nil, nil)
			if tt.ready {
				g.frame(t, "ready")
			}
			frame := g.frame(t, "error")
			if frame["etype"] != tt.kind || frame["line"] != float64(tt.line) {
				t.Fatalf("error: %v", frame)
			}
			g.wait(t, false)
		})
	}
}

func TestGuestMarksClippedExceptionMessagesOnACharacterBoundary(t *testing.T) {
	for _, tt := range []struct {
		name, code, want string
	}{
		{"exact limit", "raise ValueError('é' * 2048)", strings.Repeat("é", 2048)},
		{"cut within a rune", "raise ValueError('x' * 4087 + 'é' * 5)", strings.Repeat("x", 4087) + "...[cut]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := startGuest(t, tt.code, nil, nil)
			g.frame(t, "ready")

			frame := g.frame(t, "error")

			got, ok := frame["message"].(string)
			if frame["etype"] != "ValueError" || !ok || got != tt.want {
				t.Errorf("type=%v, message has %d bytes with cut marker %t, want ValueError with %d bytes and marker %t",
					frame["etype"], len(got), strings.HasSuffix(got, "...[cut]"), len(tt.want), strings.HasSuffix(tt.want, "...[cut]"))
			}
			g.wait(t, false)
		})
	}
}

func TestResultAndLogByteCaps(t *testing.T) {
	g := startGuest(t, "import sys\nprint('éééééé')\nsys.stderr.write('ignored')\n'éééééé'", nil, func(init map[string]any) {
		limits := init["limits"].(map[string]any)
		limits["maxLogChars"] = 5
		limits["maxResultChars"] = 6
	})
	g.frame(t, "ready")
	if text := g.frame(t, "log")["x"]; text != "ééé" {
		t.Fatalf("log: %v", text)
	}
	done := g.frame(t, "done")
	if done["cut"] != true || done["result"] != `"éé` {
		t.Fatalf("truncation: %v", done)
	}
	g.wait(t, true)
}

func TestOversizedArgumentsAndToolFailure(t *testing.T) {
	g := startGuest(t, "try:\n    await lookup(value='x'*50)\nexcept RuntimeError as exc:\n    return str(exc)", []string{"lookup"}, func(init map[string]any) { init["limits"].(map[string]any)["maxArgsChars"] = 8 })
	g.frame(t, "ready")
	call := g.frame(t, "call")
	if call["big"] != true || call["args"] != "" {
		t.Fatalf("call: %v", call)
	}
	g.send(t, map[string]any{"t": "ret", "id": 1, "ok": false, "error": "fixture refusal"})
	if result := g.frame(t, "done")["result"]; result != `"fixture refusal"` {
		t.Fatalf("result: %v", result)
	}
	g.wait(t, true)
}

func TestFailedCallErrorCarriesItsKindAndRetryAnswer(t *testing.T) {
	g := startGuest(t, "try:\n    await lookup()\nexcept RuntimeError as exc:\n    return [str(exc), exc.kind, exc.retry, exc.retry_after_ms, call_error_info(exc)]", []string{"lookup"}, nil)
	g.frame(t, "ready")
	g.frame(t, "call")
	g.send(t, map[string]any{"t": "ret", "id": 1, "ok": false, "error": "lookup: the upstream is unavailable", "kind": "unavailable", "retry": "later", "retryAfterMs": 250})
	want := `["lookup: the upstream is unavailable","unavailable","later",250,{"kind":"unavailable","retry":"later","retry_after_ms":250}]`
	if result := g.frame(t, "done")["result"]; result != want {
		t.Fatalf("result: %v, want %s", result, want)
	}
	g.wait(t, true)
}

func TestAScriptCanWaitWithAsyncioSleep(t *testing.T) {
	// The guest keeps no wall clock: the supervisor outside the workload ends a script that outruns
	// its wall time, so the guest only has to be able to wait.
	g := startGuest(t, "import asyncio\nawait asyncio.sleep(0.3)\n'waited'", nil, nil)
	g.frame(t, "ready")
	if result := g.frame(t, "done")["result"]; result != `"waited"` {
		t.Fatalf("result: %v", result)
	}
	g.wait(t, true)
}

func TestFailedCallFromAnOlderSupervisorHasNoGuidance(t *testing.T) {
	g := startGuest(t, "try:\n    await lookup()\nexcept RuntimeError as exc:\n    return [str(exc), exc.kind, exc.retry, exc.retry_after_ms, call_error_info(exc)]", []string{"lookup"}, nil)
	g.frame(t, "ready")
	g.frame(t, "call")
	g.send(t, map[string]any{"t": "ret", "id": 1, "ok": false, "error": "older supervisor"})
	if result := g.frame(t, "done")["result"]; result != `["older supervisor",null,null,null,{}]` {
		t.Fatalf("result: %v", result)
	}
	g.wait(t, true)
}

func TestInvalidInit(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"nonce", func(init map[string]any) { init["nonce"] = "must stay outside guest" }},
		{"language", func(init map[string]any) { init["language"] = "typescript" }},
		{"code-size", func(init map[string]any) { init["code"] = strings.Repeat("x", (1<<20)+1) }},
		{"duplicate-function", func(init map[string]any) { init["functions"] = []string{"lookup", "lookup"} }},
		{"keyword-function", func(init map[string]any) { init["functions"] = []string{"return"} }},
		{"boolean-limit", func(init map[string]any) { init["limits"].(map[string]any)["wallMs"] = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := startGuest(t, "42", nil, test.change)
			g.wait(t, false)
			if !strings.Contains(g.stderr.String(), "invalid CPython guest init") {
				t.Fatalf("stderr: %s", g.stderr)
			}
		})
	}
}

func TestUnknownReplyAndDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(map[bool]string{false: "unknown", true: "disconnect"}[disconnect], func(t *testing.T) {
			g := startGuest(t, "await lookup()", []string{"lookup"}, nil)
			g.frame(t, "ready")
			g.frame(t, "call")
			if disconnect {
				_ = g.in.Close()
			} else {
				g.send(t, map[string]any{"t": "ret", "id": 99, "ok": true, "value": 1})
			}
			if typ := g.frame(t, "error")["etype"]; typ != "runner_died" {
				t.Fatalf("error: %v", typ)
			}
			g.wait(t, false)
		})
	}
}

func TestCallCountAndPositionalArguments(t *testing.T) {
	for _, test := range []struct{ name, code, kind string }{
		{"call-count", "await lookup()\nawait lookup()", "RuntimeError"},
		{"positional", "await lookup(1)", "TypeError"},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := startGuest(t, test.code, []string{"lookup"}, func(init map[string]any) { init["limits"].(map[string]any)["maxCalls"] = 1 })
			g.frame(t, "ready")
			if test.name == "call-count" {
				g.frame(t, "call")
				g.send(t, map[string]any{"t": "ret", "id": 1, "ok": true, "value": nil})
			}
			if kind := g.frame(t, "error")["etype"]; kind != test.kind {
				t.Fatalf("error: %v", kind)
			}
			g.wait(t, false)
		})
	}
}

func TestInputLineBound(t *testing.T) {
	g := startGuest(t, "await lookup()", []string{"lookup"}, nil)
	g.frame(t, "ready")
	g.frame(t, "call")
	// A trusted protocol fixture, never executable source: the reader must reject this
	// line before JSON allocation, even though it has no newline and stdin remains open.
	_, _ = g.in.Write(bytes.Repeat([]byte{' '}, (32<<20)+1))
	if kind := g.frame(t, "error")["etype"]; kind != "runner_died" {
		t.Fatalf("error: %v", kind)
	}
	g.wait(t, false)
}
