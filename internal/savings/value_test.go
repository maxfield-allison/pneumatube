package savings_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/savings"
)

func read(t *testing.T, log string, opts savings.Options) *savings.Report {
	t.Helper()
	if opts.BytesPerToken == 0 {
		opts.BytesPerToken = 4
	}
	report, err := savings.Read(context.Background(), strings.NewReader(log), opts)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return report
}

func ptr(v float64) *float64 { return &v }

const chainedRun = `{"msg":"script","profile":"p","request_id":"chain","outcome":"ok","calls":3,"result_bytes":50,"result_truncated":false,"logs_truncated":false,"code_bytes":80,"upstream_value_bytes":600,"call_bytes":[100,200,300],"warnings":["no_return"]}`

func TestReadComputesTheValueOfARunFromTheSizesTheScriptRowCarries(t *testing.T) {
	report := read(t, chainedRun, savings.Options{})

	got := report.Runs[0].Value
	if got == nil {
		t.Fatal("the run has no value accounting")
	}
	// 100*3 + 200*2 + 300*1 = 1000 minus 50 returned is 950; 600 read minus 50 returned is 550.
	if !got.RoundsAssumedSerial || got.Rounds != 3 {
		t.Errorf("rounds = %d, assumed serial = %v, want a line with no rounds taken as a chain of 3", got.Rounds, got.RoundsAssumedSerial)
	}
	if got.Calls != 3 || got.UpstreamValueBytes != 600 || got.ReturnedBytes != 50 || got.WithheldBytes != 550 ||
		got.CompoundedBytes == nil || *got.CompoundedBytes != 950 || got.ModelTurnsAvoided != 2 || got.CodeBytes != 80 {
		t.Errorf("value = %+v, want 3 calls, 600 read, 50 returned, 550 withheld, 950 compounded, 2 turns and 80 code bytes", got)
	}
	if got.EstimatedWithheldTokens != 137.5 || got.EstimatedCompoundedTokens == nil || *got.EstimatedCompoundedTokens != 237.5 || got.EstimatedCodeTokens != 20 {
		t.Errorf("tokens = %v, %v and %v, want 137.5, 237.5 and 20 at 4 bytes per token", got.EstimatedWithheldTokens, got.EstimatedCompoundedTokens, got.EstimatedCodeTokens)
	}
	if len(got.Warnings) != 1 || got.Warnings[0] != "no_return" || got.ErrorKind != nil {
		t.Errorf("warnings = %v, error kind = %v, want the one warning and no error", got.Warnings, got.ErrorKind)
	}
}

func TestReadNetsTheScriptCodeAgainstTheSavingsAndKeepsFailedRunsOutOfThem(t *testing.T) {
	log := chainedRun + "\n" +
		`{"msg":"script","profile":"p","request_id":"failed","outcome":"script_error","calls":1,"result_bytes":0,"result_truncated":false,"logs_truncated":false,"code_bytes":40,"upstream_value_bytes":1000,"call_bytes":[1000],"error_kind":"reference"}` + "\n" +
		`{"msg":"script","profile":"p","request_id":"refused","outcome":"busy","calls":0,"result_bytes":0,"result_truncated":false,"logs_truncated":false,"code_bytes":20,"error_kind":"refused"}`

	report := read(t, log, savings.Options{})

	got := report.Profiles[0].Value
	if got == nil {
		t.Fatal("the profile has no value totals")
	}
	if got.SerialAssumedRuns != 1 || got.NetModelTurns != 0 {
		t.Errorf("serial assumed runs = %d, net turns = %d, want 1 and 0 (2 turns avoided, 2 failed runs)", got.SerialAssumedRuns, got.NetModelTurns)
	}
	if got.Runs != 3 || got.SuccessfulRuns != 1 || got.FailedRuns != 2 {
		t.Errorf("runs = %d, successful = %d, failed = %d, want 3, 1 and 2", got.Runs, got.SuccessfulRuns, got.FailedRuns)
	}
	// Only the run that returned a value saves: 550 withheld and 950 compounded. Every run's code is overhead: 80 + 40 + 20.
	if got.WithheldBytes != 550 || got.CompoundedBytes != 950 || got.ModelTurnsAvoided != 2 || got.CodeBytes != 140 || got.FailedCodeBytes != 60 {
		t.Errorf("totals = %+v, want 550 withheld, 950 compounded, 2 turns, 140 code bytes of which 60 failed", got)
	}
	if got.EstimatedNetTokensUnweighted != 102.5 || got.EstimatedNetCompoundedTokensUnweighted != 202.5 {
		t.Errorf("net = %v and %v, want 102.5 and 202.5 (137.5 and 237.5 saved, 35 of code)", got.EstimatedNetTokensUnweighted, got.EstimatedNetCompoundedTokensUnweighted)
	}
}

