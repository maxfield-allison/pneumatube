package audit_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/audit"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// FuzzReport audits an arbitrary script result against an arbitrary recorded call result. The
// result is the script's own output and the call result is the upstream's, so neither is
// trusted. The audit must not panic, and the counts it reports must agree with each other.
func FuzzReport(f *testing.F) {
	for _, seed := range reportSeeds() {
		f.Add([]byte(seed[0]), []byte(seed[1]), uint8(0))
		f.Add([]byte(seed[0]), []byte(seed[1]), uint8(1))
	}
	f.Fuzz(func(t *testing.T, result, called []byte, mode uint8) {
		language := runner.TypeScript
		if mode%2 == 1 {
			language = runner.Python
		}
		recorded := &recording.Trace{
			Version: 1, Language: language, SourceSHA256: "ab",
			Calls: []recording.Call{{Function: "f", Arguments: json.RawMessage(`{}`), Result: called}},
		}
		report, err := audit.New(recorded, result, mode&2 != 0)
		if err != nil {
			return
		}
		v := report.Values
		if v.Total != v.Copied+v.Composed+v.Derived {
			t.Fatalf("total %d is not the sum of copied %d, composed %d and derived %d", v.Total, v.Copied, v.Composed, v.Derived)
		}
		if v.WithPlaceholder > v.Total || len(report.Derived) > 50 || len(report.PlaceholderValues) > 50 {
			t.Fatalf("counts disagree: %+v, %d derived findings, %d placeholder findings", v, len(report.Derived), len(report.PlaceholderValues))
		}
		if report.ResultBytes != len(result) || report.UpstreamBytes != len(called) {
			t.Fatalf("byte counts %d and %d do not match the inputs %d and %d", report.ResultBytes, report.UpstreamBytes, len(result), len(called))
		}
	})
}

// FuzzPlaceholders counts placeholder text in an arbitrary value; it must not panic and must not
// count more occurrences than the value has bytes.
func FuzzPlaceholders(f *testing.F) {
	for _, seed := range reportSeeds() {
		f.Add([]byte(seed[0]), uint8(0))
		f.Add([]byte(seed[0]), uint8(1))
	}
	f.Fuzz(func(t *testing.T, value []byte, mode uint8) {
		language := runner.TypeScript
		if mode%2 == 1 {
			language = runner.Python
		}
		total := 0
		for _, found := range audit.Placeholders(language, value) {
			if found.Count <= 0 || found.Text == "" {
				t.Fatalf("empty finding %+v", found)
			}
			total += found.Count
		}
		if total > len(value) {
			t.Fatalf("%d placeholders counted in %d bytes", total, len(value))
		}
	})
}

func reportSeeds() [][2]string {
	return [][2]string{
		{`{"title":"Fix login redirect","owner":"Ann","count":2}`, `{"items":[{"title":"Fix login redirect","owner_id":7},{"title":"Add export","owner_id":104}]}`},
		{`"owner=undefined"`, `"{\"id\": 7, \"name\": \"Ann\"}"`},
		{`["NaN","None","[object Object]","undefined"]`, `[]`},
		{`{"a":"x=1,y=2|z"}`, `"x"`},
		{`10`, `"104 and 3.10"`},
		{`{"a":1,"a":2}`, `{"a":1,"a":3}`},
		{`"` + "\x00\xff" + `"`, `"` + "\x00\xff" + `"`},
		{strings.Repeat("[", 5000) + strings.Repeat("]", 5000), strings.Repeat("[", 5000) + strings.Repeat("]", 5000)},
		{strings.Repeat(`{"k":`, 4000) + `"v"` + strings.Repeat(`}`, 4000), `"v"`},
		{`"{\"a\":\"{\\\"b\\\":\\\"{\\\\\\\"c\\\\\\\":1}\\\"}\"}"`, `"{\"a\":\"{\\\"b\\\":1}\"}"`},
		{`1e999`, `1e999`}, {`null`, `null`}, {``, ``}, {`{`, `{`}, {`1 2`, `1 2`},
		{`"` + strings.Repeat("a", 5000) + `"`, `"` + strings.Repeat("a", 5000) + `"`},
		{`"\ud83d"`, `"\ud83d"`},
	}
}
