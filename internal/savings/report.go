// Package savings reports value payload byte differences from structured execution logs.
package savings

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
)

const (
	// MaxInputBytes bounds the input, including ignored structured log rows.
	MaxInputBytes = 16 << 20
	maxRowBytes   = 1 << 20
	maxRows       = 100000
	maxRuns       = 10000
	maxValueBytes = 1 << 40
	scriptMessage = "script"
)

// Report measures successful JSON value payloads and labels its token and cost estimates.
type Report struct {
	Version       int     `json:"version"`
	BytesPerToken float64 `json:"bytes_per_token"`
	// PricePerMillionTokens is the input-token price the cost estimates use, or null when none
	// was given. Its currency is whatever the operator's price is in.
	PricePerMillionTokens *float64 `json:"price_per_million_tokens"`
	// SkippedRows counts rows that are not JSON objects, such as a plain startup line or a
	// blank line that a container log collector merged into the stream.
	SkippedRows int       `json:"skipped_rows"`
	Runs        []Run     `json:"runs"`
	Profiles    []Profile `json:"profiles"`
	// OutputPricePerMillionTokens is the output-token price the code-cost estimates use, or null
	// when none was given.
	OutputPricePerMillionTokens *float64 `json:"output_price_per_million_tokens"`
}

// Options are the two ratios the estimates use.
type Options struct {
	// BytesPerToken must be finite and positive.
	BytesPerToken float64
	// PricePerMillionTokens is nil for no cost estimate, or finite and not negative.
	PricePerMillionTokens *float64
	// OutputPricePerMillionTokens prices the tokens the model spent writing scripts. Nil leaves
	// the code and net costs null. It is finite and not negative.
	OutputPricePerMillionTokens *float64
}

// Run retains observed measurements even when its evidence is incomplete.
type Run struct {
	Profile              string   `json:"profile"`
	RequestID            string   `json:"request_id"`
	ExpectedCalls        *int64   `json:"expected_calls"`
	ObservedCalls        int      `json:"observed_calls"`
	UpstreamValueBytes   int64    `json:"upstream_value_bytes"`
	ReturnedValueBytes   *int64   `json:"returned_value_bytes"`
	DeltaBytes           *int64   `json:"delta_bytes"`
	EstimatedDeltaTokens *float64 `json:"estimated_delta_tokens"`
	EstimatedDeltaCost   *float64 `json:"estimated_delta_cost"`
	DuplicateRows        int      `json:"duplicate_rows"`
	Complete             bool     `json:"complete"`
	Issues               []string `json:"issues"`
	// Value is the value accounting of the run, null when the script row lacks valid size data.
	Value *RunValue `json:"value"`
}

// Profile totals include only eligible runs. Null totals mean none were eligible.
type Profile struct {
	Name                 string   `json:"profile"`
	Runs                 int      `json:"runs"`
	IncludedRuns         int      `json:"included_runs"`
	ExcludedRuns         int      `json:"excluded_runs"`
	UpstreamValueBytes   *int64   `json:"upstream_value_bytes"`
	ReturnedValueBytes   *int64   `json:"returned_value_bytes"`
	DeltaBytes           *int64   `json:"delta_bytes"`
	EstimatedDeltaTokens *float64 `json:"estimated_delta_tokens"`
	EstimatedDeltaCost   *float64 `json:"estimated_delta_cost"`
	// Value totals the runs that carry value accounting, null when none does.
	Value *ProfileValue `json:"value"`
}

type event struct {
	Message         string `json:"msg"`
	Time            string `json:"time"`
	Profile         string `json:"profile"`
	RequestID       string `json:"request_id"`
	Outcome         string `json:"outcome"`
	Calls           *int64 `json:"calls"`
	ResultBytes     *int64 `json:"result_bytes"`
	ResultTruncated *bool  `json:"result_truncated"`
	LogsTruncated   *bool  `json:"logs_truncated"`
	Bytes           *int64 `json:"bytes"`
	Origin          string `json:"origin"`
	Function        string `json:"function"`

	// The fields below are in the script row of a server that does value accounting. They are
	// sizes and closed-set words; an older log has none of them.
	CodeBytes          *int64   `json:"code_bytes"`
	UpstreamValueBytes *int64   `json:"upstream_value_bytes"`
	CallBytes          []int64  `json:"call_bytes"`
	CallRounds         []int64  `json:"call_rounds"`
	Rounds             int64    `json:"rounds"`
	CallBytesCut       bool     `json:"call_bytes_cut"`
	CallsOmitted       int64    `json:"calls_omitted"`
	Warnings           []string `json:"warnings"`
	ErrorKind          string   `json:"error_kind"`
}

