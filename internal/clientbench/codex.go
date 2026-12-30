package clientbench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// codexFeaturesOff are the client's own tools and sources that would let a run answer from
// anything but the one MCP server, or load what the machine's user has configured.
var codexFeaturesOff = []string{
	"apps", "plugins", "hooks", "memories", "goals", "multi_agent", "multi_agent_v2", "shell_tool",
	"unified_exec", "image_generation", "view_image", "tool_suggest", "browser_use", "computer_use",
	"in_app_browser", "sleep_tool", "shell_snapshot",
}

// CodexArgs is the command line of one `codex exec` run with one MCP server over HTTP. Codex runs
// tools through its own code mode, so its direct arm is not plain tool calling.
func CodexArgs(model, prompt, serverURL string) []string {
	return codexArgs(model, prompt, serverURL, false)
}

// CodexNativeShellArgs keeps the native shell tools and applies a read-only permissions
// profile inside the launcher. /codex is the launcher's Codex home.
func CodexNativeShellArgs(model, prompt, serverURL string) []string {
	return codexArgs(model, prompt, serverURL, true)
}

func codexArgs(model, prompt, serverURL string, nativeShell bool) []string {
	server := "mcp_servers." + ServerName
	args := []string{
		"exec", "--json", "--ephemeral",
		"--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
		"--web-search", "disabled", "--no-subagents",
		"--model", model, "--effort", "medium",
		"-c", server + ".url=" + strconv.Quote(serverURL),
		"-c", server + `.default_tools_approval_mode="approve"`,
		"-c", `approval_policy="never"`,
		"-c", "project_doc_max_bytes=0",
	}
	if nativeShell {
		args = append(args, "--enable", "shell_tool",
			"-c", `default_permissions="clientbench-shell"`,
			"-c", `permissions.clientbench-shell.filesystem={":root"="deny",":minimal"="read","/work"="read","/codex"="deny","/proc"="deny"}`,
			"-c", "permissions.clientbench-shell.network.enabled=false",
			"-c", `shell_environment_policy.inherit="none"`)
	} else {
		args = append(args, "--sandbox", "read-only")
	}
	for _, feature := range codexFeaturesOff {
		if nativeShell && (feature == "shell_tool" || feature == "unified_exec") {
			continue
		}
		args = append(args, "--disable", feature)
	}
	return append(args, prompt)
}

// ParseCodex reads the JSON events of one `codex exec`. ToolCalls counts MCP calls and Rounds
// counts the client's own scripts, which Codex calls exec.
func ParseCodex(r io.Reader, run *Run) error {
	var mcpCalls, scripts, input, cached, cacheWrite, output int
	var failure string
	finished := false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxEventBytes)
	for scanner.Scan() {
		var event struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Item    struct {
				Type  string `json:"type"`
				Tool  string `json:"tool"`
				Text  string `json:"text"`
				Phase string `json:"phase"`
			} `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Usage *struct {
				Input      int `json:"input_tokens"`
				Cached     int `json:"cached_input_tokens"`
				CacheWrite int `json:"cache_write_input_tokens"`
				Output     int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return fmt.Errorf("decoding an event: %w", err)
		}
		switch event.Type {
		case "error", "turn.failed":
			failure = event.Message + event.Error.Message
		case "turn.completed":
			if event.Usage == nil {
				continue
			}
			finished = true
			input += event.Usage.Input
			cached += event.Usage.Cached
			cacheWrite += event.Usage.CacheWrite
			output += event.Usage.Output
		case "item.completed":
			switch item := event.Item; {
			case item.Type == "mcp_tool_call":
				mcpCalls++
			case item.Type == "tool_call" && item.Tool == "exec":
				scripts++
			case item.Type == "agent_message" && item.Phase != "commentary":
				run.Answer = item.Text
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading the events: %w", err)
	}
	run.ToolCalls, run.Rounds = &mcpCalls, &scripts
	if !finished {
		return fmt.Errorf("the turn did not complete: %s", failure)
	}
	run.InputTokens, run.CachedTokens, run.CacheWriteTokens, run.OutputTokens = &input, &cached, &cacheWrite, &output
	run.ResolvedModel, run.Outcome = run.Model, OutcomeAnswered
	return nil
}
