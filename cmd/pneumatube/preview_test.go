package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/preview"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const previewFixture = `{"reads":{"get_guest":{"id":"test-vm-17","revision":41}},"writes":["create_snapshot"]}`

func TestCanceledPreviewReturnsNoIntentOrDigest(t *testing.T) {
	dir := t.TempDir()
	facts := writeTemp(t, dir, "facts.json", snapshotFacts)
	fixture := writeTemp(t, dir, "fixture.json", previewFixture)
	script := writeTemp(t, dir, "script.ts", "await create_snapshot({});")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"snapshot", snapshotPreviewArgs(facts, "demo", "before-upgrade")},
		{"snapshot recheck", append(snapshotPreviewArgs(facts, "demo", "before-upgrade"), "--expect", strings.Repeat("0", 64))},
		{"fixture", []string{"preview", "--fixture", fixture, "--session", "demo", script}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, tc.args, &stdout, &stderr)
			if code != 130 || stdout.Len() != 0 || stderr.String() != "pneumatube: preview canceled\n" {
				t.Fatalf("exit=%d stdout bytes=%d stderr=%q", code, stdout.Len(), stderr.String())
			}
		})
	}
}

type cancelWhileEncoding struct{ cancel context.CancelFunc }

func (v cancelWhileEncoding) MarshalJSON() ([]byte, error) {
	v.cancel()
	return []byte(`{"digest":"must not appear"}`), nil
}

func TestPreviewCanceledDuringEncodingWritesNeitherReportNorMismatch(t *testing.T) {
	for _, result := range []int{exitOK, exitScriptFailed} {
		ctx, cancel := context.WithCancel(t.Context())
		var stdout, stderr bytes.Buffer
		code := writePreviewJSON(ctx, &stdout, &stderr, cancelWhileEncoding{cancel}, result)
		cancel()
		if code != 130 || stdout.Len() != 0 || stderr.String() != "pneumatube: preview canceled\n" {
			t.Fatalf("result=%d exit=%d stdout=%q stderr=%q", result, code, stdout.String(), stderr.String())
		}
	}
}

