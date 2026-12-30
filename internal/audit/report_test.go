package audit_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/audit"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// trace is a recording of two calls: a list returned as an object, and one item returned as a
// JSON document inside text, which is how many upstreams answer.
func trace(language runner.Language) *recording.Trace {
	return &recording.Trace{
		Version: 1, Language: language, SourceSHA256: "ab",
		Calls: []recording.Call{
			{Function: "list_items", Arguments: json.RawMessage(`{}`), Result: json.RawMessage(`{"items":[{"title":"Fix login redirect","owner_id":7,"labels":["bug","auth"]},{"title":"Add export","owner_id":104}]}`)},
			{Function: "get_user", Arguments: json.RawMessage(`{"id":7}`), Result: json.RawMessage(`"{\"id\": 7, \"name\": \"Ann\", \"note\": \"joined in (week 312) of the project\"}"`)},
			{Function: "get_user", Arguments: json.RawMessage(`{"id":9}`), Error: json.RawMessage(`"user 9 not found"`)},
		},
	}
}

func TestValuesAreClassedByWhereTheyCameFrom(t *testing.T) {
	result := json.RawMessage(`{
		"title": "Fix login redirect",
		"owner": "Ann",
		"id": 104,
		"week": 312,
		"pair": "Ann=Fix login redirect",
		"label": "auth",
		"count": 2,
		"summary": "two items are open",
		"short": "ok",
		"flag": true,
		"none": null,
		"empty": ""
	}`)

	report, err := audit.New(trace(runner.TypeScript), result, false)

	if err != nil {
		t.Fatal(err)
	}
	if want := (audit.Values{Total: 9, Copied: 5, Composed: 1, Derived: 3}); report.Values != want {
		t.Errorf("values = %+v, want %+v", report.Values, want)
	}
	wantDerived := []audit.Finding{{Path: "$.count", Value: "2"}, {Path: "$.short", Value: "ok"}, {Path: "$.summary", Value: "two items are open"}}
	if len(report.Derived) != len(wantDerived) {
		t.Fatalf("derived = %+v, want %+v", report.Derived, wantDerived)
	}
	for i, want := range wantDerived {
		if report.Derived[i] != want {
			t.Errorf("derived[%d] = %+v, want %+v", i, report.Derived[i], want)
		}
	}
	if report.Calls != 3 || report.FailedCalls != 1 || report.UpstreamBytes == 0 || report.Version != 1 {
		t.Errorf("report = %+v, want 3 calls, 1 failed, the upstream bytes and version 1", report)
	}
}

func TestANumberIsNotFoundInsideALongerNumber(t *testing.T) {
	// 31 and 12 sit inside 312, and 10 inside 104; none of them is an upstream value.
	report, err := audit.New(trace(runner.TypeScript), json.RawMessage(`[31, 12, 10, "31", 312]`), false)

	if err != nil {
		t.Fatal(err)
	}
	if want := (audit.Values{Total: 5, Copied: 1, Derived: 4}); report.Values != want {
		t.Errorf("values = %+v, want %+v", report.Values, want)
	}
}

func TestSubstringLookupKeepsRecordingValuesSeparate(t *testing.T) {
	source := &recording.Trace{Calls: []recording.Call{{
		Result: json.RawMessage(`["leftα","βright","a\u0000b","serial:12345","serial:234","a seed inside text"]`),
	}}}
	for _, tt := range []struct {
		name   string
		prefix int
	}{{"direct scan", 0}, {"indexed", 256}} {
		t.Run(tt.name, func(t *testing.T) {
			result := json.RawMessage(`[` + strings.Repeat(`"seed",`, tt.prefix) + `"αβ","α\u0000β","a\u0000b","βright","right",234,345]`)
			report, err := audit.New(source, result, false)
			if err != nil {
				t.Fatal(err)
			}
			want := audit.Values{Total: tt.prefix + 7, Copied: tt.prefix + 4, Derived: 3}
			if report.Values != want {
				t.Errorf("values = %+v, want %+v", report.Values, want)
			}
		})
	}
}

