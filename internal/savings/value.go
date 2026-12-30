package savings

import (
	"fmt"

	"github.com/maxfield-allison/pneumatube/internal/value"
)

const (
	maxLoggedCallBytes = 4096
	maxWarningRows     = 8
	maxKindBytes       = 32
)

// RunValue is the value accounting of one run, computed from the sizes and closed-set words that
// the server's script row carries. A run without valid size data has no value accounting.
//
// The figures are the ones the server exports as metrics, from the same formulas: see the
// "Measuring value" section of the observability documentation.
type RunValue struct {
	// Outcome is the script's logged outcome: "ok" when it returned a value.
	Outcome string `json:"outcome"`
	// ErrorKind is why a failed script failed, from a closed set; null for a success.
	ErrorKind *string `json:"error_kind"`
	// Warnings are the kinds of warning the reply carried.
	Warnings []string `json:"warnings"`
	// CodeBytes is the size of the script the model wrote: the output the model spent.
	CodeBytes int64 `json:"code_bytes"`
	// Calls is how many calls a plain tool-calling model would also have made.
	Calls int `json:"calls"`
	// Rounds is how many turns of calls it would have needed: calls that overlapped share one. It
	// is the number of calls, as a chain, when the log line has no rounds.
	Rounds int `json:"rounds"`
	// RoundsAssumedSerial is set when the log line gives no round count and each call is counted
	// as its own round. This assumes the longest chain and favors the savings estimate.
	RoundsAssumedSerial bool `json:"rounds_assumed_serial"`
	// CallBytes holds the size of each call's result in the order the calls started, 0 for a
	// failed one. It is null when the script made too many calls for the line to carry them.
	CallBytes          []int64 `json:"call_bytes"`
	UpstreamValueBytes int64   `json:"upstream_value_bytes"`
	ReturnedBytes      int64   `json:"returned_bytes"`
	// WithheldBytes is upstream minus returned bytes, not below zero.
	WithheldBytes int64 `json:"withheld_bytes"`
	// CompoundedBytes is the estimate that counts every later round's re-read of each result; null
	// when CallBytes is.
	CompoundedBytes   *int64 `json:"compounded_bytes"`
	ModelTurnsAvoided int    `json:"model_turns_avoided"`

	EstimatedWithheldTokens   float64  `json:"estimated_withheld_tokens"`
	EstimatedCompoundedTokens *float64 `json:"estimated_compounded_tokens"`
	EstimatedCodeTokens       float64  `json:"estimated_code_tokens"`
	// The costs price saved tokens at the input price and code tokens at the output price. They
	// are null without the price.
	EstimatedWithheldCost   *float64 `json:"estimated_withheld_cost"`
	EstimatedCompoundedCost *float64 `json:"estimated_compounded_cost"`
	EstimatedCodeCost       *float64 `json:"estimated_code_cost"`
}

// ProfileValue totals the value accounting of a profile's runs. Savings count only runs that
// returned a value; the script code of every run, failed ones included, is the overhead.
type ProfileValue struct {
	Runs           int `json:"runs"`
	SuccessfulRuns int `json:"successful_runs"`
	FailedRuns     int `json:"failed_runs"`
	// WithheldBytes and CompoundedBytes sum the successful runs. A successful run whose call sizes
	// the line could not carry counts its withheld bytes in CompoundedBytes, which is the least the
	// compounded figure can be, and is counted in CompoundedFallbackRuns.
	WithheldBytes          int64 `json:"withheld_bytes"`
	CompoundedBytes        int64 `json:"compounded_bytes"`
	CompoundedFallbackRuns int   `json:"compounded_fallback_runs"`
	// SerialAssumedRuns counts the successful runs whose rounds were not logged and were taken as
	// serial.
	SerialAssumedRuns int `json:"serial_assumed_runs"`
	// ModelTurnsAvoided is gross: one fewer than the rounds of each successful run. NetModelTurns
	// takes off a turn for each failed run, and leaves out discovery, which the log does not carry.
	ModelTurnsAvoided int   `json:"model_turns_avoided"`
	NetModelTurns     int   `json:"net_model_turns"`
	CodeBytes         int64 `json:"code_bytes"`
	FailedCodeBytes   int64 `json:"failed_code_bytes"`

	EstimatedWithheldTokens   float64 `json:"estimated_withheld_tokens"`
	EstimatedCompoundedTokens float64 `json:"estimated_compounded_tokens"`
	EstimatedCodeTokens       float64 `json:"estimated_code_tokens"`
	// The unweighted net figures are the saving minus the script code, in tokens, with an output
	// token counted as one input token. Models price output tokens higher, so they flatter the
	// saving; the net costs below, which price each side, are the fair figures. All net figures
	// take off the script code only, once, and not the other overheads the metrics measure.
	EstimatedNetTokensUnweighted           float64  `json:"estimated_net_tokens_unweighted"`
	EstimatedNetCompoundedTokensUnweighted float64  `json:"estimated_net_compounded_tokens_unweighted"`
	EstimatedWithheldCost                  *float64 `json:"estimated_withheld_cost"`
	EstimatedCompoundedCost                *float64 `json:"estimated_compounded_cost"`
	EstimatedCodeCost                      *float64 `json:"estimated_code_cost"`
	// The net costs need both prices.
	EstimatedNetCost           *float64 `json:"estimated_net_cost"`
	EstimatedNetCompoundedCost *float64 `json:"estimated_net_compounded_cost"`
}

