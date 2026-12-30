package preview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// heldDeno wraps Deno for one preview. It passes the supervisor's lines to the script until the
// first call result, which it keeps: it creates the marker file and passes nothing more. The read
// has then succeeded in the supervisor, and the script cannot go on to its write.
func heldDeno(t *testing.T, deno string) (path, marker string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a POSIX shell script")
	}
	dir := t.TempDir()
	path, marker = filepath.Join(dir, "deno"), filepath.Join(dir, "read-answered")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	wrapper := `#!/bin/sh
[ "$1" = run ] || exec ` + quote(deno) + ` "$@"
{
	while IFS= read -r line; do
		case $line in
		'{"t":"ret"'*) : > ` + quote(marker) + `; exec /bin/sleep 60 ;;
		esac
		printf '%s\n' "$line"
	done
} | ` + quote(deno) + ` "$@"
`
	if err := os.WriteFile(path, []byte(wrapper), 0o700); err != nil { //nolint:gosec // G306: the test runs it
		t.Fatal(err)
	}
	return path, marker
}

func TestRunPreservesCallerCancellationAtTheReadBoundary(t *testing.T) {
	deno, marker := heldDeno(t, denotest.Require(t))
	fixture, err := ParseFixture([]byte(`{"reads":{"get_guest":{"id":"demo"}},"writes":["create_snapshot"]}`))
	if err != nil {
		t.Fatal(err)
	}
	script, err := ParseScript(fixture, "const guest = await get_guest({}); await create_snapshot({id: guest.id});")
	if err != nil {
		t.Fatal(err)
	}
	sandbox, err := runner.New(runner.Config{Engines: []runner.Engine{runner.EngineDeno}, DenoPath: deno})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var (
		report Report
		runErr error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		report, runErr = Run(ctx, sandbox, "demo", script)
	}()
	for answered := false; !answered; {
		select {
		case <-done:
			t.Fatalf("the preview ended before its read was answered: %+v, %v", report, runErr)
		case <-time.After(10 * time.Millisecond):
			_, err := os.Stat(marker)
			answered = err == nil
		}
	}

	cancel()
	<-done

	if !errors.Is(runErr, context.Canceled) || report.Intent != nil || report.Digest != "" {
		t.Fatalf("got report %+v and error %v, want cancellation without a preview", report, runErr)
	}
}

func TestPreviewRejectsScriptErrorThatMimicsCallerCancellation(t *testing.T) {
	report := Report{Intent: &Intent{Order: 1, Name: "create_snapshot"}}
	result := runner.Result{
		Error: &runner.ErrorInfo{
			Type:    runner.ErrTypeCanceled,
			Message: "the request was canceled before the script finished",
		},
		Calls: []runner.CallSummary{
			{Seq: 1, Name: "create_snapshot", Outcome: runner.OutcomeInterrupted},
		},
	}

	if err := checkResult(result, report, errWriteBoundary); !errors.Is(err, ErrScript) {
		t.Fatalf("got %v, want script failure without supervisor cancellation", err)
	}
}