func TestReadPricesSavingsAtTheInputPriceAndCodeAtTheOutputPrice(t *testing.T) {
	report := read(t, chainedRun, savings.Options{PricePerMillionTokens: ptr(4), OutputPricePerMillionTokens: ptr(20)})

	run, profile := report.Runs[0].Value, report.Profiles[0].Value
	// 137.5 tokens at 4 per million, 237.5 at 4 and 20 code tokens at 20.
	if run.EstimatedWithheldCost == nil || *run.EstimatedWithheldCost != 0.00055 || run.EstimatedCodeCost == nil || *run.EstimatedCodeCost != 0.0004 {
		t.Errorf("run costs = %v and %v, want 0.00055 and 0.0004", run.EstimatedWithheldCost, run.EstimatedCodeCost)
	}
	if profile.EstimatedNetCost == nil || *profile.EstimatedNetCost < 0.00014999 || *profile.EstimatedNetCost > 0.00015001 {
		t.Errorf("net cost = %v, want about 0.00015", profile.EstimatedNetCost)
	}
	if report.OutputPricePerMillionTokens == nil || *report.OutputPricePerMillionTokens != 20 {
		t.Errorf("output price = %v, want 20", report.OutputPricePerMillionTokens)
	}
}

func TestReadLeavesTheNetCostNullWithoutBothPrices(t *testing.T) {
	report := read(t, chainedRun, savings.Options{PricePerMillionTokens: ptr(4)})

	profile := report.Profiles[0].Value
	if profile.EstimatedWithheldCost == nil || profile.EstimatedCodeCost != nil || profile.EstimatedNetCost != nil {
		t.Errorf("costs = %v, %v and %v, want the saving priced and the code and net costs null", profile.EstimatedWithheldCost, profile.EstimatedCodeCost, profile.EstimatedNetCost)
	}
}

func TestReadLeavesTheValueNullForALogThatPredatesIt(t *testing.T) {
	log := `{"msg":"script","profile":"p","request_id":"old","outcome":"ok","calls":0,"result_bytes":8,"result_truncated":false,"logs_truncated":false}`

	report := read(t, log, savings.Options{})

	if report.Runs[0].Value != nil || report.Profiles[0].Value != nil {
		t.Errorf("value = %v and %v, want null for a run with no value fields", report.Runs[0].Value, report.Profiles[0].Value)
	}
	if !report.Runs[0].Complete || report.Runs[0].DeltaBytes == nil || *report.Runs[0].DeltaBytes != -8 {
		t.Errorf("run = %+v, want the existing accounting unchanged", report.Runs[0])
	}
}

func TestReadFallsBackToTheDirectFigureWhenTheCallSizesWereCut(t *testing.T) {
	log := `{"msg":"script","profile":"p","request_id":"long","outcome":"ok","calls":300,"result_bytes":100,"result_truncated":false,"logs_truncated":false,"code_bytes":10,"upstream_value_bytes":5000,"call_bytes_cut":true}`

	report := read(t, log, savings.Options{})

	run, profile := report.Runs[0].Value, report.Profiles[0].Value
	if run.CallBytes != nil || run.CompoundedBytes != nil || run.WithheldBytes != 4900 || run.ModelTurnsAvoided != 299 {
		t.Errorf("run = %+v, want 4900 withheld, 299 turns and no compounded figure", run)
	}
	if profile.CompoundedBytes != 4900 || profile.CompoundedFallbackRuns != 1 {
		t.Errorf("profile = %+v, want the withheld bytes standing in for the compounded figure in one run", profile)
	}
}

