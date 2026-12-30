package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/preview"
)

const snapshotFacts = `{
  "config": {"target":"example","node":"example-node","vmid":"100","vm_type":"qemu","name":"example-guest",
             "digest":"0123456789012345678901234567890123456789","lock":"","complete":true},
  "snapshots": {"target":"example","node":"example-node","vmid":"100","vm_type":"qemu","names":["old-snapshot","first"],"complete":true}
}`

func TestSnapshotPreviewRecordsExactIntentAndRechecksDigest(t *testing.T) {
	facts := writeTemp(t, t.TempDir(), "facts.json", snapshotFacts)
	args := snapshotPreviewArgs(facts, "demo", "before-upgrade")
	report := requirePreview(t, args)
	if report.Intent == nil || report.Intent.Order != 3 || report.Intent.Name != "proxmox_write_create_snapshot" ||
		string(report.Intent.Args) != `{"target":"example","node":"example-node","vmid":"100","vm_type":"qemu","snapname":"before-upgrade","vmstate":false}` ||
		report.Continuation != "unknown" || report.WritesExecuted != 0 || report.Authority != "none" {
		t.Fatalf("unexpected snapshot preview %+v, intent %+v", report, report.Intent)
	}
	if len(report.Reads) != 2 || report.Reads[0].Order != 1 || report.Reads[0].Name != "proxmox_get_vm_config" ||
		report.Reads[1].Order != 2 || report.Reads[1].Name != "proxmox_list_snapshots" {
		t.Fatalf("unexpected read prefix %+v", report.Reads)
	}
	withExpected := append(slices.Clone(args), "--expect", report.Digest)
	if again := requirePreview(t, withExpected); again.Digest != report.Digest {
		t.Fatalf("same decision inputs got different digests %q and %q", report.Digest, again.Digest)
	}
}

func TestSnapshotPreviewAcceptsACompleteEmptyList(t *testing.T) {
	facts := strings.Replace(snapshotFacts, `["old-snapshot","first"]`, `[]`, 1)
	file := writeTemp(t, t.TempDir(), "facts.json", facts)
	report := requirePreview(t, snapshotPreviewArgs(file, "demo", "before-upgrade"))
	if report.Intent == nil || report.WritesExecuted != 0 || report.Authority != "none" {
		t.Fatalf("expected a read-only preview with an intent, got %+v", report)
	}
}

