package bench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// Report is the whole result of a benchmark. Its JSON form is the stable, script-readable
// output; see SchemaVersion.
type Report struct {
	SchemaVersion int           `json:"schema_version"`
	Version       string        `json:"pneumatube_version"`
	StartedAt     string        `json:"started_at"`
	Settings      Settings      `json:"settings"`
	Models        []ModelReport `json:"models"`
}

// Settings records what the benchmark ran with, so that a result can be reproduced. It holds no
// address and no credential.
type Settings struct {
	Upstream      string  `json:"upstream"`
	VisibleTools  int     `json:"visible_tools"`
	PlainMaxTools int     `json:"plain_max_tools"`
	Tasks         int     `json:"tasks"`
	Repeat        int     `json:"repeat"`
	MaxRounds     int     `json:"max_rounds"`
	Temperature   float64 `json:"temperature"`
	// ReasoningEffort is what each request asked for, null when none was sent.
	ReasoningEffort *string `json:"reasoning_effort"`
	TimeoutSeconds  float64 `json:"timeout_seconds"`
	Modes           []Mode  `json:"modes"`
	// The prices are what the costs were computed with, per million tokens; null when the
	// benchmark was given none.
	InputPrice  *float64 `json:"input_price_per_million_tokens"`
	OutputPrice *float64 `json:"output_price_per_million_tokens"`
	// SystemPrompts holds the system prompt each mode was run with.
	SystemPrompts map[Mode]string `json:"system_prompts"`
	// TaskIDs lists the tasks in file order.
	TaskIDs []string `json:"task_ids"`
}

// ModelReport holds the runs of one model and a summary of each mode.
type ModelReport struct {
	Model string        `json:"model"`
	Modes []ModeSummary `json:"modes"`
	Runs  []Run         `json:"runs"`
}

// ModeSummary sums up the runs of one mode: counts, and medians over all the runs, passed or not.
type ModeSummary struct {
	Mode   Mode `json:"mode"`
	Runs   int  `json:"runs"`
	Passed int  `json:"passed"`
	// Outcomes counts the runs by how they ended; every outcome is present.
	Outcomes     map[Outcome]int `json:"outcomes"`
	MedianRounds float64         `json:"median_rounds"`
	// MedianTotalTokens is null unless the endpoint reported usage for every round of every run.
	MedianTotalTokens *float64 `json:"median_total_tokens"`
	// MedianCost is null unless the benchmark had prices and every run has token counts.
	MedianCost *float64 `json:"median_cost"`
	// VsPlain compares a code mode with the plain mode of the same model; null for the plain
	// mode itself and when plain did not run.
	VsPlain *Comparison `json:"vs_plain"`
	// MedianBytes is the median of request plus response bytes, which is what a table shows
	// when there are no tokens.
	MedianBytes           float64 `json:"median_bytes"`
	MedianToolResultBytes float64 `json:"median_tool_result_bytes"`
	MedianWallSeconds     float64 `json:"median_wall_seconds"`
	RepairAttempts        int     `json:"repair_attempts"`
	// RepeatedToolCalls totals the runs' repeated calls.
	RepeatedToolCalls int `json:"repeated_tool_calls"`
	// MedianPeakPromptTokens is the median of the runs' largest single prompt; null under the same
	// condition as MedianTotalTokens.
	MedianPeakPromptTokens *float64 `json:"median_peak_prompt_tokens"`
	// ItemsExpected and ItemsRight total the items of the runs that have any; both are null when
	// no run of the mode has.
	ItemsExpected *int `json:"items_expected"`
	ItemsRight    *int `json:"items_right"`
}

// Comparison holds a mode's medians as a change from the plain mode's: -0.4 is 40% less than
// plain, 0.25 is 25% more. A field is null when either median is missing or plain's is zero.
type Comparison struct {
	MedianTotalTokens *float64 `json:"median_total_tokens_change"`
	MedianCost        *float64 `json:"median_cost_change"`
}

var allOutcomes = []Outcome{OutcomeAnswered, OutcomeRoundLimit, OutcomeTimeout, OutcomeEndpointError, OutcomeMalformedToolCall}

func newReport(cfg Config) *Report {
	ids := make([]string, len(cfg.Tasks))
	for i, t := range cfg.Tasks {
		ids[i] = t.ID
	}
	var inputPrice, outputPrice *float64
	if cfg.Prices != nil {
		prices := *cfg.Prices
		inputPrice, outputPrice = &prices.Input, &prices.Output
	}
	var effort *string
	if cfg.ReasoningEffort != "" {
		effort = &cfg.ReasoningEffort
	}
	return &Report{
		SchemaVersion: SchemaVersion,
		Version:       cfg.Version,
		StartedAt:     time.Now().UTC().Format(time.RFC3339),
		Settings: Settings{
			Upstream: cfg.Upstream, VisibleTools: cfg.VisibleTools, PlainMaxTools: cfg.PlainMaxTools,
			Tasks: len(cfg.Tasks), Repeat: cfg.Repeat, MaxRounds: cfg.MaxRounds, Temperature: cfg.Temperature,
			ReasoningEffort: effort,
			TimeoutSeconds:  cfg.Timeout.Seconds(), Modes: cfg.modes(), SystemPrompts: cfg.SystemPrompts, TaskIDs: ids,
			InputPrice: inputPrice, OutputPrice: outputPrice,
		},
		Models: []ModelReport{},
	}
}

