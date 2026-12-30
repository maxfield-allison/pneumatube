package runner

import (
	"context"
	_ "embed" // runner.py is embedded and written to a private directory
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// PinnedMontyVersion is the pydantic-monty release the Python sandbox behavior was verified
// against. It must equal MONTY_VERSION in the Makefile and the pin in requirements-monty.txt;
// a test checks that. Rerun the escape and limit tests before moving it.
const PinnedMontyVersion = "1.7.0"

// PythonEnvVar names the environment variable that points at a Python interpreter with
// pydantic-monty installed.
const PythonEnvVar = "PNEUMATUBE_PYTHON"

// MontyEnvVar names the variable that points at Monty's worker binary. The runner passes it on
// when it is set, for an installation where the binary is not next to the interpreter.
const MontyEnvVar = "MONTY_BIN"

// ErrPythonNotFound means no Python interpreter with Monty was found in any of the searched
// places, or the one found cannot import it.
var ErrPythonNotFound = errors.New("Python runner not installed") //nolint:staticcheck // Python is a proper noun, and the message is shown to the operator as written

//go:embed runner.py
var pythonRunnerSource []byte

const pythonRunnerFile = "runner.py"

// LocatePython finds the Python interpreter that hosts Monty via PNEUMATUBE_PYTHON
// or by checking python3 beside the executable and on PATH for pydantic-monty.
func LocatePython() (string, error) {
	if path := os.Getenv(PythonEnvVar); path != "" {
		if !isExecutableFile(path) {
			return "", fmt.Errorf("%s is set but %q is not an executable file: %w", PythonEnvVar, path, ErrPythonNotFound)
		}
		return path, nil
	}
	if path, ok := findBesideExecutable("python3"); ok {
		if _, err := montyVersion(path); err == nil {
			return path, nil
		}
	}
	if path, err := exec.LookPath("python3"); err == nil {
		if _, err := montyVersion(path); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("set %s to a Python interpreter with pydantic-monty installed: %w", PythonEnvVar, ErrPythonNotFound)
}

// preparePython finds the interpreter (at pythonPath, or by LocatePython when that is empty),
// checks that it can import Monty, and writes the runner program into dir.
func preparePython(pythonPath, dir string, logger *slog.Logger) (*launcher, error) {
	if pythonPath == "" {
		found, err := LocatePython()
		if err != nil {
			return nil, err
		}
		pythonPath = found
	}
	version, err := montyVersion(pythonPath)
	if err != nil {
		return nil, err
	}
	if version != PinnedMontyVersion {
		logger.Warn("pydantic-monty version differs from the one the sandbox was verified against",
			"found", version, "verified", PinnedMontyVersion)
	}
	script, err := writeRunnerProgram(dir, pythonRunnerFile, pythonRunnerSource)
	if err != nil {
		return nil, err
	}
	return &launcher{engine: EnginePython, program: pythonPath, script: script, env: pythonEnv(), args: func(Limits) []string {
		// -I: no PYTHON* variables, no user site directory, and neither the working directory nor
		// the script's directory on the import path, so nothing next to the runner can shadow a
		// module. -B: write no bytecode, since the program runs from a private directory.
		// Monty's own limits are set by the runner program from the init frame.
		return []string{"-I", "-B", script}
	}}, nil
}

// montyVersion returns the version of the pydantic-monty that pythonPath imports.
func montyVersion(pythonPath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, pythonPath, "-I", "-c", "import pydantic_monty; print(pydantic_monty.__version__)") //nolint:gosec // pythonPath is the configured interpreter and the program is fixed
	cmd.Env = pythonEnv()
	out, err := outputOf(cmd)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("%s cannot import pydantic_monty, set %s to an interpreter with pydantic-monty installed: %w", pythonPath, PythonEnvVar, ErrPythonNotFound)
		}
		return "", fmt.Errorf("running %s: %w", pythonPath, err)
	}
	if out == "" || strings.ContainsAny(out, " \n") {
		return "", fmt.Errorf("unexpected pydantic_monty version output %q", out)
	}
	return out, nil
}

// pythonEnv lets Monty's bundled worker take precedence over fallback discovery.
func pythonEnv() []string {
	env := []string{"NO_COLOR=1"}
	if temp, ok := os.LookupEnv("TMPDIR"); ok {
		env = append(env, "TMPDIR="+temp)
	}
	if path := os.Getenv(MontyEnvVar); path != "" {
		return append(env, MontyEnvVar+"="+path, "PATH=")
	}
	path, ok := findBesideExecutable("monty")
	if !ok {
		path, _ = exec.LookPath("monty")
	}
	if filepath.IsAbs(path) {
		return append(env, "PATH="+filepath.Dir(path))
	}
	return append(env, "PATH=")
}
