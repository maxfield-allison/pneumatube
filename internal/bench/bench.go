package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"time"
)

// SchemaVersion is the version of the JSON results. It changes when a field is removed or its
// meaning changes; adding a field does not change it.
const SchemaVersion = 1

// maxSilentRuns is how many runs in a row may get no reply from the endpoint, before any run has,
// before the benchmark stops and calls the endpoint unusable.
const maxSilentRuns = 3

// ErrEndpointUnusable means the endpoint never answered a request, so there is nothing to report.
var ErrEndpointUnusable = errors.New("the chat endpoint could not be used")

// Config is everything a benchmark needs besides the endpoint.
type Config struct {
	// Version is Pneumatube's version, recorded in the results.
	Version string
	// Upstream names the upstream; VisibleTools counts the tools the policy leaves visible.
	Upstream     string
	VisibleTools int
	// PlainMaxTools is the limit the plain backend was built with, recorded in the results.
	PlainMaxTools int
	Models        []string
	// Backends are the modes to run, in the order a report shows them.
	Backends []Backend
	Tasks    []Task
	Repeat   int
	// MaxRounds applies to a task that sets no max_rounds of its own.
	MaxRounds   int
	Timeout     time.Duration
	Temperature float64
	// ReasoningEffort is what the chat client was set to send, empty when nothing; it is
	// recorded in the results.
	ReasoningEffort string
	// SystemPrompts holds the system prompt of every mode in Backends.
	SystemPrompts map[Mode]string
	// Prices is nil for a report without costs.
	Prices *Prices
}

// Prices are what a million prompt tokens and a million completion tokens cost, in whatever
// currency the operator's prices are in.
type Prices struct {
	Input  float64
	Output float64
}

// cost prices a run's own token counts, or returns nil when there are no prices or no counts.
func (p *Prices) cost(run Run) *float64 {
	if p == nil || run.PromptTokens == nil || run.CompletionTokens == nil {
		return nil
	}
	cost := (float64(*run.PromptTokens)*p.Input + float64(*run.CompletionTokens)*p.Output) / 1e6
	return &cost
}

// Execute runs every task in every mode for every model, in that nesting, one run at a time. It
// returns the report of the runs that finished. The error is ErrEndpointUnusable when the endpoint
// answered nothing, and the context's error when the benchmark was interrupted; the report holds
// what ran before either. progress, when not nil, gets one line per run.
func Execute(ctx context.Context, chat Chat, cfg Config, progress io.Writer) (*Report, error) {
	report := newReport(cfg)
	finish := func(mr ModelReport) *Report {
		if len(mr.Runs) > 0 {
			report.Models = append(report.Models, finishModel(mr, cfg))
		}
		return report
	}
	silent, heardFrom := 0, false
	var firstError string
	for _, model := range cfg.Models {
		mr := ModelReport{Model: model}
		set := RunSettings{Model: model, Temperature: cfg.Temperature, MaxRounds: cfg.MaxRounds, Timeout: cfg.Timeout}
		for _, backend := range cfg.Backends {
			set.SystemPrompt = cfg.SystemPrompts[backend.Mode()]
			for _, task := range cfg.Tasks {
				for rep := 1; rep <= cfg.Repeat; rep++ {
					run := RunTask(ctx, chat, backend, task, set)
					if ctx.Err() != nil {
						return finish(mr), ctx.Err()
					}
					run.Repeat = rep
					run.Cost = cfg.Prices.cost(run)
					mr.Runs = append(mr.Runs, run)
					writeProgress(progress, model, run)
					switch {
					case run.Rounds > 0:
						heardFrom = true
					case !heardFrom:
						silent++
						firstError = firstNonEmpty(firstError, run.Error)
					}
					if !heardFrom && silent >= maxSilentRuns {
						return finish(mr), unusable(firstError)
					}
				}
			}
		}
		finish(mr)
	}
	if !heardFrom && silent > 0 {
		return report, unusable(firstError)
	}
	return report, nil
}

func finishModel(mr ModelReport, cfg Config) ModelReport {
	mr.Modes = summarize(mr.Runs, cfg.modes())
	return mr
}

func (c Config) modes() []Mode {
	modes := make([]Mode, len(c.Backends))
	for i, b := range c.Backends {
		modes[i] = b.Mode()
	}
	return modes
}

func unusable(firstError string) error {
	if firstError == "" {
		return ErrEndpointUnusable
	}
	return fmt.Errorf("%w: %s", ErrEndpointUnusable, firstError)
}

func firstNonEmpty(current, next string) string {
	if current != "" {
		return current
	}
	return next
}

func writeProgress(w io.Writer, model string, run Run) {
	if w == nil {
		return
	}
	status := "pass"
	switch {
	case run.Outcome != OutcomeAnswered:
		status = "fail (" + string(run.Outcome) + ")"
	case !run.Passed:
		status = "fail"
	}
	fmt.Fprintf(w, "bench: %s %s %s #%d %s, rounds=%d\n", model, run.Mode, run.Task, run.Repeat, status, run.Rounds)
}

// median returns the middle of values, or the mean of the two middle ones; zero for no values.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}