// summarize builds the summary of each mode that has runs, in the given order.
func summarize(runs []Run, modes []Mode) []ModeSummary {
	out := []ModeSummary{}
	for _, mode := range modes {
		var inMode []Run
		for _, r := range runs {
			if r.Mode == mode {
				inMode = append(inMode, r)
			}
		}
		if len(inMode) > 0 {
			out = append(out, summarizeMode(mode, inMode))
		}
	}
	compareWithPlain(out)
	return out
}

// compareWithPlain fills VsPlain of every other mode when the plain mode ran.
func compareWithPlain(modes []ModeSummary) {
	var plain *ModeSummary
	for i := range modes {
		if modes[i].Mode == ModePlain {
			plain = &modes[i]
		}
	}
	if plain == nil {
		return
	}
	for i := range modes {
		if modes[i].Mode == ModePlain {
			continue
		}
		modes[i].VsPlain = &Comparison{
			MedianTotalTokens: change(modes[i].MedianTotalTokens, plain.MedianTotalTokens),
			MedianCost:        change(modes[i].MedianCost, plain.MedianCost),
		}
	}
}

// change is (value - base) / base, or nil when either is missing or base is zero.
func change(value, base *float64) *float64 {
	if value == nil || base == nil || *base == 0 {
		return nil
	}
	c := (*value - *base) / *base
	return &c
}

func summarizeMode(mode Mode, runs []Run) ModeSummary {
	s := ModeSummary{Mode: mode, Runs: len(runs), Outcomes: map[Outcome]int{}}
	for _, o := range allOutcomes {
		s.Outcomes[o] = 0
	}
	var rounds, tokens, peaks, costs, bytesTotal, results, wall []float64
	allTokens := true
	for _, r := range runs {
		if r.Passed {
			s.Passed++
		}
		s.Outcomes[r.Outcome]++
		s.RepairAttempts += r.RepairAttempts
		s.RepeatedToolCalls += r.RepeatedToolCalls
		rounds = append(rounds, float64(r.Rounds))
		bytesTotal = append(bytesTotal, float64(r.RequestBytes+r.ResponseBytes))
		results = append(results, float64(r.ToolResultBytes))
		wall = append(wall, r.WallSeconds)
		if r.TotalTokens == nil {
			allTokens = false
		} else {
			tokens = append(tokens, float64(*r.TotalTokens))
		}
		if r.PeakPromptTokens != nil {
			peaks = append(peaks, float64(*r.PeakPromptTokens))
		}
		if r.Cost != nil {
			costs = append(costs, *r.Cost)
		}
		s.addItems(r)
	}
	s.MedianRounds, s.MedianBytes = median(rounds), median(bytesTotal)
	s.MedianToolResultBytes, s.MedianWallSeconds = median(results), median(wall)
	if allTokens {
		m := median(tokens)
		s.MedianTotalTokens = &m
	}
	if len(runs) > 0 && len(peaks) == len(runs) {
		m := median(peaks)
		s.MedianPeakPromptTokens = &m
	}
	if len(costs) == len(runs) {
		m := median(costs)
		s.MedianCost = &m
	}
	return s
}

// addItems adds the items of a run that has them to the mode's totals.
func (s *ModeSummary) addItems(r Run) {
	if r.ItemsExpected == nil || r.ItemsRight == nil {
		return
	}
	if s.ItemsExpected == nil {
		s.ItemsExpected, s.ItemsRight = new(int), new(int)
	}
	*s.ItemsExpected += *r.ItemsExpected
	*s.ItemsRight += *r.ItemsRight
}

// WriteJSON writes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("encoding the results: %w", err)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// WriteTable writes, for each model, a table of the modes and a grid of pass and fail per task.
func (r *Report) WriteTable(w io.Writer) {
	for i, m := range r.Models {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "model: %s\n", m.Model)
		writeSummaryTable(w, m)
		writeComparison(w, m)
		writeOfferNote(w, m)
		fmt.Fprintln(w)
		r.writeGrid(w, m)
	}
}

