package observability_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/maxfield-allison/pneumatube/internal/observability"
	"github.com/maxfield-allison/pneumatube/internal/value"
)

func newUsageObserver(t *testing.T, usage observability.UsageConfig) *observability.Observer {
	t.Helper()
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"small"}, Usage: usage})
	if err != nil {
		t.Fatal(err)
	}
	return observer
}

func scrapeBody(t *testing.T, observer *observability.Observer) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics answered %d", recorder.Code)
	}
	return recorder.Body.String()
}

// sampleOf returns the value of the series that begins with series, which names its labels in full,
// and whether the scrape has it.
func sampleOf(t *testing.T, body, series string) (float64, bool) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		rest, found := strings.CutPrefix(line, series+" ")
		if !found {
			continue
		}
		v, err := strconv.ParseFloat(rest, 64)
		if err != nil {
			t.Fatalf("series %s has the value %q", series, rest)
		}
		return v, true
	}
	return 0, false
}

func wantSample(t *testing.T, body, series string, want float64) {
	t.Helper()
	got, found := sampleOf(t, body, series)
	if !found || got != want {
		t.Errorf("%s = %v (present %v), want %v", series, got, found, want)
	}
}

func TestUsageMetricsAreRegisteredAndParseAsPrometheusText(t *testing.T) {
	price := 3.0
	observer := newUsageObserver(t, observability.UsageConfig{InputPrice: &price})
	observer.CountFunctionCall("list_items", "ok")
	observer.SetToolListBytes("small", observability.SurfacePneumatube, 2000)

	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(scrapeBody(t, observer)))

	if err != nil {
		t.Fatalf("the scrape is not valid Prometheus text: %v", err)
	}
	want := map[string]string{
		"pneumatube_script_errors_total":             "COUNTER",
		"pneumatube_warnings_total":                  "COUNTER",
		"pneumatube_search_total":                    "COUNTER",
		"pneumatube_describe_total":                  "COUNTER",
		"pneumatube_discovery_bytes_total":           "COUNTER",
		"pneumatube_script_code_bytes_total":         "COUNTER",
		"pneumatube_reply_bytes":                     "HISTOGRAM",
		"pneumatube_calls_per_script":                "HISTOGRAM",
		"pneumatube_function_calls_total":            "COUNTER",
		"pneumatube_upstream_value_bytes_total":      "COUNTER",
		"pneumatube_returned_bytes_total":            "COUNTER",
		"pneumatube_withheld_bytes_total":            "COUNTER",
		"pneumatube_compounded_withheld_bytes_total": "COUNTER",
		"pneumatube_model_turns_avoided_total":       "COUNTER",
		"pneumatube_model_turns_spent_total":         "COUNTER",
		"pneumatube_tool_list_bytes":                 "GAUGE",
		"pneumatube_value_bytes_per_token":           "GAUGE",
		"pneumatube_value_price_per_million_tokens":  "GAUGE",
	}
	for name, kind := range want {
		family := families[name]
		if family == nil {
			t.Errorf("the scrape has no family %s", name)
			continue
		}
		if got := family.GetType().String(); got != kind {
			t.Errorf("%s is a %s, want a %s", name, got, kind)
		}
	}
}

// chain makes calls that each started after the one before ended.
func chain(sizes ...int) []value.Call {
	calls := make([]value.Call, len(sizes))
	for i, b := range sizes {
		calls[i] = value.Call{Bytes: b, Round: i + 1}
	}
	return calls
}

func TestRecordScriptCountsAFanOutAsOneRound(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})
	fan := []value.Call{{Bytes: 100, Round: 1}, {Bytes: 100, Round: 1}, {Bytes: 100, Round: 1}}

	observer.RecordScript(observability.ScriptRecord{OK: true, Ran: true, Value: value.Account(fan, 0, 1, 50)})

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_compounded_withheld_bytes_total{outcome="ok"}`, 250)
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 0)
	wantSample(t, body, `pneumatube_calls_per_script_sum`, 3)
}

func TestModelTurnsSpentCountFailedScriptsAndDiscoveryCalls(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.RecordScript(observability.ScriptRecord{OK: true, Ran: true, Value: value.Account(chain(10, 10), 0, 2, 5)})
	observer.RecordScript(observability.ScriptRecord{ErrorKind: observability.ErrorType, Ran: true, Value: value.Account(chain(10), 0, 1, 0)})
	observer.RecordScript(observability.ScriptRecord{ErrorKind: observability.ErrorRefused})
	observer.ObserveSearch(true, 10)
	observer.ObserveSearch(false, 10)
	observer.ObserveDescribe(1, 0, 10)

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_model_turns_spent_total{reason="failed_script"}`, 2)
	wantSample(t, body, `pneumatube_model_turns_spent_total{reason="discovery"}`, 3)
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 1)
}

