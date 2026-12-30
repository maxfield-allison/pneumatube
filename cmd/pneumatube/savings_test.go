package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/savings"
)

func TestSavingsCommandJoinsOutOfOrderRowsAndProfilesWithoutDoubleCounting(t *testing.T) {
	call := `{"msg":"call","time":"t1","profile":"small","request_id":"same","function":"get_item","origin":"up/get_item#1","outcome":"ok","bytes":100,"args":"private-marker","result":"private-marker"}`
	body := strings.Join([]string{
		call,
		`{"msg":"script","profile":"large","request_id":"same","outcome":"ok","calls":0,"result_bytes":8,"result_truncated":false,"logs_truncated":false}`,
		`{"msg":"script","profile":"small","request_id":"same","outcome":"ok","calls":2,"result_bytes":20,"result_truncated":false,"logs_truncated":false}`,
		call,
		`{"msg":"call","time":"t2","profile":"small","request_id":"same","function":"get_item","origin":"up/get_item#2","outcome":"ok","bytes":60}`,
		`{"msg":"catalogue loaded","functions":20,"calls":["metadata from another event"]}`,
	}, "\n")
	status, output, diagnostics := invokeSavings(t, body)
	if status != 0 || diagnostics != "" || strings.Contains(output, "private-marker") {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report savings.Report
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.Version != 1 || report.BytesPerToken != 4 || len(report.Runs) != 2 || len(report.Profiles) != 2 {
		t.Fatalf("report header: %+v", report)
	}
	large, small := report.Runs[0], report.Runs[1]
	if large.Profile != "large" || !large.Complete || large.DeltaBytes == nil || *large.DeltaBytes != -8 {
		t.Fatalf("zero-call report: %+v", large)
	}
	if small.Profile != "small" || !small.Complete || small.UpstreamValueBytes != 160 || small.ObservedCalls != 2 ||
		small.DuplicateRows != 1 || small.DeltaBytes == nil || *small.DeltaBytes != 140 ||
		small.EstimatedDeltaTokens == nil || *small.EstimatedDeltaTokens != 35 {
		t.Fatalf("joined report: %+v", small)
	}
	profile := report.Profiles[1]
	if profile.IncludedRuns != 1 || profile.ExcludedRuns != 0 || profile.DeltaBytes == nil || *profile.DeltaBytes != 140 {
		t.Fatalf("profile report: %+v", profile)
	}
}

func TestSavingsCommandKeepsIncompleteEvidenceOutOfProfileTotals(t *testing.T) {
	body := strings.Join([]string{
		`{"msg":"script","profile":"p","request_id":"missing","outcome":"ok","calls":2,"result_bytes":10,"result_truncated":false,"logs_truncated":false}`,
		`{"msg":"call","profile":"p","request_id":"missing","function":"get","origin":"up/get#1","outcome":"ok","bytes":100}`,
		`{"msg":"script","profile":"p","request_id":"truncated","outcome":"ok","calls":0,"result_bytes":10,"result_truncated":true,"logs_truncated":false}`,
		`{"msg":"script","profile":"p","request_id":"failed","outcome":"script_error","calls":1,"result_bytes":0,"result_truncated":false,"logs_truncated":false}`,
		`{"msg":"call","profile":"p","request_id":"failed","function":"get","outcome":"error","bytes":0}`,
		`{"msg":"call","profile":"q","request_id":"orphan","function":"get","origin":"up/get#1","outcome":"ok","bytes":20}`,
		`{"msg":"script","profile":"q","request_id":"conflict","outcome":"ok","calls":0,"result_bytes":8,"result_truncated":false,"logs_truncated":false}`,
		`{"msg":"script","profile":"q","request_id":"conflict","outcome":"ok","calls":0,"result_bytes":9,"result_truncated":false,"logs_truncated":false}`,
	}, "\n")
	status, output, diagnostics := invokeSavings(t, body, "--bytes-per-token", "2")
	if status != 0 || diagnostics != "" {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report savings.Report
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Runs) != 5 || report.BytesPerToken != 2 {
		t.Fatalf("runs=%+v", report.Runs)
	}
	for _, run := range report.Runs {
		if run.Complete || len(run.Issues) == 0 || run.DeltaBytes != nil || run.EstimatedDeltaTokens != nil {
			t.Fatalf("incomplete run contributed savings: %+v", run)
		}
	}
	for _, profile := range report.Profiles {
		if profile.IncludedRuns != 0 || profile.ExcludedRuns != profile.Runs || profile.DeltaBytes != nil ||
			profile.UpstreamValueBytes != nil {
			t.Fatalf("incomplete profile has totals: %+v", profile)
		}
	}
}

func TestSavingsCommandRefusesConflictingCallOriginsWithoutDoubleCountingBytes(t *testing.T) {
	body := `{"msg":"script","profile":"p","request_id":"r","outcome":"ok","calls":2,"result_bytes":10,"result_truncated":false,"logs_truncated":false}
{"msg":"call","profile":"p","request_id":"r","function":"get","origin":"up/get#1","outcome":"ok","bytes":100}
{"msg":"call","profile":"p","request_id":"r","function":"get","origin":"up/get#1","outcome":"ok","bytes":120}`
	status, output, diagnostics := invokeSavings(t, body)
	if status != 0 || diagnostics != "" {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report savings.Report
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	run := report.Runs[0]
	if run.Complete || run.UpstreamValueBytes != 100 || run.DeltaBytes != nil ||
		strings.Join(run.Issues, ",") != "conflicting_call_origin" {
		t.Fatalf("conflicting origin: %+v", run)
	}
}

func TestSavingsCommandRejectsMalformedAndOversizedRowsWithoutOutput(t *testing.T) {
	for _, body := range []string{
		"not json",
		"null",
		`{"msg":"call","profile":"p","request_id":"r","function":"get","outcome":"ok","bytes":-1}`,
		`{"msg":"script","profile":"p","request_id":"r","outcome":"ok","calls":0,"result_bytes":0}`,
		`{"msg":"ignored","payload":"` + strings.Repeat("x", 1<<20) + `"}`,
	} {
		status, output, diagnostics := invokeSavings(t, body)
		if status != 1 || output != "" || diagnostics == "" {
			t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
		}
	}
}

func TestSavingsCommandRejectsInvalidRatiosAndNoInput(t *testing.T) {
	for _, args := range [][]string{nil, {"--bytes-per-token", "0", "unused"}, {"--bytes-per-token", "NaN", "unused"}, {"--bytes-per-token", "+Inf", "unused"}} {
		var output, diagnostics bytes.Buffer
		status := savingsCommand(context.Background(), args, &output, &diagnostics)
		if status != 2 || output.Len() != 0 {
			t.Fatalf("args=%v status=%d output=%s", args, status, output.String())
		}
	}
}

func invokeSavings(t *testing.T, body string, args ...string) (int, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "execute.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var output, diagnostics bytes.Buffer
	status := savingsCommand(context.Background(), append(args, path), &output, &diagnostics)
	return status, output.String(), diagnostics.String()
}

const pricedRun = `{"msg":"script","profile":"p","request_id":"r","outcome":"ok","calls":1,"result_bytes":100,"result_truncated":false,"logs_truncated":false}
{"msg":"call","profile":"p","request_id":"r","function":"list","origin":"up/list#1","outcome":"ok","bytes":4000100}`

func TestSavingsCommandSkipsAndCountsThePlainLinesAServerLogStreamCarries(t *testing.T) {
	body := "pneumatube: serving MCP at http://127.0.0.1:8787/mcp\n\n" + pricedRun + "\n"
	status, output, diagnostics := invokeSavings(t, body)
	if status != 0 || diagnostics != "" {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report savings.Report
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.SkippedRows != 2 || len(report.Runs) != 1 || !report.Runs[0].Complete {
		t.Fatalf("report = %+v, want two skipped rows and one complete run", report)
	}
}

func TestSavingsCommandRejectsARowThatStartsAsAnObjectAndDoesNotParse(t *testing.T) {
	status, output, diagnostics := invokeSavings(t, pricedRun+"\n"+`{"msg":"call","profile":"p"`)
	if status != 1 || output != "" || !strings.Contains(diagnostics, "row 3") {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
}

func TestSavingsCommandPricesTheTokenEstimateOnlyWhenAPriceIsGiven(t *testing.T) {
	read := func(args ...string) savings.Report {
		t.Helper()
		status, output, diagnostics := invokeSavings(t, pricedRun, args...)
		if status != 0 {
			t.Fatalf("args=%v status=%d stderr=%s", args, status, diagnostics)
		}
		var report savings.Report
		if err := json.Unmarshal([]byte(output), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}

	unpriced := read()
	if unpriced.PricePerMillionTokens != nil || unpriced.Runs[0].EstimatedDeltaCost != nil || unpriced.Profiles[0].EstimatedDeltaCost != nil {
		t.Errorf("unpriced report = %+v, want null price and costs", unpriced)
	}

	// 4,000,000 bytes kept out at 4 bytes per token is 1,000,000 tokens, so the cost equals the price.
	priced := read("--price-per-million-tokens", "3")
	run, profile := priced.Runs[0], priced.Profiles[0]
	if priced.PricePerMillionTokens == nil || *priced.PricePerMillionTokens != 3 ||
		run.EstimatedDeltaCost == nil || *run.EstimatedDeltaCost != 3 ||
		profile.EstimatedDeltaCost == nil || *profile.EstimatedDeltaCost != 3 {
		t.Errorf("priced report = %+v, want a cost of 3 for the run and its profile", priced)
	}

	free := read("--price-per-million-tokens", "0")
	if free.Runs[0].EstimatedDeltaCost == nil || *free.Runs[0].EstimatedDeltaCost != 0 {
		t.Errorf("zero-price report = %+v, want a cost of 0, not null", free)
	}
}

func TestSavingsCommandRejectsAPriceThatIsNegativeOrNotANumber(t *testing.T) {
	for _, price := range []string{"-1", "NaN", "+Inf"} {
		var output, diagnostics bytes.Buffer
		status := savingsCommand(context.Background(), []string{"--price-per-million-tokens", price, "unused"}, &output, &diagnostics)
		if status != 2 || output.Len() != 0 {
			t.Errorf("price=%s status=%d output=%s", price, status, output.String())
		}
	}
}

func TestSavingsCommandAddsValueAccountingFromTheSizesTheServerLogs(t *testing.T) {
	body := `{"msg":"script","profile":"p","request_id":"r","outcome":"ok","calls":3,"result_bytes":50,"result_truncated":false,"logs_truncated":false,"code_bytes":80,"upstream_value_bytes":600,"call_bytes":[100,200,300]}`

	status, output, diagnostics := invokeSavings(t, body, "--price-per-million-tokens", "4", "--output-price-per-million-tokens", "20")

	if status != 0 || diagnostics != "" {
		t.Fatalf("status=%d output=%s stderr=%s", status, output, diagnostics)
	}
	var report savings.Report
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	value := report.Profiles[0].Value
	if value == nil || value.WithheldBytes != 550 || value.CompoundedBytes != 950 || value.ModelTurnsAvoided != 2 || value.CodeBytes != 80 ||
		value.EstimatedNetCost == nil || report.OutputPricePerMillionTokens == nil || *report.OutputPricePerMillionTokens != 20 {
		t.Errorf("profile value = %+v, want 550 withheld, 950 compounded, 2 turns, 80 code bytes and a net cost", value)
	}
}

func TestSavingsCommandRejectsAnOutputPriceThatIsNegativeOrNotANumber(t *testing.T) {
	for _, price := range []string{"-1", "NaN", "+Inf"} {
		var output, diagnostics bytes.Buffer
		status := savingsCommand(context.Background(), []string{"--output-price-per-million-tokens", price, "unused"}, &output, &diagnostics)
		if status != 2 || output.Len() != 0 {
			t.Errorf("price=%s status=%d output=%s", price, status, output.String())
		}
	}
}
