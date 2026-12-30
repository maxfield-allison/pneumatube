package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/recording"
)

func TestRecordConfiguredMCPRunAndReplayAfterUpstreamStops(t *testing.T) {
	denotest.Require(t)
	upstream := httptest.NewServer(fakemcp.RequireHeader("X-Test-Token", cliSecret, fakemcp.Handler(fakemcp.Options{})))
	t.Cleanup(upstream.Close)
	config := writeConfig(t, upstream.URL, "policy:\n  allow: [echo, always_fails]\n")
	dir := t.TempDir()
	code := `const a = await echo({text: "first"});
const b = await echo({text: "second"});
try { await always_fails({}); } catch (e) { return [a, b, e.message]; }`
	script := writeTemp(t, dir, "script.ts", code)
	path := filepath.Join(dir, "take.json")

	status, output, diagnostics := runCLI("run", "--config", config, "--record", path, script)
	if status != 0 || diagnostics != "" {
		t.Fatalf("record: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	const want = `["echo: first","echo: second","backend exploded: code 42"]`
	assertRecordedValue(t, output, want)
	upstream.Close()

	trace, err := recording.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if trace.Version != 1 || trace.SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(code))) ||
		len(trace.Calls) != 3 || string(trace.Calls[1].Arguments) != `{"text":"second"}` ||
		string(trace.Calls[2].Error) != `"backend exploded: code 42"` {
		t.Fatalf("wrong persisted trace: %+v", trace)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("recording mode = %v, want 0600", info.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(cliSecret)) {
		t.Fatal("recording retained the upstream auth header")
	}

	status, output, diagnostics = runCLI("run", "--replay", path, script)
	if status != 0 || diagnostics != "" {
		t.Fatalf("replay: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	assertRecordedValue(t, output, want)

	for _, scenario := range []struct{ name, script, want string }{
		{"changed arguments", `try { await echo({text:"different"}); } catch (_) {} return "caught";`, "does not match"},
		{"unused calls", `return "early";`, "used 0 of 3"},
		{"extra call", `await echo({text:"first"}); await echo({text:"second"});
try { await always_fails({}); } catch (_) {}
try { await echo({text:"third"}); } catch (_) {} return "caught";`, "unexpected replay call 4"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			script := writeTemp(t, t.TempDir(), "edited.ts", scenario.script)
			status, output, diagnostics := runCLI("run", "--replay", path, script)
			result := decodeResult(t, []byte(output))
			if status != exitScriptFailed || result["ok"] != false || !strings.Contains(diagnostics, scenario.want) {
				t.Fatalf("divergence: status=%d output=%s stderr=%s", status, output, diagnostics)
			}
		})
	}
}

func assertRecordedValue(t *testing.T, output, want string) {
	t.Helper()
	r := decodeResult(t, []byte(output))
	if r["ok"] != true || string(mustMarshal(t, r["result"])) != want {
		t.Fatalf("result = %s, want %s", output, want)
	}
}

func TestRecordingDestinationAndWriteProfileAreRefused(t *testing.T) {
	dir := t.TempDir()
	config := writeConfig(t, startFake(t, cliSecret), "policy:\n  allow_writes: [create_item]\n")
	script := writeTemp(t, dir, "script.ts", `return await create_item({title:"fixture"});`)
	exists := writeTemp(t, dir, "existing.json", "keep this")
	untouched := filepath.Join(dir, "unpublished.json")
	for _, tc := range []struct{ path, want string }{
		{exists, "already exists"},
		{untouched, "requires a read-only profile"},
	} {
		status, output, diagnostics := runCLI("run", "--config", config, "--record", tc.path, script)
		if status != exitUsage || output != "" || !strings.Contains(diagnostics, tc.want) {
			t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
		}
	}
	body, err := os.ReadFile(exists)
	if err != nil || string(body) != "keep this" {
		t.Fatalf("existing file changed: %v %q", err, body)
	}
	if _, err := os.Stat(untouched); !os.IsNotExist(err) {
		t.Fatalf("unexpected publication: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(dir, ".pneumatube-recording-*")); err != nil || len(matches) != 0 {
		t.Fatalf("staging files left behind: %v %v", matches, err)
	}
}

func TestFixtureRecordingPreservesNullAndMatchesReorderedObjectKeys(t *testing.T) {
	denotest.Require(t)
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "fixture.json", `{"get_value":null}`)
	script := writeTemp(t, dir, "record.ts", `return await get_value({b: [1, 2], a: {x: true}});`)
	path := filepath.Join(dir, "replay.json")
	status, output, diagnostics := runCLI("run", "--language", "typescript", "--fixture", fixture, "--record", path, script)
	if status != 0 || diagnostics != "" {
		t.Fatalf("record: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	assertRecordedValue(t, output, "null")
	edited := writeTemp(t, dir, "replay.ts", `return await get_value({a: {x: true}, b: [1, 2]});`)
	status, output, diagnostics = runCLI("run", "--replay", path, edited)
	if status != 0 || diagnostics != "" {
		t.Fatalf("replay: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	assertRecordedValue(t, output, "null")

	status, _, diagnostics = runCLI("run", "--replay", path, "--runner", "127.0.0.1:1", edited)
	if status != exitUsage || !strings.Contains(diagnostics, "--replay cannot be combined") {
		t.Fatalf("network runner with replay: status=%d stderr=%s", status, diagnostics)
	}
}

func TestReplayDoesNotEquateLoneSurrogatesWithReplacementCharacters(t *testing.T) {
	denotest.Require(t)
	dir := t.TempDir()
	fixture := writeTemp(t, dir, "fixture.json", `{"get_value":1}`)
	program := writeTemp(t, dir, "record.ts", `return await get_value({ "�": "�" });`)
	path := filepath.Join(dir, "replay.json")
	status, output, diagnostics := runCLI("run", "--language", "typescript", "--fixture", fixture, "--record", path, program)
	if status != 0 {
		t.Fatalf("record: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	for _, args := range []string{
		`{ [String.fromCharCode(0xd800)]: "�" }`,
		`{ "�": String.fromCharCode(0xdc00) }`,
	} {
		script := writeTemp(t, t.TempDir(), "edit.ts", `try { return await get_value(`+args+`); } catch (_) { return "caught"; }`)
		status, output, diagnostics := runCLI("run", "--replay", path, script)
		result := decodeResult(t, []byte(output))
		if status != exitScriptFailed || result["ok"] != false || !strings.Contains(diagnostics, "does not match") {
			t.Fatalf("lone surrogate matched: status=%d output=%s stderr=%s", status, output, diagnostics)
		}
	}
}

func TestRecordDoesNotPublishWhenTheRunnerRefusesToStartTheScript(t *testing.T) {
	denotest.Require(t)
	config := writeConfig(t, startFake(t, cliSecret), "limits:\n  max_code_bytes: 4\n")
	dir := t.TempDir()
	program := writeTemp(t, dir, "program.ts", "return 42;")
	path := filepath.Join(dir, "replay.json")
	status, output, diagnostics := runCLI("run", "--config", config, "--record", path, program)
	if status == 0 || !strings.Contains(output, "code_too_large") || !strings.Contains(diagnostics, "cannot be recorded") {
		t.Fatalf("preflight: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("trace was published for a refused script: %v", err)
	}
}