type runKey struct{ profile, request string }

type evidence struct {
	run     Run
	script  *event
	rows    map[string]bool
	origins map[string]bool
	issues  map[string]bool
}

// Read validates bounded JSON-lines input and builds a stable report. A row that is not a JSON
// object is skipped and counted, because a server's log stream also carries its plain startup
// line; a row that starts as an object and does not parse fails the whole input.
func Read(ctx context.Context, input io.Reader, opts Options) (*Report, error) {
	bytesPerToken := opts.BytesPerToken
	if bytesPerToken <= 0 || math.IsInf(bytesPerToken, 0) || math.IsNaN(bytesPerToken) {
		return nil, fmt.Errorf("bytes-per-token must be finite and positive")
	}
	if price := opts.PricePerMillionTokens; price != nil && (*price < 0 || math.IsInf(*price, 0) || math.IsNaN(*price)) {
		return nil, fmt.Errorf("price-per-million-tokens must be finite and not negative")
	}
	if price := opts.OutputPricePerMillionTokens; price != nil && (*price < 0 || math.IsInf(*price, 0) || math.IsNaN(*price)) {
		return nil, fmt.Errorf("output-price-per-million-tokens must be finite and not negative")
	}
	limited := &io.LimitedReader{R: input, N: MaxInputBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxRowBytes)
	runs := make(map[runKey]*evidence)
	line, skipped, structured := 0, 0, 0
	for scanner.Scan() {
		line++
		if line > maxRows {
			return nil, fmt.Errorf("input exceeds %d rows", maxRows)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var envelope struct {
			Message string `json:"msg"`
		}
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 || raw[0] != '{' {
			skipped++
			continue
		}
		if json.Unmarshal(raw, &envelope) != nil {
			return nil, fmt.Errorf("row %d is not a valid structured JSON log", line)
		}
		structured++
		if envelope.Message != scriptMessage && envelope.Message != "call" {
			continue
		}
		var row event
		if json.Unmarshal(raw, &row) != nil {
			return nil, fmt.Errorf("row %d is not a valid execution log", line)
		}
		if err := row.validate(); err != nil {
			return nil, fmt.Errorf("row %d: %w", line, err)
		}
		key := runKey{row.Profile, row.RequestID}
		run := runs[key]
		if run == nil {
			if len(runs) >= maxRuns {
				return nil, fmt.Errorf("input exceeds %d runs", maxRuns)
			}
			run = &evidence{
				run:  Run{Profile: row.Profile, RequestID: row.RequestID, Issues: []string{}},
				rows: map[string]bool{}, origins: map[string]bool{}, issues: map[string]bool{},
			}
			runs[key] = run
		}
		run.add(row)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading JSON log rows failed or a row exceeds %d bytes", maxRowBytes)
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("input exceeds %d bytes", MaxInputBytes)
	}
	if structured == 0 {
		return nil, fmt.Errorf("the input holds no structured JSON log rows")
	}
	report := buildReport(runs, bytesPerToken)
	report.SkippedRows = skipped
	report.price(opts.PricePerMillionTokens)
	report.priceValue(opts.PricePerMillionTokens, opts.OutputPricePerMillionTokens)
	for _, run := range report.Runs {
		if run.EstimatedDeltaTokens != nil && math.IsInf(*run.EstimatedDeltaTokens, 0) {
			return nil, fmt.Errorf("bytes-per-token is too small for the observed byte counts")
		}
	}
	for _, profile := range report.Profiles {
		if profile.EstimatedDeltaTokens != nil && math.IsInf(*profile.EstimatedDeltaTokens, 0) {
			return nil, fmt.Errorf("bytes-per-token is too small for the observed profile totals")
		}
	}
	return report, nil
}

func (e event) validate() error {
	if e.Profile == "" || e.RequestID == "" || len(e.Profile) > 128 || len(e.RequestID) > 128 {
		return fmt.Errorf("execution rows require bounded profile and request_id fields")
	}
	if e.Outcome == "" || len(e.Outcome) > 64 || len(e.Time) > 128 || len(e.Origin) > 512 || len(e.Function) > 128 {
		return fmt.Errorf("execution row metadata is missing or too long")
	}
	if e.Message == scriptMessage {
		if !validCount(e.Calls) || !validCount(e.ResultBytes) || e.ResultTruncated == nil || e.LogsTruncated == nil {
			return fmt.Errorf("script row requires calls, result_bytes and truncation flags")
		}
		if err := e.validateValue(); err != nil {
			return err
		}
	} else if !validCount(e.Bytes) || e.Function == "" {
		return fmt.Errorf("call row requires a function and byte count")
	}
	return nil
}

func validCount(value *int64) bool { return value != nil && *value >= 0 && *value <= maxValueBytes }

func (e *evidence) add(row event) {
	// Unknown fields can hold debug payloads. Fingerprint only metadata needed by this report.
	encoded, _ := json.Marshal(row) // event contains only JSON-compatible scalar fields
	fingerprint := string(encoded)
	if e.rows[fingerprint] {
		e.run.DuplicateRows++
		return
	}
	e.rows[fingerprint] = true
	if row.Message == scriptMessage {
		if e.script != nil {
			e.issues["conflicting_script_rows"] = true
			return
		}
		e.script = &row
		e.run.ExpectedCalls, e.run.ReturnedValueBytes = row.Calls, row.ResultBytes
		if row.Outcome != "ok" {
			e.issues["script_not_successful"] = true
		}
		if *row.ResultTruncated || *row.LogsTruncated {
			e.issues["truncated_run"] = true
		}
		return
	}
	e.run.ObservedCalls++
	if row.Outcome != "ok" {
		e.issues["call_not_successful"] = true
		return
	}
	if row.Origin == "" {
		e.issues["call_origin_missing"] = true
		return
	}
	if e.origins[row.Origin] {
		e.issues["conflicting_call_origin"] = true
		return
	}
	e.origins[row.Origin] = true
	e.run.UpstreamValueBytes += *row.Bytes
}

func (e *evidence) finish(ratio float64) Run {
	if e.script == nil {
		e.issues["script_row_missing"] = true
	} else if *e.run.ExpectedCalls != int64(e.run.ObservedCalls) {
		e.issues["call_count_mismatch"] = true
	}
	for issue := range e.issues {
		e.run.Issues = append(e.run.Issues, issue)
	}
	sort.Strings(e.run.Issues)
	e.run.Complete = len(e.run.Issues) == 0
	e.run.Value = e.value(ratio)
	if e.run.Complete {
		delta := e.run.UpstreamValueBytes - *e.run.ReturnedValueBytes
		tokens := float64(delta) / ratio
		e.run.DeltaBytes, e.run.EstimatedDeltaTokens = &delta, &tokens
	}
	return e.run
}

func buildReport(evidenceByRun map[runKey]*evidence, ratio float64) *Report {
	report := &Report{Version: 1, BytesPerToken: ratio, Runs: []Run{}, Profiles: []Profile{}}
	for _, evidence := range evidenceByRun {
		report.Runs = append(report.Runs, evidence.finish(ratio))
	}
	sort.Slice(report.Runs, func(i, j int) bool {
		a, b := report.Runs[i], report.Runs[j]
		return a.Profile < b.Profile || (a.Profile == b.Profile && a.RequestID < b.RequestID)
	})
	for _, run := range report.Runs {
		if len(report.Profiles) == 0 || report.Profiles[len(report.Profiles)-1].Name != run.Profile {
			report.Profiles = append(report.Profiles, Profile{Name: run.Profile})
		}
		profile := &report.Profiles[len(report.Profiles)-1]
		profile.Runs++
		profile.addValue(run.Value, ratio)
		if !run.Complete {
			profile.ExcludedRuns++
			continue
		}
		if profile.IncludedRuns == 0 {
			var upstream, returned, delta int64
			var tokens float64
			profile.UpstreamValueBytes, profile.ReturnedValueBytes = &upstream, &returned
			profile.DeltaBytes, profile.EstimatedDeltaTokens = &delta, &tokens
		}
		profile.IncludedRuns++
		*profile.UpstreamValueBytes += run.UpstreamValueBytes
		*profile.ReturnedValueBytes += *run.ReturnedValueBytes
		*profile.DeltaBytes += *run.DeltaBytes
		*profile.EstimatedDeltaTokens = float64(*profile.DeltaBytes) / ratio
	}
	return report
}

// price fills the cost estimates from the token estimates. A nil price leaves them null.
func (r *Report) price(perMillion *float64) {
	if perMillion == nil {
		return
	}
	value := *perMillion
	r.PricePerMillionTokens = &value
	cost := func(tokens *float64) *float64 {
		if tokens == nil {
			return nil
		}
		estimate := *tokens * value / 1e6
		return &estimate
	}
	for i := range r.Runs {
		r.Runs[i].EstimatedDeltaCost = cost(r.Runs[i].EstimatedDeltaTokens)
	}
	for i := range r.Profiles {
		r.Profiles[i].EstimatedDeltaCost = cost(r.Profiles[i].EstimatedDeltaTokens)
	}
}
