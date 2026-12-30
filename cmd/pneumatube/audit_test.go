package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// auditReport is the part of the audit report these tests read.
type auditReport struct {
	Calls  int `json:"calls"`
	Values struct {
		Total, Copied, Composed, Derived int
		WithPlaceholder                  int `json:"with_placeholder"`
	} `json:"values"`
	Placeholders []struct {
		Text  string `json:"text"`
		Count int    `json:"count"`
	} `json:"placeholders"`
	Derived []struct{ Path, Value string } `json:"derived"`
}

// recordScript records one run of code against the fake upstream and returns the script and
// recording paths. The upstream is closed before it returns, so an audit that reached for it
// would fail.
func recordScript(t *testing.T, code string) (script, recordingPath string) {
	t.Helper()
	denotest.Require(t)
	upstream := httptest.NewServer(fakemcp.RequireHeader("X-Test-Token", cliSecret, fakemcp.Handler(fakemcp.Options{})))
	defer upstream.Close()
	config := writeConfig(t, upstream.URL, "policy:\n  allow: [list_items, get_user]\n")
	dir := t.TempDir()
	script = writeTemp(t, dir, "script.ts", code)
	recordingPath = filepath.Join(dir, "take.json")
	if status, output, diagnostics := runCLI("run", "--config", config, "--record", recordingPath, script); status != 0 {
		t.Fatalf("record: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	return script, recordingPath
}

func TestAuditReportsCopiedComposedAndDerivedValuesOfARecordedRun(t *testing.T) {
	script, take := recordScript(t, `const r = await list_items({status: "open"});
const u = await get_user({id: r.items[0].owner_id});
return {title: r.items[0].title, owner: u.name, pair: u.name + "=" + r.items[0].title, open: r.items.length + 1000};`)

	status, output, diagnostics := runCLI("audit", "--replay", take, script)

	if status != 0 || diagnostics != "" {
		t.Fatalf("audit: status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report auditReport
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, output)
	}
	if report.Calls != 2 || report.Values.Total != 4 || report.Values.Copied != 2 || report.Values.Composed != 1 || report.Values.Derived != 1 {
		t.Errorf("report = %+v, want 2 calls and 2 copied, 1 composed, 1 derived value", report)
	}
	if len(report.Derived) != 1 || report.Derived[0].Path != "$.open" {
		t.Errorf("derived = %+v, want only the computed count at $.open", report.Derived)
	}
	if len(report.Placeholders) != 0 {
		t.Errorf("placeholders = %+v, want none", report.Placeholders)
	}
}

func TestAuditExitsOneWhenTheResultHoldsAMissingValueAsText(t *testing.T) {
	script, take := recordScript(t, `const u = await get_user({id: 7}); return ["name=" + u.name, "email=" + u.email];`)

	status, output, _ := runCLI("audit", "--replay", take, script)

	var report auditReport
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, output)
	}
	if status != 1 || len(report.Placeholders) != 1 || report.Placeholders[0].Text != "undefined" || report.Placeholders[0].Count != 1 || report.Values.WithPlaceholder != 1 {
		t.Errorf("status = %d, report = %+v; want status 1 and one value holding undefined", status, report)
	}
}

func TestAuditRefusesAScriptThatLeavesTheRecording(t *testing.T) {
	script, take := recordScript(t, `const u = await get_user({id: 7}); return u.name;`)
	changed := writeTemp(t, filepath.Dir(script), "changed.ts", `const u = await get_user({id: 8}); return u.name;`)

	status, output, diagnostics := runCLI("audit", "--replay", take, changed)

	if status != 1 || output != "" || !strings.Contains(diagnostics, "the script left the recording") {
		t.Errorf("status = %d, output = %q, stderr = %q; want status 1, no report and the reason", status, output, diagnostics)
	}
}

