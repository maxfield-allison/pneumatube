package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
)

const sampleDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestHintsProposalRoundTripsThroughInspectWithoutPayloads(t *testing.T) {
	denotest.Require(t)
	first := writeTemp(t, t.TempDir(), "first.json", `{
		"version":1,"language":"typescript","source_sha256":"`+sampleDigest+`",
		"functions":["always_fails","echo","read_object","read_array","read_status"],
		"calls":[
			{"function":"echo","arguments":{"text":"private-argument"},"result":"private-result"},
			{"function":"read_object","arguments":{},"result":{"private-key":1,"other":{"inside":"private-nested"}}},
			{"function":"read_array","arguments":{},"result":[]},
			{"function":"read_status","arguments":{},"result":null},
			{"function":"always_fails","arguments":{},"error":"private-error"}
		]
	}`)
	second := writeTemp(t, t.TempDir(), "second.json", `{
		"version":1,"language":"typescript","source_sha256":"`+sampleDigest+`",
		"functions":["read_array","read_status"],
		"calls":[
			{"function":"read_array","arguments":{},"result":[4,2.5,"private-array"]},
			{"function":"read_status","arguments":{},"result":false}
		]
	}`)
	status, proposed, diagnostics := runCLI("hints", first, second)
	if status != exitOK || diagnostics != "" || strings.Contains(proposed, "private-") ||
		strings.Contains(proposed, "always_fails") {
		t.Fatalf("proposal: status=%d stdout=%s stderr=%s", status, proposed, diagnostics)
	}
	hints, err := catalogue.ParseHints([]byte(proposed))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"echo": "string", "read_object": "object with values of type integer | object",
		"read_array": "array<number | string>", "read_status": "boolean | null",
	} {
		hint, ok := hints.For(name)
		if !ok || hint.Returns != want {
			t.Fatalf("hint for %s: %+v, want %q", name, hint, want)
		}
	}
	hintPath := writeTemp(t, t.TempDir(), "proposed.yaml", proposed)
	config := writeConfig(t, startFake(t, cliSecret), fmt.Sprintf("hints_file: %q\n", hintPath))
	status, described, diagnostics := runCLI("inspect", "--config", config, "--describe", "echo")
	if status != exitOK || !strings.Contains(described, "Promise<string>") {
		t.Fatalf("inspect: status=%d stdout=%s stderr=%s", status, described, diagnostics)
	}
}

func TestHintsRejectsARecordingWithoutSuccessfulResults(t *testing.T) {
	path := writeTemp(t, t.TempDir(), "error-only.json", `{
		"version":1,"language":"python","source_sha256":"`+sampleDigest+`",
		"functions":["read"],"calls":[{"function":"read","arguments":{},"error":"private-error"}]
	}`)
	status, output, diagnostics := runCLI("hints", path)
	if status != exitUsage || output != "" || !strings.Contains(diagnostics, "no successful tool results") {
		t.Fatalf("status=%d stdout=%s stderr=%s", status, output, diagnostics)
	}
}

func TestHintsInvalidInputDiagnosticsOmitUntrustedRecordingContent(t *testing.T) {
	for _, body := range []string{
		`{"private-key-must-not-be-emitted":true}`,
		`{"version":1,"language":"python","source_sha256":"` + sampleDigest + `","functions":["private name must not be emitted"],"calls":[]}`,
	} {
		path := writeTemp(t, t.TempDir(), "invalid.json", body)
		status, output, diagnostics := runCLI("hints", path)
		if status != exitUsage || output != "" || strings.Contains(diagnostics, "private") ||
			!strings.Contains(diagnostics, "invalid or unsupported recording") {
			t.Fatalf("status=%d stdout=%s stderr=%s", status, output, diagnostics)
		}
	}
}