func TestRecordScriptCountsSuccessAndFailureSeparately(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})
	// Three calls of 100, 200 and 300 bytes returning 50: withheld 550, compounded 950, two turns.
	observer.RecordScript(observability.ScriptRecord{OK: true, Ran: true, CodeBytes: 80, Value: value.Account(chain(100, 200, 300), 0, 3, 50)})
	// A script that failed after one call of 40 bytes.
	observer.RecordScript(observability.ScriptRecord{ErrorKind: observability.ErrorType, Ran: true, CodeBytes: 30, Value: value.Account(chain(40), 0, 1, 0)})

	body := scrapeBody(t, observer)

	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="ok"}`, 80)
	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="error"}`, 30)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="ok"}`, 600)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="error"}`, 40)
	wantSample(t, body, `pneumatube_returned_bytes_total{outcome="ok"}`, 50)
	wantSample(t, body, `pneumatube_withheld_bytes_total{outcome="ok"}`, 550)
	wantSample(t, body, `pneumatube_withheld_bytes_total{outcome="error"}`, 40)
	wantSample(t, body, `pneumatube_compounded_withheld_bytes_total{outcome="ok"}`, 950)
	wantSample(t, body, `pneumatube_model_turns_avoided_total`, 2)
	wantSample(t, body, `pneumatube_script_errors_total{kind="type"}`, 1)
	wantSample(t, body, `pneumatube_calls_per_script_count`, 2)
	wantSample(t, body, `pneumatube_calls_per_script_sum`, 4)
}

func TestRecordScriptCountsWithheldAsZeroWhenTheScriptReturnsMoreThanItRead(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.RecordScript(observability.ScriptRecord{OK: true, Ran: true, Value: value.Account(chain(10), 0, 1, 500)})

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_withheld_bytes_total{outcome="ok"}`, 0)
	wantSample(t, body, `pneumatube_compounded_withheld_bytes_total{outcome="ok"}`, 0)
	wantSample(t, body, `pneumatube_returned_bytes_total{outcome="ok"}`, 500)
}

func TestRecordScriptCountsOnlyTheCodeOfAScriptThatNeverRan(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.RecordScript(observability.ScriptRecord{ErrorKind: observability.ErrorRefused, CodeBytes: 70})

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_script_code_bytes_total{outcome="error"}`, 70)
	wantSample(t, body, `pneumatube_script_errors_total{kind="refused"}`, 1)
	wantSample(t, body, `pneumatube_calls_per_script_count`, 0)
	wantSample(t, body, `pneumatube_upstream_value_bytes_total{outcome="error"}`, 0)
}

func TestErrorAndWarningKindsStayInTheirClosedSets(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.RecordScript(observability.ScriptRecord{ErrorKind: "SomeCustomError", Warnings: []string{"made up", observability.WarningNoReturn, observability.WarningPlaceholder}})

	body := scrapeBody(t, observer)
	if strings.Contains(body, "SomeCustomError") || strings.Contains(body, "made up") {
		t.Fatalf("a value outside the closed set became a label:\n%s", body)
	}
	wantSample(t, body, `pneumatube_script_errors_total{kind="other"}`, 1)
	wantSample(t, body, `pneumatube_warnings_total{kind="no_return"}`, 1)
	wantSample(t, body, `pneumatube_warnings_total{kind="placeholder"}`, 1)
	wantSample(t, body, `pneumatube_warnings_total{kind="other"}`, 1)
}

