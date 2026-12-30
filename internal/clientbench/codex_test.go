package clientbench

import (
	"slices"
	"strings"
	"testing"
)

const codexUsage = `{"type":"turn.completed","usage":{"input_tokens":32006,"cached_input_tokens":27840,"cache_write_input_tokens":0,"output_tokens":81}}`

func TestParseCodexKeepsTheFinalAnswerAndCountsCallsAndTokens(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"I will look.","phase":"commentary"}}`,
		`{"type":"item.started","item":{"type":"mcp_tool_call","server":"bench","tool":"list_items"}}`,
		`{"type":"item.completed","item":{"type":"mcp_tool_call","server":"bench","tool":"list_items"}}`,
		`{"type":"item.completed","item":{"type":"tool_call","tool":"exec"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"2","phase":"final_answer"}}`,
		codexUsage,
	}, "\n")
	run := Run{Cell: Cell{Model: "m-1"}}

	err := ParseCodex(strings.NewReader(stream), &run)

	if err != nil || run.Outcome != OutcomeAnswered || run.Answer != "2" || *run.ToolCalls != 1 || *run.Rounds != 1 {
		t.Fatalf("err=%v run=%+v", err, run)
	}
	if *run.InputTokens != 32006 || *run.CachedTokens != 27840 || *run.OutputTokens != 81 {
		t.Errorf("tokens: in=%d cached=%d out=%d", *run.InputTokens, *run.CachedTokens, *run.OutputTokens)
	}
}

func TestParseCodexReportsATurnThatFailed(t *testing.T) {
	var run Run

	err := ParseCodex(strings.NewReader(`{"type":"turn.failed","error":{"message":"usage limit reached"}}`), &run)

	if err == nil || !strings.Contains(err.Error(), "usage limit reached") || run.Outcome == OutcomeAnswered {
		t.Errorf("err=%v outcome=%q", err, run.Outcome)
	}
}

func TestCodexArgsLeaveOnlyTheMeasuredServer(t *testing.T) {
	args := CodexArgs("m-1", "the question", "http://127.0.0.1:1/mcp")

	for _, want := range []string{"--ignore-user-config", "--ephemeral", "shell_tool", "apps", `mcp_servers.bench.url="http://127.0.0.1:1/mcp"`} {
		if !slices.Contains(args, want) {
			t.Errorf("the command line lacks %s", want)
		}
	}
	if args[len(args)-1] != "the question" {
		t.Errorf("the last argument is %q", args[len(args)-1])
	}
}
