package clientbench

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ServerName is the name both arms give their one MCP server, so tool names start alike.
const ServerName = "bench"

const (
	maxEventBytes  = 16 << 20
	toolSearchTool = "ToolSearch"
)

// ClaudeArgs is the command line of one headless Claude Code run with the one MCP server of
// mcpConfig and no built-in tools, except the client's tool search when toolSearch is set.
// --restricted leaves user, project and local settings out.
func ClaudeArgs(model, prompt, mcpConfig, systemPrompt string, toolSearch bool) []string {
	builtin, allowed := "", "mcp__"+ServerName
	if toolSearch {
		builtin, allowed = toolSearchTool, allowed+","+toolSearchTool
	}
	return []string{
		"-p", prompt,
		"--model", model,
		"--output-format", "stream-json", "--verbose",
		"--restricted",
		"--strict-mcp-config", "--mcp-config", mcpConfig,
		"--tools", builtin,
		"--allowedTools", allowed,
		"--permission-mode", "dontAsk",
		"--system-prompt", systemPrompt,
		"--disable-slash-commands",
		"--no-session-persistence",
	}
}

type claudeEvent struct {
	Type            string  `json:"type"`
	Subtype         string  `json:"subtype"`
	Model           string  `json:"model"`
	ParentToolUseID *string `json:"parent_tool_use_id"`
	Message         *struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int `json:"input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	Tools      []string `json:"tools"`
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
	Result       string   `json:"result"`
	IsError      bool     `json:"is_error"`
	DurationMS   float64  `json:"duration_ms"`
	TotalCostUSD *float64 `json:"total_cost_usd"`
	ModelUsage   map[string]struct {
		InputTokens              int `json:"inputTokens"`
		OutputTokens             int `json:"outputTokens"`
		CacheReadInputTokens     int `json:"cacheReadInputTokens"`
		CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
	} `json:"modelUsage"`
}

// ParseClaude reads the stream-json output of one run into run. A run whose MCP server did not
// connect, or that was offered a tool from anywhere else, is a setup error: it measured
// nothing. An error means the output could not be read at all.
func ParseClaude(r io.Reader, run *Run) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), maxEventBytes)
	replies, calls := map[string]bool{}, map[string]string{}
	setup := "the client's output has no init event"
	var sawResult bool
	for lines.Scan() {
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		var e claudeEvent
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			return fmt.Errorf("decoding a line of the client's output: %w", err)
		}
		switch {
		case e.Type == "system" && e.Subtype == "init":
			run.ResolvedModel, setup = e.Model, checkInit(e, UsesToolSearch(run.Arm))
			run.OfferedTools = len(slices.DeleteFunc(slices.Clone(e.Tools), func(tool string) bool { return tool == toolSearchTool }))
		case e.Type == "assistant" && e.ParentToolUseID == nil && e.Message != nil:
			// A reply printed as several events repeats its usage in each.
			if u := e.Message.Usage; u != nil && !replies[e.Message.ID] {
				run.Requests = append(run.Requests, Request{Input: u.InputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens})
			}
			replies[e.Message.ID] = true
			if err := collectCalls(e.Message.Content, calls); err != nil {
				return err
			}
		case e.Type == "result":
			sawResult = true
			readResult(e, run)
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("reading the client's output: %w", err)
	}
	if !sawResult {
		return errors.New("the client's output has no result event")
	}
	rounds, toolCalls := len(replies), len(calls)
	run.Rounds, run.ToolCalls = &rounds, &toolCalls
	run.ToolSearchCalls = 0
	for _, name := range calls {
		if name == toolSearchTool {
			run.ToolSearchCalls++
		}
	}
	if setup != "" {
		run.Outcome, run.Error = OutcomeSetupError, setup
	}
	return nil
}

// checkInit returns why a run is not the one that was planned, or "" when it is.
func checkInit(e claudeEvent, toolSearch bool) string {
	if toolSearch != slices.Contains(e.Tools, toolSearchTool) {
		return fmt.Sprintf("tool search was offered: %v, want %v", !toolSearch, toolSearch)
	}
	for _, tool := range e.Tools {
		if !strings.HasPrefix(tool, "mcp__"+ServerName+"__") && tool != toolSearchTool {
			return "a tool from outside the benchmark server was offered: " + tool
		}
	}
	if len(e.Tools) == 0 || len(e.MCPServers) != 1 || e.MCPServers[0].Name != ServerName || e.MCPServers[0].Status != "connected" {
		return "the benchmark's MCP server was not the one connected server"
	}
	return ""
}

// collectCalls records the tool name of each call by the call's id.
func collectCalls(content json.RawMessage, calls map[string]string) error {
	var blocks []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return fmt.Errorf("decoding a reply of the model: %w", err)
	}
	for _, b := range blocks {
		if b.Type == "tool_use" {
			calls[b.ID] = b.Name
		}
	}
	return nil
}

func readResult(e claudeEvent, run *Run) {
	run.Answer, run.Outcome = e.Result, OutcomeAnswered
	if e.IsError || e.Subtype != "success" {
		run.Outcome, run.Error = OutcomeClientError, strings.TrimSpace(e.Subtype+" "+e.Result)
	}
	run.DurationSeconds = e.DurationMS / 1000
	run.CostUSD = e.TotalCostUSD
	if len(e.ModelUsage) == 0 {
		return
	}
	// Summed over every model the client used, so a helper call of its own is not left out.
	var input, cached, written, output int
	models := make([]string, 0, len(e.ModelUsage))
	for name, u := range e.ModelUsage {
		models = append(models, name)
		input += u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
		cached += u.CacheReadInputTokens
		written += u.CacheCreationInputTokens
		output += u.OutputTokens
	}
	if len(models) > 1 {
		slices.Sort(models)
		run.ResolvedModel = strings.Join(models, "+")
	}
	run.InputTokens, run.CachedTokens, run.CacheWriteTokens, run.OutputTokens = &input, &cached, &written, &output
}