func TestCLIPrintsScriptErrorsWithTerminalControlsEscaped(t *testing.T) {
	script, take := recordScript(t, "return 1;")
	changed := writeTemp(t, filepath.Dir(script), "changed.ts", `throw new Error("fixture\u0001\u007f\u0085\u009f");`)
	want := `fixture\u0001\u007f\u0085\u009f`

	t.Run("audit error", func(t *testing.T) {
		code, _, diagnostics := runCLI("audit", "--replay", take, changed)
		if code != 1 || !strings.Contains(diagnostics, want) {
			t.Errorf("code = %d, stderr = %q; want the escaped script failure", code, diagnostics)
		}
	})
	t.Run("run result JSON", func(t *testing.T) {
		code, output, _ := runCLI("run", "--language", "typescript", changed)
		if code != 1 || !strings.Contains(output, want) {
			t.Fatalf("code = %d, output = %q; want the escaped script failure in JSON", code, output)
		}
		var res struct {
			Error struct{ Message string }
		}
		if err := json.Unmarshal([]byte(output), &res); err != nil || res.Error.Message != "fixture\u0001\u007f\u0085\u009f" {
			t.Errorf("JSON error message = %q, decode error = %v; want the original message", res.Error.Message, err)
		}
	})
}

func TestAuditUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no recording":            {"audit", "script.ts"},
		"no script":               {"audit", "--replay", "take.json"},
		"two scripts":             {"audit", "--replay", "take.json", "a.ts", "b.ts"},
		"bad timeout":             {"audit", "--replay", "take.json", "--timeout", "0s", "a.ts"},
		"samples and a recording": {"audit", "--samples", "dir", "--replay", "take.json"},
		"samples and a script":    {"audit", "--samples", "dir", "a.ts"},
	} {
		t.Run(name, func(t *testing.T) {
			if status, output, diagnostics := runCLI(args...); status != 2 || output != "" || !strings.Contains(diagnostics, "Usage: pneumatube audit") {
				t.Errorf("status = %d, output = %q, stderr = %q; want status 2 and the usage text", status, output, diagnostics)
			}
		})
	}
}

func TestAuditSamplesReportsEachSampleAndTheirTotals(t *testing.T) {
	dir := t.TempDir()
	for name, code := range map[string]string{
		"20260101T000000Z-aaaaaaaaaaaaaaaa": `const u = await get_user({id: 7}); return {owner: u.name};`,
		"20260101T000001Z-bbbbbbbbbbbbbbbb": `const u = await get_user({id: 8}); return ["name=" + u.name, "email=" + u.email];`,
	} {
		script, take := recordScript(t, code)
		for from, to := range map[string]string{script: name + ".ts", take: name + ".json"} {
			body, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, to), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A recording whose script is gone is reported, and does not stop the others.
	orphan, err := os.ReadFile(filepath.Join(dir, "20260101T000000Z-aaaaaaaaaaaaaaaa.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20260101T000002Z-cccccccccccccccc.json"), orphan, 0o600); err != nil {
		t.Fatal(err)
	}

	status, output, _ := runCLI("audit", "--samples", dir)

	var report struct {
		Samples []struct {
			Name   string
			Report *auditReport
			Error  string
		}
		Totals struct {
			Samples, Audited, Failed int
			WithPlaceholders         int `json:"with_placeholders"`
			Values                   struct{ Total, Copied int }
		}
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, output)
	}
	if status != 1 || report.Totals.Samples != 3 || report.Totals.Audited != 2 || report.Totals.Failed != 1 || report.Totals.WithPlaceholders != 1 {
		t.Errorf("status = %d, totals = %+v; want status 1, 3 samples, 2 audited, 1 failed, 1 with placeholders", status, report.Totals)
	}
	if report.Totals.Values.Total != 3 || report.Totals.Values.Copied != 1 {
		t.Errorf("total values = %+v, want 3 values of which 1 copied", report.Totals.Values)
	}
	if len(report.Samples) != 3 || report.Samples[0].Report == nil || report.Samples[1].Report == nil ||
		report.Samples[2].Report != nil || !strings.Contains(report.Samples[2].Error, "reading the script") {
		t.Errorf("samples = %+v, want two reports in name order and the orphan's error", report.Samples)
	}
}

func TestAuditSamplesOfACleanDirectoryExitsZero(t *testing.T) {
	dir := t.TempDir()
	script, take := recordScript(t, `const u = await get_user({id: 7}); return u.name;`)
	for from, to := range map[string]string{script: "one.ts", take: "one.json"} {
		body, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	status, _, diagnostics := runCLI("audit", "--samples", dir)

	if status != 0 || diagnostics != "" {
		t.Errorf("status = %d, stderr = %q; want status 0", status, diagnostics)
	}
}