func TestPreviewBindsDecisionInputsAndChecksExpectedDigest(t *testing.T) {
	denotest.Require(t)
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "fixture.json", previewFixture)
	const source = `
const guest = await get_guest({ id: "test-vm-17" });
if (guest.revision >= 41) await create_snapshot({ id: guest.id, label: "review <draft>" });
`
	script := writeTemp(t, dir, "script.ts", source)
	args := []string{"preview", "--fixture", fixture, "--session", "test-session"}
	got := requirePreview(t, append(args, script))
	if got.Intent == nil || got.Intent.Order != 2 || got.Intent.Name != "create_snapshot" ||
		string(got.Intent.Args) != `{"id":"test-vm-17","label":"review <draft>"}` ||
		got.Continuation != "unknown" || got.WritesExecuted != 0 || got.Authority != "none" {
		t.Fatalf("unexpected preview report %+v, intent %+v", got, got.Intent)
	}
	if len(got.Reads) != 1 || got.Reads[0].Order != 1 || got.Reads[0].Name != "get_guest" ||
		len(got.Reads[0].ArgsSHA256) != 64 || len(got.Reads[0].ResultSHA256) != 64 {
		t.Fatalf("unexpected read observations %+v", got.Reads)
	}
	withExpected := append(slices.Clone(args), "--expect", got.Digest, script)
	if again := requirePreview(t, withExpected); again.Digest != got.Digest {
		t.Fatalf("same inputs got a different digest %q, originally %q", again.Digest, got.Digest)
	}

	for _, tc := range []struct {
		name    string
		fixture string
		session string
		script  string
	}{
		{"read revision", strings.Replace(previewFixture, "41", "42", 1), "test-session", source},
		{"session", previewFixture, "another-session", source},
		{"exact source", previewFixture, "test-session", source + "\n"},
		{"policy", strings.Replace(previewFixture, `"create_snapshot"`, `"create_snapshot","additional_write"`, 1), "test-session", source},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			changedFixture := writeTemp(t, dir, "fixture.json", tc.fixture)
			changedScript := writeTemp(t, dir, "script.ts", tc.script)
			changedArgs := []string{"preview", "--fixture", changedFixture, "--session", tc.session}
			changed := requirePreview(t, append(slices.Clone(changedArgs), changedScript))
			if changed.Digest == got.Digest || changed.Intent == nil || changed.Intent.Order != got.Intent.Order ||
				changed.Intent.Name != got.Intent.Name || string(changed.Intent.Args) != string(got.Intent.Args) {
				t.Fatalf("wanted changed digest with the same action, got %+v, intent %+v", changed, changed.Intent)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(changedArgs, "--expect", got.Digest, changedScript), &stdout, &stderr)
			var mismatch struct {
				Status         string `json:"status"`
				ExpectedDigest string `json:"expected_digest"`
				ObservedDigest string `json:"observed_digest"`
				Message        string `json:"message"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &mismatch); err != nil {
				t.Fatalf("expected a structured digest mismatch: %v", err)
			}
			if code != exitScriptFailed || stdout.Len() != 0 || mismatch.Status != "digest_mismatch" ||
				mismatch.ExpectedDigest != got.Digest || mismatch.ObservedDigest != changed.Digest ||
				!strings.Contains(mismatch.Message, "fresh preview") {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want mismatch", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestPreviewStopsBeforeAWriteResultCanDriveAnotherCall(t *testing.T) {
	denotest.Require(t)
	fixture := writeTemp(t, t.TempDir(), "fixture.json", `{"reads":{"observe":"synthetic read marker"},"writes":["create_snapshot","later_write"]}`)
	script := writeTemp(t, t.TempDir(), "script.ts", `
const snapshot = await create_snapshot({ id: "test-vm-17" });
if (snapshot.id) await later_write({ id: snapshot.id });
await observe({});
return "synthetic result marker";
`)
	got := requirePreview(t, []string{"preview", "--fixture", fixture, "--session", "test-session", script})
	if got.Continuation != "unknown" || got.Intent == nil || got.Intent.Name != "create_snapshot" ||
		got.Intent.Order != 1 || len(got.Reads) != 0 || got.WritesExecuted != 0 {
		t.Fatalf("unexpected preview report %+v, intent %+v", got, got.Intent)
	}
}

func TestPreviewUsesFixtureTargetAndAllowsANoOpBranch(t *testing.T) {
	denotest.Require(t)
	script := writeTemp(t, t.TempDir(), "script.ts", `
const guest = await get_guest({"id": "test-vm-17"});
if (!guest.changed) return;
await create_snapshot({guest: guest.id, name: "before-upgrade"});
`)
	tests := []struct {
		name   string
		value  string
		target string
	}{
		{"original action", `{"id":"test-vm-17","changed":true}`, "test-vm-17"},
		{"changed target", `{"id":"test-vm-18","changed":true}`, "test-vm-18"},
		{"no-op", `{"id":"test-vm-17","changed":false}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := writeTemp(t, t.TempDir(), "fixture.json",
				`{"reads":{"get_guest":`+tc.value+`},"writes":["create_snapshot"]}`)
			got := requirePreview(t, []string{"preview", "--fixture", fixture, "--session", "test-session", script})
			if len(got.Reads) != 1 || got.WritesExecuted != 0 {
				t.Fatalf("unexpected preview report %+v", got)
			}
			if tc.target == "" {
				if got.Intent != nil || got.Continuation != "complete" {
					t.Fatalf("expected the no-op branch, got %+v", got)
				}
				return
			}
			if got.Intent == nil || string(got.Intent.Args) != `{"guest":"`+tc.target+`","name":"before-upgrade"}` ||
				got.Continuation != "unknown" {
				t.Fatalf("expected write intent for %q, got %+v, intent %+v", tc.target, got, got.Intent)
			}
		})
	}
}

func TestPreviewCompletesAReadOnlyScriptWithoutExposingItsReturnValue(t *testing.T) {
	denotest.Require(t)
	fixture := writeTemp(t, t.TempDir(), "fixture.json", `{"reads":{"observe":"synthetic result marker"},"writes":[]}`)
	script := writeTemp(t, t.TempDir(), "script.ts", `return await observe({});`)
	got := requirePreview(t, []string{"preview", "--fixture", fixture, "--session", "test-session", script})
	if got.Continuation != "complete" || got.Intent != nil || len(got.Reads) != 1 || got.WritesExecuted != 0 {
		t.Fatalf("unexpected preview report %+v", got)
	}
}

