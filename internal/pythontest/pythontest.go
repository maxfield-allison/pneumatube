// Package pythontest finds the Python interpreter with Monty for tests that need it.
package pythontest

import (
	"os"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Require returns the path of a Python interpreter that has pydantic-monty. When there is none it
// skips the test with a message that says how to install it, except when the CI environment
// variable is set, where a missing interpreter fails the test so a broken pipeline cannot pass
// by skipping everything.
func Require(t testing.TB) string {
	t.Helper()
	path, err := runner.LocatePython()
	if err == nil {
		return path
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("the Python runner is required in CI: %v", err)
	}
	t.Skipf("the Python runner is not installed, skipping (run `make tools` or set %s): %v", runner.PythonEnvVar, err)
	return ""
}