func writeSummaryTable(w io.Writer, m ModelReport) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	priced, scored := false, false
	for _, s := range m.Modes {
		priced = priced || s.MedianCost != nil
		scored = scored || s.ItemsExpected != nil
	}
	header := "mode\tpassed\tmed rounds\tmed tokens\tmed result B\tmed wall s\trepairs\trepeats"
	if scored {
		header += "\titems"
	}
	if priced {
		header += "\tmed cost"
	}
	fmt.Fprintln(tw, header)
	usedBytes := false
	for _, s := range m.Modes {
		tokens := ""
		if s.MedianTotalTokens != nil {
			tokens = formatNumber(*s.MedianTotalTokens)
		} else {
			tokens = formatNumber(s.MedianBytes) + " B"
			usedBytes = true
		}
		fmt.Fprintf(tw, "%s\t%d/%d\t%s\t%s\t%s\t%s\t%d\t%d", s.Mode, s.Passed, s.Runs, formatNumber(s.MedianRounds), tokens,
			formatNumber(s.MedianToolResultBytes), formatNumber(s.MedianWallSeconds), s.RepairAttempts, s.RepeatedToolCalls)
		if scored {
			items := "-"
			if s.ItemsExpected != nil {
				items = fmt.Sprintf("%d/%d", *s.ItemsRight, *s.ItemsExpected)
			}
			fmt.Fprintf(tw, "\t%s", items)
		}
		if priced {
			cost := "-"
			if s.MedianCost != nil {
				cost = strconv.FormatFloat(*s.MedianCost, 'f', 6, 64)
			}
			fmt.Fprintf(tw, "\t%s", cost)
		}
		fmt.Fprintln(tw)
	}
	_ = tw.Flush() // the writer is the terminal; a failed write has no recovery
	if usedBytes {
		fmt.Fprintln(w, "B in the tokens column: request plus response bytes, because the endpoint reported no token usage")
	}
}

// writeComparison says, for each code mode, how its median tokens and cost differ from plain's.
// The medians cover every run, passed or not, so the pass counts above belong beside them.
func writeComparison(w io.Writer, m ModelReport) {
	for _, s := range m.Modes {
		if s.VsPlain == nil || s.VsPlain.MedianTotalTokens == nil {
			continue
		}
		fmt.Fprintf(w, "%s against plain: median tokens %s", s.Mode, formatChange(*s.VsPlain.MedianTotalTokens))
		if s.VsPlain.MedianCost != nil {
			fmt.Fprintf(w, ", median cost %s", formatChange(*s.VsPlain.MedianCost))
		}
		fmt.Fprintln(w)
	}
}

// formatChange prints a fraction as a signed whole percentage.
func formatChange(c float64) string {
	return fmt.Sprintf("%+.0f%%", c*100)
}

// writeOfferNote says how many of the visible tools the plain runs were offered.
func writeOfferNote(w io.Writer, m ModelReport) {
	least, most, visible, skipped, seen := 0, 0, 0, 0, false
	for _, run := range m.Runs {
		if run.Mode != ModePlain {
			continue
		}
		if !seen || run.ToolsOffered < least {
			least = run.ToolsOffered
		}
		most = max(most, run.ToolsOffered)
		visible, skipped, seen = run.ToolsVisible, run.ToolsSkippedName, true
	}
	if !seen {
		return
	}
	offered := strconv.Itoa(least)
	if least != most {
		offered = fmt.Sprintf("%d to %d", least, most)
	}
	fmt.Fprintf(w, "plain offered %s of %d visible tools per task", offered, visible)
	if skipped > 0 {
		fmt.Fprintf(w, " (%d left out: the name is not valid for function calling)", skipped)
	}
	fmt.Fprintln(w)
}

// writeGrid writes one row per task and one column per mode.
func (r *Report) writeGrid(w io.Writer, m ModelReport) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	header := []string{"task"}
	for _, s := range m.Modes {
		header = append(header, string(s.Mode))
	}
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, id := range r.Settings.TaskIDs {
		cells := []string{id}
		for _, s := range m.Modes {
			cells = append(cells, gridCell(m.Runs, id, s.Mode))
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	_ = tw.Flush() // the writer is the terminal; a failed write has no recovery
}

// gridCell is "pass" or "fail" for one run, with the outcome beside a failure that was not a
// wrong answer, and passed/total for several repeats.
func gridCell(runs []Run, task string, mode Mode) string {
	var matching []Run
	for _, run := range runs {
		if run.Task == task && run.Mode == mode {
			matching = append(matching, run)
		}
	}
	switch len(matching) {
	case 0:
		return "-"
	case 1:
		run := matching[0]
		switch {
		case run.Passed:
			return "pass"
		case run.Outcome != OutcomeAnswered:
			return "fail (" + string(run.Outcome) + ")"
		}
		return "fail"
	}
	passed := 0
	for _, run := range matching {
		if run.Passed {
			passed++
		}
	}
	return fmt.Sprintf("%d/%d", passed, len(matching))
}

// formatNumber prints a number with at most one decimal.
func formatNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}
