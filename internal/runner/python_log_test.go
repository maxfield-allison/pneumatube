package runner

import (
	"os"
	"os/exec"
	"testing"
)

func TestPythonBoundsTheUnterminatedLogBuffer(t *testing.T) {
	python, err := LocatePython()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skipf("Python with Monty not available: %v", err)
	}
	const check = `
import runpy

Runner = runpy.run_path("runner.py")["Runner"]
init = {
    "nonce": "fixture", "code": "", "functions": [],
    "limits": {"wallMs": 1000, "maxResultChars": 64, "maxLogChars": 8,
               "maxArgsChars": 64, "maxHeapMiB": 16, "maxCalls": 1},
}
runner = Runner(init)
frames = []
runner.send = frames.append
for fragment in ("123", "456", "789", "abc"):
    runner.on_print("stdout", fragment)
assert len(runner.partial["stdout"]) <= 8, repr(runner.partial)
assert frames == [], frames
runner.flush_partial_lines()
assert frames == [{"t": "log", "x": "12345678"}], frames

runner = Runner(init)
frames = []
runner.send = frames.append
runner.on_print("stdout", "1234567")
runner.on_print("stdout", "雪extra\nmore")
assert frames == [{"t": "log", "x": "1234567雪"}], frames
`
	cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-c", check) //nolint:gosec // configured Python interpreter and fixed test program
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Python log buffer: %v\n%s", err, output)
	}
}