// validateValue bounds the value fields of a script row.
func (e event) validateValue() error {
	if e.CodeBytes != nil && !validCount(e.CodeBytes) || e.UpstreamValueBytes != nil && !validCount(e.UpstreamValueBytes) ||
		e.CallsOmitted < 0 || e.CallsOmitted > maxValueBytes {
		return fmt.Errorf("script row value fields must be counts")
	}
	if len(e.CallRounds) > 0 && len(e.CallRounds) != len(e.CallBytes) || e.Rounds < 0 || e.Rounds > maxValueBytes {
		return fmt.Errorf("script row call_rounds must match call_bytes")
	}
	if len(e.CallBytes) > maxLoggedCallBytes || len(e.Warnings) > maxWarningRows || len(e.ErrorKind) > maxKindBytes {
		return fmt.Errorf("script row value fields are too long")
	}
	for i := range e.CallBytes {
		if !validCount(&e.CallBytes[i]) {
			return fmt.Errorf("script row call_bytes must be counts")
		}
	}
	for i := range e.CallRounds {
		if !validCount(&e.CallRounds[i]) {
			return fmt.Errorf("script row call_rounds must be counts")
		}
	}
	for _, w := range e.Warnings {
		if len(w) > maxKindBytes {
			return fmt.Errorf("script row warnings are too long")
		}
	}
	return nil
}

// value computes the run's value accounting, or nil when the script row has none or the run's rows
// conflict.
func (e *evidence) value(ratio float64) *RunValue {
	row := e.script
	if row == nil || row.CodeBytes == nil || e.issues["conflicting_script_rows"] {
		return nil
	}
	rv := &RunValue{Outcome: row.Outcome, Warnings: append([]string{}, row.Warnings...), CodeBytes: *row.CodeBytes}
	if row.ErrorKind != "" {
		kind := row.ErrorKind
		rv.ErrorKind = &kind
	}
	returned := *row.ResultBytes
	ok := row.Outcome == "ok"
	if row.CallBytesCut {
		rv.Calls = int(*row.Calls)
		if row.UpstreamValueBytes != nil {
			rv.UpstreamValueBytes = *row.UpstreamValueBytes
		}
		rv.ReturnedBytes = returned
		rv.WithheldBytes = max(rv.UpstreamValueBytes-returned, 0)
		rv.Rounds = int(row.Rounds)
		if rv.Rounds < 1 {
			rv.Rounds, rv.RoundsAssumedSerial = rv.Calls, rv.Calls > 0
		}
	} else {
		calls := make([]value.Call, len(row.CallBytes))
		for i, b := range row.CallBytes {
			calls[i].Bytes = int(min(b, int64(maxValueBytes)))
			if len(row.CallRounds) == len(row.CallBytes) {
				calls[i].Round = int(row.CallRounds[i])
			}
		}
		account := value.Account(calls, int(row.CallsOmitted), int(row.Rounds), int(min(returned, int64(maxValueBytes))))
		rv.Calls, rv.Rounds, rv.RoundsAssumedSerial = account.Calls, account.Rounds, account.SerialFallback
		rv.CallBytes = append([]int64{}, row.CallBytes...)
		rv.UpstreamValueBytes, rv.ReturnedBytes, rv.WithheldBytes = account.UpstreamBytes, account.ReturnedBytes, account.WithheldBytes
		compounded := account.CompoundedBytes
		rv.CompoundedBytes = &compounded
	}
	rv.ModelTurnsAvoided = value.Script{Rounds: rv.Rounds}.TurnsAvoided(ok)
	rv.EstimatedWithheldTokens = value.Tokens(rv.WithheldBytes, ratio)
	rv.EstimatedCodeTokens = value.Tokens(rv.CodeBytes, ratio)
	if rv.CompoundedBytes != nil {
		tokens := value.Tokens(*rv.CompoundedBytes, ratio)
		rv.EstimatedCompoundedTokens = &tokens
	}
	return rv
}