func TestSnapshotPreviewRejectsChangedDecisionInputs(t *testing.T) {
	original := writeTemp(t, t.TempDir(), "original.json", snapshotFacts)
	report := requirePreview(t, snapshotPreviewArgs(original, "demo", "before-upgrade"))
	for _, tc := range []struct {
		label, facts, session, name string
	}{
		{"config revision", strings.Replace(snapshotFacts, "0123456789", "1123456789", 1), "demo", "before-upgrade"},
		{"guest name", strings.Replace(snapshotFacts, "example-guest", "different-guest", 1), "demo", "before-upgrade"},
		{"target", strings.ReplaceAll(snapshotFacts, `"example"`, `"other"`), "demo", "before-upgrade"},
		{"node", strings.ReplaceAll(snapshotFacts, "example-node", "other-node"), "demo", "before-upgrade"},
		{"vmid", strings.ReplaceAll(snapshotFacts, `"100"`, `"101"`), "demo", "before-upgrade"},
		{"snapshot list", strings.Replace(snapshotFacts, "old-snapshot", "new-snapshot", 1), "demo", "before-upgrade"},
		{"session", snapshotFacts, "another-session", "before-upgrade"},
		{"proposed name", snapshotFacts, "demo", "before-maintenance"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			facts := writeTemp(t, t.TempDir(), "changed.json", tc.facts)
			args := append(snapshotPreviewArgs(facts, tc.session, tc.name), "--expect", report.Digest)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			var diagnostic struct {
				Status         string `json:"status"`
				ExpectedDigest string `json:"expected_digest"`
				ObservedDigest string `json:"observed_digest"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil {
				t.Fatalf("expected a structured mismatch: %v", err)
			}
			if code != exitScriptFailed || stdout.Len() != 0 || diagnostic.Status != "digest_mismatch" ||
				diagnostic.ExpectedDigest != report.Digest || len(diagnostic.ObservedDigest) != 64 || diagnostic.ObservedDigest == report.Digest {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want digest mismatch and no intent", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestSnapshotPreviewCanonicalizesJSONFormattingAndSnapshotOrder(t *testing.T) {
	file := writeTemp(t, t.TempDir(), "original.json", snapshotFacts)
	first := requirePreview(t, snapshotPreviewArgs(file, "demo", "before-upgrade"))
	reordered := strings.Replace(snapshotFacts, `"old-snapshot","first"`, `"first","old-snapshot"`, 1)
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(reordered)); err != nil {
		t.Fatal(err)
	}
	file = writeTemp(t, t.TempDir(), "canonical.json", compact.String())
	again := requirePreview(t, append(snapshotPreviewArgs(file, "demo", "before-upgrade"), "--expect", first.Digest))
	if again.Digest != first.Digest {
		t.Fatalf("digest changed for equivalent facts: %s to %s", first.Digest, again.Digest)
	}
}

func TestSnapshotPreviewRejectsInvalidFactsWithoutAnIntent(t *testing.T) {
	for _, tc := range []struct {
		label, facts, reason string
	}{
		{"malformed JSON", `{"config":`, "invalid snapshot facts"},
		{"trailing JSON", snapshotFacts + `{}`, "unexpected data"},
		{"duplicate object", strings.Replace(snapshotFacts, `"config":`, `"config":{},"config":`, 1), "unique JSON object keys"},
		{"duplicate escaped field", strings.Replace(snapshotFacts, `"target":`, `"t\u0061rget":"example","target":`, 1), "unique JSON object keys"},
		{"field casing", strings.Replace(snapshotFacts, `"target":`, `"TARGET":`, 1), "target is required"},
		{"unexpected raw config field", strings.Replace(snapshotFacts, `"lock":""`, `"lock":"","args":"raw-source-marker"`, 1), "unexpected field"},
		{"incomplete config", strings.Replace(snapshotFacts, `"lock":"","complete":true`, `"lock":"","complete":false`, 1), "requires complete"},
		{"incomplete snapshots", strings.Replace(snapshotFacts, `"first"],"complete":true`, `"first"],"complete":false`, 1), "requires complete"},
		{"absent completeness", strings.Replace(snapshotFacts, `,"complete":true`, "", 1), "complete is required"},
		{"unknown lock status", strings.Replace(snapshotFacts, `"lock":""`, `"lock":null`, 1), "lock is required"},
		{"config lock", strings.Replace(snapshotFacts, `"lock":""`, `"lock":"backup"`, 1), "reports a lock"},
		{"bogus revision", strings.Replace(snapshotFacts, "0123456789", "abcdefghij", 1), "40-digit hexadecimal"},
		{"unknown list", strings.Replace(snapshotFacts, `["old-snapshot","first"]`, `null`, 1), "names is required"},
		{"duplicate snapshot", strings.Replace(snapshotFacts, `"first"`, `"old-snapshot"`, 1), "duplicate name"},
		{"snapshot collision", strings.Replace(snapshotFacts, `"first"`, `"before-upgrade"`, 1), "already exists"},
		{"invalid snapshot row", strings.Replace(snapshotFacts, `"first"`, `null`, 1), "invalid name"},
		{"different target", strings.Replace(snapshotFacts, `"example"`, `"other"`, 1), "different guests"},
		{"different node", strings.Replace(snapshotFacts, "example-node", "other-node", 1), "different guests"},
		{"different VMID", strings.Replace(snapshotFacts, `"100"`, `"101"`, 1), "different guests"},
		{"different VM type", strings.Replace(snapshotFacts, `"qemu"`, `"lxc"`, 1), "different guests"},
		{"unsupported VM type", strings.ReplaceAll(snapshotFacts, `"qemu"`, `"lxc"`), "requires a QEMU guest"},
		{"numeric VMID", strings.ReplaceAll(snapshotFacts, `"100"`, `100`), "wrong JSON type"},
		{"noncanonical VMID", strings.ReplaceAll(snapshotFacts, `"100"`, `"0100"`), "decimal string VMID"},
		{"address as target", strings.ReplaceAll(snapshotFacts, `"example"`, `"https://example.invalid"`), "target alias"},
		{"escaped control", strings.Replace(snapshotFacts, "example-guest", `example\u0000guest`, 1), "printable guest name"},
		{"escaped format control", strings.Replace(snapshotFacts, "example-guest", `example\u202eguest`, 1), "printable guest name"},
		{"invalid Unicode escape", strings.Replace(snapshotFacts, "example-guest", `example\ud800guest`, 1), "printable guest name"},
		{"invalid UTF-8", strings.Replace(snapshotFacts, "example-guest", "example\xffguest", 1), "UTF-8 JSON"},
		{"oversized input", snapshotFacts + strings.Repeat(" ", preview.MaxSnapshotFactsBytes), "no larger than"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			facts := writeTemp(t, t.TempDir(), "facts.json", tc.facts)
			assertSnapshotPreviewUsage(t, snapshotPreviewArgs(facts, "demo", "before-upgrade"), tc.reason)
		})
	}
}

func TestSnapshotPreviewRejectsInvalidFlagsWithoutAnIntent(t *testing.T) {
	facts := writeTemp(t, t.TempDir(), "facts.json", snapshotFacts)
	for _, tc := range []struct {
		label, session, name, reason string
		extra                        []string
	}{
		{"reserved current", "demo", "current", "invalid snapshot name", nil},
		{"reserved current variant", "demo", "Current", "invalid snapshot name", nil},
		{"unsafe name", "demo", "before upgrade", "invalid snapshot name", nil},
		{"session control", "test\nsession", "before-upgrade", "printable session", nil},
		{"empty expected digest", "demo", "before-upgrade", "SHA-256 hex digest", []string{"--expect="}},
		{"invalid expected digest", "demo", "before-upgrade", "SHA-256 hex digest", []string{"--expect", "abc"}},
		{"repeat expectation", "demo", "before-upgrade", "accepts --expect once", []string{"--expect", "bad", "--expect", strings.Repeat("0", 64)}},
		{"fixture mode mixed in", "demo", "before-upgrade", "accepts no fixture or script", []string{"--fixture="}},
		{"script mixed in", "demo", "before-upgrade", "accepts no fixture or script", []string{"snapshot.ts"}},
		{"live configuration", "demo", "before-upgrade", "flag provided but not defined", []string{"--config", "example.yaml"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			args := append(snapshotPreviewArgs(facts, tc.session, tc.name), tc.extra...)
			assertSnapshotPreviewUsage(t, args, tc.reason)
		})
	}
}

func snapshotPreviewArgs(path, session, name string) []string {
	return []string{"preview", "--snapshot-facts", path, "--session", session, "--snapshot-name", name}
}

func assertSnapshotPreviewUsage(t *testing.T, args []string, reason string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	if code != exitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), reason) ||
		strings.Contains(stderr.String(), "raw-source-marker") || strings.Contains(stderr.String(), "proxmox_write_create_snapshot") {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want validation error matching %q and no intent", code, stdout.String(), stderr.String(), reason)
	}
}