func TestFunctionCallsStopAtTheLimitOfDistinctNames(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{FunctionLabelLimit: 2})

	for _, name := range []string{"alpha", "beta", "gamma", "delta", "alpha", "gamma"} {
		observer.CountFunctionCall(name, "ok")
	}
	observer.CountFunctionCall("beta", "tool_error")

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_function_calls_total{function="alpha",outcome="ok"}`, 2)
	wantSample(t, body, `pneumatube_function_calls_total{function="beta",outcome="ok"}`, 1)
	wantSample(t, body, `pneumatube_function_calls_total{function="beta",outcome="tool_error"}`, 1)
	wantSample(t, body, `pneumatube_function_calls_total{function="other",outcome="ok"}`, 3)
	if strings.Contains(body, `function="gamma"`) || strings.Contains(body, `function="delta"`) {
		t.Errorf("a name past the limit got a series of its own:\n%s", body)
	}
}

func TestFunctionCallsRefuseNamesThatAreNotCataloguePlainNames(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.CountFunctionCall(`Bad"Name{x}`, "ok")
	observer.CountFunctionCall(strings.Repeat("a", 65), "ok")
	observer.CountFunctionCall("", "ok")

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_function_calls_total{function="other",outcome="ok"}`, 3)
}

func TestFunctionCallsFoldUnknownOutcomesIntoOther(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.CountFunctionCall("alpha", "a made up outcome")

	wantSample(t, scrapeBody(t, observer), `pneumatube_function_calls_total{function="alpha",outcome="other"}`, 1)
}

func TestFunctionCallsDropTheLabelWhenSwitchedOff(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{DisableFunctionLabels: true})

	observer.CountFunctionCall("alpha", "ok")
	observer.CountFunctionCall("beta", "ok")
	observer.CountFunctionCall("beta", "timeout")

	body := scrapeBody(t, observer)
	if strings.Contains(body, "alpha") || strings.Contains(body, "beta") {
		t.Fatalf("a function name was exported with the label off:\n%s", body)
	}
	wantSample(t, body, `pneumatube_function_calls_total{outcome="ok"}`, 2)
	wantSample(t, body, `pneumatube_function_calls_total{outcome="timeout"}`, 1)
}

func TestFunctionCallsAreSafeAndExactUnderConcurrency(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{FunctionLabelLimit: 4})
	names := []string{"a", "b", "c", "d", "e", "f"}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 600 {
				observer.CountFunctionCall(names[i%len(names)], "ok")
			}
		}()
	}

	wg.Wait()

	body := scrapeBody(t, observer)
	var total float64
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "pneumatube_function_calls_total{") {
			v, err := strconv.ParseFloat(line[strings.LastIndex(line, " ")+1:], 64)
			if err != nil {
				t.Fatal(err)
			}
			total += v
		}
	}
	if total != 4800 {
		t.Errorf("the function series add up to %v calls, want 4800", total)
	}
	if strings.Count(body, "pneumatube_function_calls_total{") > 5 {
		t.Errorf("more than four names and other got a series:\n%s", body)
	}
}

func TestSearchAndDescribeCountResultsAndDiscoveryBytes(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.ObserveSearch(true, 300)
	observer.ObserveSearch(false, 40)
	observer.ObserveDescribe(2, 1, 900)

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_search_total{result="hit"}`, 1)
	wantSample(t, body, `pneumatube_search_total{result="empty"}`, 1)
	wantSample(t, body, `pneumatube_describe_total{result="found"}`, 2)
	wantSample(t, body, `pneumatube_describe_total{result="unknown"}`, 1)
	wantSample(t, body, `pneumatube_discovery_bytes_total{tool="search"}`, 340)
	wantSample(t, body, `pneumatube_discovery_bytes_total{tool="describe"}`, 900)
}