func TestPreviewRejectsUnsupportedScriptBeforeStartingTheRunner(t *testing.T) {
	fixture := writeTemp(t, t.TempDir(), "fixture.json", previewFixture)
	for _, tc := range []struct {
		name   string
		source string
	}{
		{"clock", `const now = Date.now(); await create_snapshot({id: now});`},
		{"random", `await create_snapshot({id: Math.random()});`},
		{"parallel", `await Promise.all([get_guest({}), create_snapshot({id: "test-vm-17"})]);`},
		{"fire and forget", `get_guest({}); await create_snapshot({});`},
		{"malformed first call caught", `try { await create_snapshot("bad"); } catch { await create_snapshot({}); }`},
		{"malformed call object", `await create_snapshot("bad");`},
		{"undeclared tool", `return; await live_call({});`},
		{"callback", `await create_snapshot({id: () => "test-vm-17"});`},
		{"dynamic code", `await create_snapshot({id: eval("synthetic log marker")});`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := writeTemp(t, t.TempDir(), "script.ts", tc.source)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"preview", "--fixture", fixture, "--session", "test-session", script}, &stdout, &stderr)
			if code != exitUsage || stdout.Len() != 0 || strings.Contains(stderr.String(), "synthetic log marker") ||
				!strings.Contains(stderr.String(), "unsupported preview script") {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want a script validation failure", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestPreviewRejectsRuntimeFailureBeforeTheWrite(t *testing.T) {
	denotest.Require(t)
	fixture := writeTemp(t, t.TempDir(), "fixture.json", previewFixture)
	script := writeTemp(t, t.TempDir(), "script.ts", `
const guest = await get_guest({});
await create_snapshot({id: guest.missing});
`)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"preview", "--fixture", fixture, "--session", "test-session", script}, &stdout, &stderr)
	if code != exitScriptFailed || stdout.Len() != 0 || !strings.Contains(stderr.String(), "valid preview boundary") {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want safe script failure", code, stdout.String(), stderr.String())
	}
}

func TestPreviewRejectsFixtureAndFlagsBeforeStartingTheRunner(t *testing.T) {
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "fixture.json", previewFixture)
	invalid := writeTemp(t, dir, "invalid.json", `{"reads":{},"writes":null}`)
	script := writeTemp(t, dir, "script.ts", `return 1;`)
	bigFixture := writeTemp(t, dir, "big.json", strings.Repeat(" ", runner.MaxCallResultBytes+1))
	bigScript := writeTemp(t, dir, "big.ts", strings.Repeat(" ", runner.DefaultMaxCodeBytes+1))
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"invalid fixture", []string{"--fixture", invalid, "--session", "test-session", script}},
		{"oversized fixture", []string{"--fixture", bigFixture, "--session", "test-session", script}},
		{"oversized script", []string{"--fixture", fixture, "--session", "test-session", bigScript}},
		{"invalid digest", []string{"--fixture", fixture, "--session", "test-session", "--expect=", script}},
		{"blank session", []string{"--fixture", fixture, "--session", " ", script}},
		{"control character in session", []string{"--fixture", fixture, "--session", "test\nsession", script}},
		{"repeated digest", []string{"--fixture", fixture, "--session", "test-session",
			"--expect", strings.Repeat("0", 64), "--expect", strings.Repeat("a", 64), script}},
		{"config flag", []string{"--config", "config.yaml", "--session", "test-session", script}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"preview"}, tc.args...), &stdout, &stderr)
			if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want usage failure", code, stdout.String(), stderr.String())
			}
		})
	}
}

func requirePreview(t *testing.T, args []string) preview.Report {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want a preview", code, stdout.String(), stderr.String())
	}
	for _, marker := range []string{"synthetic log marker", "synthetic read marker", "synthetic result marker", `"revision"`} {
		if strings.Contains(stdout.String(), marker) {
			t.Fatalf("preview disclosed %q", marker)
		}
	}
	var got preview.Report
	var compact bytes.Buffer
	if err := json.Compact(&compact, stdout.Bytes()); err != nil {
		t.Fatalf("invalid JSON preview: %v", err)
	}
	if err := json.Unmarshal(compact.Bytes(), &got); err != nil || len(got.Digest) != 64 {
		t.Fatalf("invalid preview report: %v, %+v", err, got)
	}
	return got
}