// addValue adds one run to the profile's value totals.
func (p *Profile) addValue(rv *RunValue, ratio float64) {
	if rv == nil {
		return
	}
	if p.Value == nil {
		p.Value = &ProfileValue{}
	}
	v := p.Value
	v.Runs++
	v.CodeBytes += rv.CodeBytes
	if rv.Outcome == "ok" {
		v.SuccessfulRuns++
		v.WithheldBytes += rv.WithheldBytes
		v.ModelTurnsAvoided += rv.ModelTurnsAvoided
		if rv.RoundsAssumedSerial {
			v.SerialAssumedRuns++
		}
		if rv.CompoundedBytes != nil {
			v.CompoundedBytes += *rv.CompoundedBytes
		} else {
			v.CompoundedBytes += rv.WithheldBytes
			v.CompoundedFallbackRuns++
		}
	} else {
		v.FailedRuns++
		v.FailedCodeBytes += rv.CodeBytes
	}
	v.NetModelTurns = v.ModelTurnsAvoided - v.FailedRuns
	v.EstimatedWithheldTokens = value.Tokens(v.WithheldBytes, ratio)
	v.EstimatedCompoundedTokens = value.Tokens(v.CompoundedBytes, ratio)
	v.EstimatedCodeTokens = value.Tokens(v.CodeBytes, ratio)
	v.EstimatedNetTokensUnweighted = v.EstimatedWithheldTokens - v.EstimatedCodeTokens
	v.EstimatedNetCompoundedTokensUnweighted = v.EstimatedCompoundedTokens - v.EstimatedCodeTokens
}

// priceValue fills the cost estimates of the value accounting. Saved tokens are input tokens the
// model did not read, and code tokens are output tokens it wrote, so each takes its own price.
// A missing price leaves the costs that need it null.
func (r *Report) priceValue(input, output *float64) {
	if output != nil {
		price := *output
		r.OutputPricePerMillionTokens = &price
	}
	cost := func(tokens float64, price *float64) *float64 {
		if price == nil {
			return nil
		}
		estimate := tokens * *price / 1e6
		return &estimate
	}
	for i := range r.Runs {
		rv := r.Runs[i].Value
		if rv == nil {
			continue
		}
		rv.EstimatedWithheldCost = cost(rv.EstimatedWithheldTokens, input)
		rv.EstimatedCodeCost = cost(rv.EstimatedCodeTokens, output)
		if rv.EstimatedCompoundedTokens != nil {
			rv.EstimatedCompoundedCost = cost(*rv.EstimatedCompoundedTokens, input)
		}
	}
	for i := range r.Profiles {
		pv := r.Profiles[i].Value
		if pv == nil {
			continue
		}
		pv.EstimatedWithheldCost = cost(pv.EstimatedWithheldTokens, input)
		pv.EstimatedCompoundedCost = cost(pv.EstimatedCompoundedTokens, input)
		pv.EstimatedCodeCost = cost(pv.EstimatedCodeTokens, output)
		if pv.EstimatedWithheldCost != nil && pv.EstimatedCodeCost != nil {
			net := *pv.EstimatedWithheldCost - *pv.EstimatedCodeCost
			compounded := *pv.EstimatedCompoundedCost - *pv.EstimatedCodeCost
			pv.EstimatedNetCost, pv.EstimatedNetCompoundedCost = &net, &compounded
		}
	}
}
