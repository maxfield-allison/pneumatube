package runner

import (
	"context"
	_ "embed" // runner.ts is embedded and written to a private directory
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// PinnedDenoVersion is the Deno release the sandbox behavior was verified against. The worker
// permission model and import handling differ between releases, so rerun the escape tests
// before moving it.
const PinnedDenoVersion = "2.9.8"

// DenoEnvVar names the environment variable that points at a Deno binary.
const DenoEnvVar = "PNEUMATUBE_DENO"

// ErrDenoNotFound means no Deno binary was found in any of the searched places.
var ErrDenoNotFound = errors.New("deno binary not found")

//go:embed runner.ts
var denoRunnerSource []byte

const (
	denoRunnerFile = "runner.ts"
	versionTimeout = 10 * time.Second
)

// LocateDeno finds Deno via PNEUMATUBE_DENO, beside the executable, or on PATH.
func LocateDeno() (string, error) {
	if path := os.Getenv(DenoEnvVar); path != "" {
		if !isExecutableFile(path) {
			return "", fmt.Errorf("%s is set but %q is not an executable file: %w", DenoEnvVar, path, ErrDenoNotFound)
		}
		return path, nil
	}
	if path, ok := findBesideExecutable("deno"); ok {
		return path, nil
	}
	if path, err := exec.LookPath("deno"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("set %s to the Deno executable or install deno beside pneumatube or on PATH: %w", DenoEnvVar, ErrDenoNotFound)
}

// prepareDeno finds Deno (at denoPath, or by LocateDeno when that is empty), checks its version
// and writes the runner program into dir.
func prepareDeno(denoPath, dir string, logger *slog.Logger) (*launcher, error) {
	if denoPath == "" {
		found, err := LocateDeno()
		if err != nil {
			return nil, err
		}
		denoPath = found
	}
	version, err := denoVersion(denoPath)
	if err != nil {
		return nil, fmt.Errorf("running %s --version: %w", denoPath, err)
	}
	if version != PinnedDenoVersion {
		logger.Warn("deno version differs from the one the sandbox was verified against",
			"found", version, "verified", PinnedDenoVersion)
	}
	script, err := writeRunnerProgram(dir, denoRunnerFile, denoRunnerSource)
	if err != nil {
		return nil, err
	}
	return &launcher{engine: EngineDeno, program: denoPath, script: script, env: denoEnv(), args: func(lim Limits) []string {
		return []string{
			"run", "--quiet", "--no-prompt", "--no-config", "--no-lock", "--no-remote", "--no-npm",
			// The permissions option of Worker is gated behind this flag in the pinned Deno release.
			"--unstable-worker-options",
			// Best effort only: it does not cover memory outside the V8 heap, and a breach aborts the
			// runner. The container is the real memory bound.
			"--v8-flags=--max-old-space-size=" + strconv.Itoa(lim.MaxHeapMiB),
			// No --allow-* flag: the runner and the script both run with no permissions.
			script,
		}
	}}, nil
}

// denoVersion returns the version number printed by `deno --version`.
func denoVersion(denoPath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	out, err := outputOf(exec.CommandContext(ctx, denoPath, "--version")) //nolint:gosec // denoPath is the configured Deno binary
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) < 2 || fields[0] != "deno" {
		return "", fmt.Errorf("unexpected version output %q", out)
	}
	return fields[1], nil
}

// denoEnv is the environment the Deno runner starts with: nothing from the caller's environment
// except the variables Deno needs to find its cache.
func denoEnv() []string {
	env := []string{"NO_COLOR=1", "DENO_NO_UPDATE_CHECK=1"}
	for _, key := range []string{"HOME", "DENO_DIR", "XDG_CACHE_HOME"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
