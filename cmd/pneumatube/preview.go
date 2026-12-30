package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/preview"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const previewUsage = `Usage:
  pneumatube preview --snapshot-facts FILE --session ID --snapshot-name NAME [--expect SHA256]
  pneumatube preview --fixture FILE --session ID [--expect SHA256] script.ts

Snapshot mode reads a local JSON projection (up to 64 KiB) of a QEMU guest's
config and snapshot observations and checks a snapshot intent without guest memory. It
needs a complete observation from each read for the same target, node and VMID.
It runs no script and calls no tools. See examples/preview for the facts schema.

Fixture mode runs a restricted TypeScript-style script with synthetic functions.
The fixture's reads object maps names to JSON results. Its writes array lists
function names. Each name can appear only once.

Use semicolon-terminated const bindings, sequential await calls with one object
argument, and return. An if condition can guard a single await call or return.
Conditions support truthiness, !, strict equality, and numeric comparisons.
Values can be JSON scalars, previous scalar bindings, or own scalar fields of
bound JSON objects. Argument names can be lower-case identifiers or JSON strings,
excluding __proto__. Use LF or CRLF and start any return expression on the same
line as return. The fixture limit is 4 MiB and source script limit is 64 KiB.

The first write records an intent and ends the run with the continuation unknown.
The JSON preview carries no authority and executes zero writes. A changed digest
with --expect requires a fresh preview.
`

func previewCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, previewUsage)
		fs.PrintDefaults()
	}
	fixturePath := fs.String("fixture", "", "JSON file with a reads object and a writes array")
	snapshotFactsPath := fs.String("snapshot-facts", "", "JSON file containing sanitized QEMU config and snapshot observations")
	snapshotName := fs.String("snapshot-name", "", "Proxmox snapshot name to check in snapshot mode")
	session := fs.String("session", "", "session ID to bind into the digest")
	var expect string
	var expectationCount int
	fs.Func("expect", "require this previously observed SHA-256 digest", func(value string) error {
		expect = value
		expectationCount++
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	provided := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	isSnapshot := provided["snapshot-facts"] || provided["snapshot-name"]
	if expectationCount > 1 {
		fmt.Fprintln(stderr, "pneumatube: preview accepts --expect once")
		return exitUsage
	}
	if expectationCount > 0 {
		if hash, err := hex.DecodeString(expect); err != nil || len(hash) != sha256.Size {
			fmt.Fprintln(stderr, "pneumatube: --expect must be a SHA-256 hex digest")
			return exitUsage
		}
	}
	if status := previewCancellation(ctx, stderr); status != exitOK {
		return status
	}
	var report preview.Report
	var code int
	if isSnapshot {
		if provided["fixture"] || *snapshotFactsPath == "" || *snapshotName == "" || !provided["session"] || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "pneumatube: snapshot preview requires --snapshot-facts, --snapshot-name and --session and accepts no fixture or script")
			fs.Usage()
			return exitUsage
		}
		report, code = snapshotPreview(*snapshotFactsPath, *session, *snapshotName, stderr)
	} else {
		if *fixturePath == "" || !preview.ValidSession(*session) || fs.NArg() != 1 {
			fmt.Fprintln(stderr, "pneumatube: preview requires --fixture, a valid --session and one TypeScript script file")
			fs.Usage()
			return exitUsage
		}
		report, code = fixturePreview(ctx, *fixturePath, fs.Arg(0), *session, stderr)
	}
	if code != exitOK {
		return code
	}
	if expectationCount > 0 && !strings.EqualFold(report.Digest, expect) {
		mismatch := struct {
			Status         string `json:"status"`
			ExpectedDigest string `json:"expected_digest"`
			ObservedDigest string `json:"observed_digest"`
			Message        string `json:"message"`
		}{"digest_mismatch", strings.ToLower(expect), report.Digest, "preview digest changed; a fresh preview is required"}
		return writePreviewJSON(ctx, stdout, stderr, mismatch, exitScriptFailed)
	}
	return writePreviewJSON(ctx, stdout, stderr, report, exitOK)
}

func writePreviewJSON(ctx context.Context, stdout, stderr io.Writer, value any, code int) int {
	// Finish formatting before the cancellation check. Once output starts we
	// cannot retract a proposal or a digest from a pipe.
	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	dest := stderr
	if code == exitOK {
		dest = stdout
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
	}
	if err := enc.Encode(value); err != nil {
		fmt.Fprintf(stderr, "pneumatube: encoding the preview: %v\n", err)
		return exitCannotRun
	}
	if status := previewCancellation(ctx, stderr); status != exitOK {
		return status
	}
	if _, err := encoded.WriteTo(dest); err != nil {
		fmt.Fprintf(stderr, "pneumatube: writing the preview: %v\n", err)
		return exitCannotRun
	}
	return code
}

func previewCancellation(ctx context.Context, stderr io.Writer) int {
	switch ctx.Err() {
	case nil:
		return exitOK
	case context.DeadlineExceeded:
		fmt.Fprintln(stderr, "pneumatube: preview timed out")
		return exitCannotRun
	default:
		fmt.Fprintln(stderr, "pneumatube: preview canceled")
		return exitInterrupted
	}
}

func snapshotPreview(path, session, name string, stderr io.Writer) (preview.Report, int) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		fmt.Fprintln(stderr, "pneumatube: --snapshot-facts must be a readable regular file")
		return preview.Report{}, exitUsage
	}
	data, err := readPreviewFile(path, preview.MaxSnapshotFactsBytes)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: --snapshot-facts must be readable and no larger than %d bytes\n", preview.MaxSnapshotFactsBytes)
		return preview.Report{}, exitUsage
	}
	report, err := preview.Snapshot(data, session, name)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return preview.Report{}, exitUsage
	}
	return report, exitOK
}

func fixturePreview(ctx context.Context, fixturePath, scriptPath, session string, stderr io.Writer) (preview.Report, int) {
	fixtureJSON, err := readPreviewFile(fixturePath, runner.MaxCallResultBytes)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the preview fixture: %v\n", err)
		return preview.Report{}, exitUsage
	}
	fixture, err := preview.ParseFixture(fixtureJSON)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return preview.Report{}, exitUsage
	}
	source, err := readPreviewFile(scriptPath, runner.DefaultMaxCodeBytes)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the preview script: %v\n", err)
		return preview.Report{}, exitUsage
	}
	script, err := preview.ParseScript(fixture, string(source))
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return preview.Report{}, exitUsage
	}
	return runPreview(ctx, session, script, stderr)
}

func readPreviewFile(path string, limit int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close() // The read operation has already reported any input error.
	}()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("input exceeds %d bytes", limit)
	}
	return data, nil
}

func runPreview(ctx context.Context, session string, script preview.Script, stderr io.Writer) (_ preview.Report, code int) {
	sandbox, err := newLocalSupervisor(runner.TypeScript, slog.New(slog.DiscardHandler))
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: cannot start the preview sandbox: %v\n", err)
		return preview.Report{}, exitCannotRun
	}
	defer func() {
		if closeErr := sandbox.Close(); closeErr != nil {
			fmt.Fprintf(stderr, "pneumatube: closing the preview sandbox: %v\n", closeErr)
			if code == exitOK {
				code = exitCannotRun
			}
		}
	}()
	report, err := preview.Run(ctx, sandbox, session, script)
	if status := previewCancellation(ctx, stderr); status != exitOK {
		return preview.Report{}, status
	}
	switch {
	case err == nil:
		return report, exitOK
	case errors.Is(err, preview.ErrScript):
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return preview.Report{}, exitScriptFailed
	default:
		fmt.Fprintln(stderr, "pneumatube: could not run the preview sandbox")
		return preview.Report{}, exitCannotRun
	}
}
