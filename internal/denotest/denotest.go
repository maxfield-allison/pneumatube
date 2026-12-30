// Package denotest finds Deno for tests that need it.
package denotest

import (
	"os"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Require returns the path of the Deno binary. When Deno is absent it skips the test with a
// message that says how to install it, except when the CI environment variable is set, where
// a missing binary fails the test so a broken pipeline cannot pass by skipping everything.
func Require(t testing.TB) string {
	t.Helper()
	path, err := runner.LocateDeno()
	if err == nil {
		return path
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("deno is required in CI: %v", err)
	}
	t.Skipf("deno not found, skipping (run `make tools` or set %s): %v", runner.DenoEnvVar, err)
	return ""
}
