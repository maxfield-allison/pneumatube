// Package clientbench compares a model client with and without Pneumatube in front of one
// upstream. It holds the common result format of every client arm, the scorer (the rules of
// package bench), the parsers of what each client prints and the table generator. The driver
// that runs the clients is cmd/clientbench.
package clientbench

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/bench"
)

// The arms of a comparison: the upstream attached directly or through Pneumatube, without the
// client's tool search or with it, where the client defers tool definitions.
const (
	ArmDirect           = "direct"
	ArmPneumatube       = "pneumatube"
	ArmDirectSearch     = ArmDirect + searchSuffix
	ArmPneumatubeSearch = ArmPneumatube + searchSuffix

	searchSuffix = "-search"
)

// Arms lists every arm in the order a table shows them.
func Arms() []string {
	return []string{ArmDirect, ArmDirectSearch, ArmPneumatube, ArmPneumatubeSearch}
}

// UsesPneumatube reports whether an arm has Pneumatube in front of the upstream.
func UsesPneumatube(arm string) bool { return strings.HasPrefix(arm, ArmPneumatube) }

// UsesToolSearch reports whether an arm leaves the client its tool search.
func UsesToolSearch(arm string) bool { return strings.HasSuffix(arm, searchSuffix) }

// How a run ended.
const (
	OutcomeAnswered    = "answered"
	OutcomeTimeout     = "timeout"
	OutcomeClientError = "client_error"
	OutcomeSetupError  = "setup_error"
	OutcomeNoAnswer    = "no_answer"
	OutcomeToolRefused = "tool_refused"
	OutcomeRateLimited = "rate_limited"
)

const schemaVersion = 1

// File is the results of one client.
type File struct {
	SchemaVersion int    `json:"schema_version"`
	Client        string `json:"client"`
	ClientVersion string `json:"client_version"`
	Pneumatube    string `json:"pneumatube_version"`
	StandIn       bool   `json:"stand_in,omitempty"`
	// SystemPrompt is what both arms were given, where the driver chose it.
	SystemPrompt string `json:"system_prompt,omitempty"`
	// Attempts counts every client run started, including ones later replaced.
	Attempts int `json:"attempts"`
	// SpentUSD sums the cost the client reported over every attempt.
	SpentUSD float64 `json:"spent_usd"`
	Runs     []Run   `json:"runs"`
}

// Cell names one planned run.
type Cell struct {
	Model    string `json:"model"`
	Arm      string `json:"arm"`
	Task     string `json:"task"`
	ChainPad int    `json:"chain_pad"`
	Repeat   int    `json:"repeat"`
	// ExtraTools is how many tools the upstream listed beyond its usual ones.
	ExtraTools int `json:"extra_tools,omitempty"`
}

// Run is one run of one task. A pointer is null when the client does not report the value.
type Run struct {
	Cell
	ResolvedModel string `json:"resolved_model,omitempty"`
	Outcome       string `json:"outcome"`
	Error         string `json:"error,omitempty"`
	Passed        bool   `json:"passed"`
	Failed        string `json:"failed_expectation,omitempty"`
	ItemsExpected *int   `json:"items_expected"`
	ItemsRight    *int   `json:"items_right"`
	Rounds        *int   `json:"rounds"`
	ToolCalls     *int   `json:"tool_calls"`
	// InputTokens is the whole prompt side, cached tokens included. CachedTokens is the part
	// read from a cache and CacheWriteTokens the part written to one.
	InputTokens      *int     `json:"input_tokens"`
	CachedTokens     *int     `json:"cached_tokens"`
	CacheWriteTokens *int     `json:"cache_write_tokens"`
	OutputTokens     *int     `json:"output_tokens"`
	ThinkingTokens   *int     `json:"thinking_tokens,omitempty"`
	CostUSD          *float64 `json:"cost_usd"`
	DurationSeconds  float64  `json:"duration_seconds"`
	Answer           string   `json:"answer"`
	// Marker is the invented text put before the question so that no other run's cached
	// conversation can match this one.
	Marker          string `json:"marker,omitempty"`
	ToolSearchCalls int    `json:"tool_search_calls"`
	// OfferedTools is how many tools of the MCP server the client says it was given.
	OfferedTools int `json:"offered_tools,omitempty"`
	// BenchMode records the underlying mode when a local arm is given a custom label.
	BenchMode          bench.Mode `json:"bench_mode,omitempty"`
	VisibleTools       *int       `json:"visible_tools,omitempty"`
	BuildVersion       string     `json:"build_version,omitempty"`
	SettingsDigest     string     `json:"settings_digest,omitempty"`
	ServerInstructions *bool      `json:"server_instructions,omitempty"`
	// Requests holds the input usage of each model request, in order.
	Requests []Request `json:"requests,omitempty"`
	// Raw names the file, beside the results, that holds what the client printed.
	Raw string `json:"raw,omitempty"`
}

// Score marks a run by the rules of its task. A run that ended without an answer fails.
func Score(run *Run, task bench.Task) {
	run.Passed, run.Failed = false, ""
	if len(task.Expect.Items) > 0 {
		score := task.Expect.ScoreItems(run.Answer)
		if run.Outcome != OutcomeAnswered {
			score.Right = 0
		}
		run.ItemsExpected, run.ItemsRight = &score.Expected, &score.Right
	}
	if run.Outcome == OutcomeAnswered {
		run.Passed, run.Failed = task.Expect.Check(run.Answer)
	}
}

// Find returns the run of a cell, or nil.
func (f *File) Find(cell Cell) *Run {
	for i := range f.Runs {
		if f.Runs[i].Cell == cell {
			return &f.Runs[i]
		}
	}
	return nil
}

// Put adds a run, replacing an earlier run of the same cell.
func (f *File) Put(run Run) {
	f.Runs = slices.DeleteFunc(f.Runs, func(r Run) bool { return r.Cell == run.Cell })
	f.Runs = append(f.Runs, run)
}

// Load reads a results file.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the results: %w", err)
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("decoding the results %s: %w", path, err)
	}
	if f.SchemaVersion != schemaVersion {
		return nil, fmt.Errorf("results %s have schema version %d, want %d", path, f.SchemaVersion, schemaVersion)
	}
	return &f, nil
}

// Save writes a results file, readable by its owner only, replacing it in one step so that an
// interrupted run does not leave half a file.
func (f *File) Save(path string) error {
	f.SchemaVersion = schemaVersion
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the results: %w", err)
	}
	if err := os.WriteFile(path+".tmp", append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("writing the results: %w", err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return fmt.Errorf("replacing the results: %w", err)
	}
	return nil
}