func BenchmarkAuditLargeCorpus(b *testing.B) {
	values := make([]string, 4_000)
	result := make([]string, len(values))
	for i := range values {
		values[i] = fmt.Sprintf("%s value-%05d %s", strings.Repeat("a", 490), i, strings.Repeat("z", 490))
		result[i] = fmt.Sprintf("value-%05d", i)
	}
	upstream, err := json.Marshal(values)
	if err != nil {
		b.Fatal(err)
	}
	output, err := json.Marshal(result)
	if err != nil {
		b.Fatal(err)
	}
	source := &recording.Trace{Calls: []recording.Call{{Result: upstream}}}
	b.ReportAllocs()
	for b.Loop() {
		report, err := audit.New(source, output, false)
		if err != nil || report.Values.Copied != len(result) {
			b.Fatalf("report = %+v, error = %v", report, err)
		}
	}
}

func TestPlaceholderTextIsCountedAndItsValuesNamed(t *testing.T) {
	result := json.RawMessage(`["Ann=undefined", "Add export=undefined", "total=NaN", "undefinedBehaviour is a word", "Ann"]`)

	report, err := audit.New(trace(runner.TypeScript), result, false)

	if err != nil {
		t.Fatal(err)
	}
	if len(report.Placeholders) != 2 || report.Placeholders[0] != (audit.PlaceholderCount{Text: "undefined", Count: 2}) ||
		report.Placeholders[1] != (audit.PlaceholderCount{Text: "NaN", Count: 1}) {
		t.Errorf("placeholders = %+v, want undefined twice and NaN once", report.Placeholders)
	}
	if report.Values.WithPlaceholder != 3 || len(report.PlaceholderValues) != 3 || report.PlaceholderValues[0] != (audit.Finding{Path: "$[0]", Value: "Ann=undefined"}) {
		t.Errorf("placeholder values = %+v (count %d), want the three strings in order", report.PlaceholderValues, report.Values.WithPlaceholder)
	}
}

func TestPythonWritesNoneAndTheScriptWordsAreOrdinaryThere(t *testing.T) {
	report, err := audit.New(trace(runner.Python), json.RawMessage(`["owner=None", "undefined", "Nonesuch"]`), false)

	if err != nil {
		t.Fatal(err)
	}
	if len(report.Placeholders) != 1 || report.Placeholders[0] != (audit.PlaceholderCount{Text: "None", Count: 1}) {
		t.Errorf("placeholders = %+v, want None once", report.Placeholders)
	}
}

func TestLongListsAreCutAndTheirCountsStayExact(t *testing.T) {
	values := make([]string, 60)
	for i := range values {
		values[i] = "made up value"
	}
	result, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}

	report, err := audit.New(trace(runner.TypeScript), result, false)

	if err != nil {
		t.Fatal(err)
	}
	if report.Values.Derived != 60 || len(report.Derived) != 50 || report.DerivedOmitted != 10 {
		t.Errorf("derived: count %d, listed %d, omitted %d; want 60, 50 and 10", report.Values.Derived, len(report.Derived), report.DerivedOmitted)
	}
}

func TestAResultThatIsNotJSONIsAnError(t *testing.T) {
	if _, err := audit.New(trace(runner.TypeScript), json.RawMessage(`{"cut": `), false); err == nil {
		t.Error("New accepted a result that is not JSON")
	}
}

func TestFindingPathsAreCutOnARuneBoundary(t *testing.T) {
	longKey := strings.Repeat("é", 200) // 400 bytes, two per rune
	tests := []struct {
		name     string
		result   string
		wantPath string
	}{
		{"a short path is kept", `{"a":"zzz"}`, "$.a"},
		{"a long key is cut", `{"` + longKey + `":"zzz"}`, "$." + strings.Repeat("é", 119) + "...[cut]"},
		{"a deep path is cut", strings.Repeat(`{"k":`, 200) + `"zzz"` + strings.Repeat(`}`, 200), "$" + strings.Repeat(".k", 119) + "....[cut]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, err := audit.New(trace(runner.TypeScript), json.RawMessage(tt.result), false)

			if err != nil {
				t.Fatal(err)
			}
			if len(report.Derived) != 1 || report.Derived[0].Path != tt.wantPath {
				t.Fatalf("derived = %+v, want one finding at %q", report.Derived, tt.wantPath)
			}
		})
	}
}