func TestReadCountsOmittedCallsAsCallsWithNoSize(t *testing.T) {
	log := `{"msg":"script","profile":"p","request_id":"omitted","outcome":"ok","calls":4,"result_bytes":0,"result_truncated":false,"logs_truncated":false,"code_bytes":10,"upstream_value_bytes":200,"call_bytes":[100,100],"calls_omitted":2}`

	report := read(t, log, savings.Options{})

	run := report.Runs[0].Value
	// Four calls: 100*4 + 100*3 = 700.
	if run.Calls != 4 || run.CompoundedBytes == nil || *run.CompoundedBytes != 700 || run.ModelTurnsAvoided != 3 {
		t.Errorf("run = %+v, want 4 calls, 700 compounded and 3 turns", run)
	}
}

const rowHead = `{"msg":"script","profile":"p","request_id":"r","outcome":"ok",`

func TestReadUsesTheRoundsTheScriptRowCarries(t *testing.T) {
	tests := []struct {
		name       string
		fields     string
		returned   int
		compounded int64
		turns      int
		rounds     int
	}{
		{
			name:   "a chain of three is three rounds",
			fields: `"calls":3,"call_bytes":[100,200,300],"call_rounds":[1,2,3],"rounds":3,"upstream_value_bytes":600`, returned: 50,
			compounded: 950, turns: 2, rounds: 3,
		},
		{
			name:   "an eight-way fan-out is one round and avoids no turn",
			fields: `"calls":8,"call_bytes":[100,100,100,100,100,100,100,100],"call_rounds":[1,1,1,1,1,1,1,1],"rounds":1,"upstream_value_bytes":800`, returned: 50,
			compounded: 750, turns: 0, rounds: 1,
		},
		{
			name:   "a fan-out followed by a dependent call is two rounds",
			fields: `"calls":4,"call_bytes":[100,200,300,400],"call_rounds":[1,1,1,2],"rounds":2,"upstream_value_bytes":1000`, returned: 10,
			compounded: 1590, turns: 1, rounds: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := rowHead + `"result_bytes":` + strconv.Itoa(tt.returned) + `,"result_truncated":false,"logs_truncated":false,"code_bytes":10,` + tt.fields + `}`

			got := read(t, log, savings.Options{}).Runs[0].Value

			if got.RoundsAssumedSerial || got.Rounds != tt.rounds || got.CompoundedBytes == nil || *got.CompoundedBytes != tt.compounded || got.ModelTurnsAvoided != tt.turns {
				t.Errorf("value = %+v, want %d rounds, %d compounded and %d turns avoided", got, tt.rounds, tt.compounded, tt.turns)
			}
		})
	}
}

func TestReadTakesTheRoundsOfACutLineFromItsRoundsField(t *testing.T) {
	log := rowHead + `"calls":300,"result_bytes":100,"result_truncated":false,"logs_truncated":false,"code_bytes":10,"upstream_value_bytes":5000,"call_bytes_cut":true,"rounds":3}`

	run := read(t, log, savings.Options{}).Runs[0].Value

	if run.Rounds != 3 || run.RoundsAssumedSerial || run.ModelTurnsAvoided != 2 {
		t.Errorf("run = %+v, want 3 rounds and 2 turns avoided", run)
	}
}

func TestReadRefusesValueFieldsThatAreNotCounts(t *testing.T) {
	for name, field := range map[string]string{
		"a negative code size":      `"code_bytes":-1`,
		"a negative call size":      `"call_bytes":[5,-1]`,
		"a negative round":          `"call_bytes":[5,1],"call_rounds":[1,-1]`,
		"rounds that do not match":  `"call_bytes":[5,1],"call_rounds":[1]`,
		"a negative round count":    `"rounds":-1`,
		"too many call sizes":       `"call_bytes":[` + strings.Repeat("1,", 4096) + `1]`,
		"a warning that is a novel": `"warnings":["` + strings.Repeat("w", 33) + `"]`,
	} {
		t.Run(name, func(t *testing.T) {
			log := `{"msg":"script","profile":"p","request_id":"r","outcome":"ok","calls":0,"result_bytes":0,"result_truncated":false,"logs_truncated":false,` + field + `}`

			if _, err := savings.Read(context.Background(), strings.NewReader(log), savings.Options{BytesPerToken: 4}); err == nil {
				t.Error("Read accepted the row")
			}
		})
	}
}

func TestReadRefusesANegativeOutputPrice(t *testing.T) {
	_, err := savings.Read(context.Background(), strings.NewReader(chainedRun), savings.Options{BytesPerToken: 4, OutputPricePerMillionTokens: ptr(-1)})

	if err == nil {
		t.Error("Read accepted a negative output price")
	}
}