func TestReplyBytesFormACumulativeHistogramByOutcome(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.ObserveReply(true, 200)
	observer.ObserveReply(true, 700)
	observer.ObserveReply(false, 5000)

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_reply_bytes_bucket{outcome="ok",le="256"}`, 1)
	wantSample(t, body, `pneumatube_reply_bytes_bucket{outcome="ok",le="1024"}`, 2)
	wantSample(t, body, `pneumatube_reply_bytes_bucket{outcome="ok",le="+Inf"}`, 2)
	wantSample(t, body, `pneumatube_reply_bytes_sum{outcome="ok"}`, 900)
	wantSample(t, body, `pneumatube_reply_bytes_bucket{outcome="error",le="4096"}`, 0)
	wantSample(t, body, `pneumatube_reply_bytes_bucket{outcome="error",le="8192"}`, 1)
	wantSample(t, body, `pneumatube_reply_bytes_count{outcome="error"}`, 1)
}

func TestToolListBytesAreReportedForConfiguredProfilesAndKnownSurfacesOnly(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})

	observer.SetToolListBytes("small", observability.SurfacePneumatube, 2500)
	observer.SetToolListBytes("small", observability.SurfaceUpstreamDirect, 90000)
	observer.SetToolListBytes("small", observability.SurfacePneumatube, 2600)
	observer.SetToolListBytes("not-a-profile", observability.SurfacePneumatube, 1)
	observer.SetToolListBytes("small", "invented", 1)

	body := scrapeBody(t, observer)
	wantSample(t, body, `pneumatube_tool_list_bytes{profile="small",surface="pneumatube"}`, 2600)
	wantSample(t, body, `pneumatube_tool_list_bytes{profile="small",surface="upstream_direct"}`, 90000)
	wantSample(t, body, `pneumatube_tool_list_bytes{profile="other",surface="pneumatube"}`, 1)
	if strings.Contains(body, "invented") || strings.Contains(body, "not-a-profile") {
		t.Errorf("an unbounded label escaped:\n%s", body)
	}
}

func TestValueSettingsAreExposedForDashboards(t *testing.T) {
	input, output := 3.0, 15.0
	observer := newUsageObserver(t, observability.UsageConfig{BytesPerToken: 2.5, InputPrice: &input, OutputPrice: &output})

	body := scrapeBody(t, observer)

	wantSample(t, body, `pneumatube_value_bytes_per_token`, 2.5)
	wantSample(t, body, `pneumatube_value_price_per_million_tokens{direction="input"}`, 3)
	wantSample(t, body, `pneumatube_value_price_per_million_tokens{direction="output"}`, 15)
}

func TestValueSettingsDefaultToFourBytesAndNoPrice(t *testing.T) {
	body := scrapeBody(t, newUsageObserver(t, observability.UsageConfig{}))

	wantSample(t, body, `pneumatube_value_bytes_per_token`, 4)
	if strings.Contains(body, "pneumatube_value_price_per_million_tokens{") {
		t.Errorf("a price was exported although none is set:\n%s", body)
	}
}

func TestNewRefusesUsageSettingsOutOfRange(t *testing.T) {
	negative := -1.0
	tests := []struct {
		name  string
		usage observability.UsageConfig
	}{
		{"a negative function label limit", observability.UsageConfig{FunctionLabelLimit: -1}},
		{"a function label limit over the ceiling", observability.UsageConfig{FunctionLabelLimit: observability.MaxFunctionLabelLimit + 1}},
		{"a negative bytes per token", observability.UsageConfig{BytesPerToken: -2}},
		{"a negative input price", observability.UsageConfig{InputPrice: &negative}},
		{"a negative output price", observability.UsageConfig{OutputPrice: &negative}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := observability.New(context.Background(), observability.Config{Usage: tt.usage})

			if err == nil {
				t.Error("New accepted the setting")
			}
		})
	}
}

func TestRecordingOnANilObserverDoesNothing(t *testing.T) {
	var observer *observability.Observer

	observer.RecordScript(observability.ScriptRecord{OK: true})
	observer.ObserveReply(true, 10)
	observer.ObserveSearch(true, 10)
	observer.ObserveDescribe(1, 1, 10)
	observer.CountFunctionCall("alpha", "ok")
	observer.SetToolListBytes("small", observability.SurfacePneumatube, 10)
}

func TestRecordingOnTheHotPathAllocatesNothing(t *testing.T) {
	observer := newUsageObserver(t, observability.UsageConfig{})
	record := observability.ScriptRecord{OK: true, Ran: true, CodeBytes: 100, Warnings: []string{observability.WarningNoReturn}, Value: value.Account(chain(10, 20), 0, 2, 5)}
	observer.CountFunctionCall("list_items", "ok") // the first call creates the series

	tests := []struct {
		name string
		act  func()
	}{
		{"counting a call to a known function", func() { observer.CountFunctionCall("list_items", "ok") }},
		{"counting a call to a name past the limit", func() { observer.CountFunctionCall("Not A Name", "ok") }},
		{"recording a script", func() { observer.RecordScript(record) }},
		{"observing a reply", func() { observer.ObserveReply(true, 700) }},
		{"observing a search", func() { observer.ObserveSearch(true, 300) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.act() // creates any series the first call needs

			if allocs := testing.AllocsPerRun(100, tt.act); allocs != 0 {
				t.Errorf("%s allocates %v times per call, want 0", tt.name, allocs)
			}
		})
	}
}
