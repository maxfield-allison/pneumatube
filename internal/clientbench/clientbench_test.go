package clientbench

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/bench"
)

func siteTask(t *testing.T) bench.Task {
	t.Helper()
	tasks, err := bench.ParseTasks([]byte(`tasks:
  - id: sites
    prompt: p
    expect:
      items: {"A-17": Dallas Two, "A-18": Chicago One}
`))
	if err != nil {
		t.Fatal(err)
	}
	return tasks[0]
}

func TestScoreCountsItemsAndFailsAnIncompleteAnswer(t *testing.T) {
	run := Run{Outcome: OutcomeAnswered, Answer: "A-17=Dallas Two\nA-18=Seattle Three"}

	Score(&run, siteTask(t))

	if run.Passed || *run.ItemsRight != 1 || *run.ItemsExpected != 2 {
		t.Errorf("passed=%v right=%d expected=%d", run.Passed, *run.ItemsRight, *run.ItemsExpected)
	}
}

func TestScoreFailsARightAnswerOfARunThatTimedOut(t *testing.T) {
	run := Run{Outcome: OutcomeTimeout, Answer: "A-17=Dallas Two\nA-18=Chicago One"}

	Score(&run, siteTask(t))

	if run.Passed || *run.ItemsRight != 0 {
		t.Errorf("passed=%v right=%d, want a failure with no item", run.Passed, *run.ItemsRight)
	}
}

const initLine = `{"type":"system","subtype":"init","model":"m-1","tools":["mcp__bench__get_alert"],"mcp_servers":[{"name":"bench","status":"connected"}]}`

const resultLine = `{"type":"result","subtype":"success","is_error":false,"result":"2","duration_ms":1500,"total_cost_usd":0.5,` +
	`"modelUsage":{"m-1":{"inputTokens":10,"outputTokens":7,"cacheReadInputTokens":100,"cacheCreationInputTokens":20}}}`

func TestParseClaudeReadsRoundsCallsAndTokens(t *testing.T) {
	// One reply is printed as two events that share its id.
	stream := strings.Join([]string{
		initLine,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"a","content":[{"type":"text","text":"x"}]}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"a","content":[{"type":"tool_use","id":"t1"}]}}`,
		`{"type":"user","message":{"content":[]}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"b","content":[{"type":"text","text":"2"}]}}`,
		resultLine,
	}, "\n")
	var run Run

	err := ParseClaude(strings.NewReader(stream), &run)

	if err != nil {
		t.Fatal(err)
	}
	got := []int{*run.Rounds, *run.ToolCalls, *run.InputTokens, *run.CachedTokens, *run.CacheWriteTokens, *run.OutputTokens}
	if want := []int{2, 1, 130, 100, 20, 7}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if run.Outcome != OutcomeAnswered || run.Answer != "2" || run.DurationSeconds != 1.5 || *run.CostUSD != 0.5 || run.ResolvedModel != "m-1" {
		t.Errorf("got %+v", run)
	}
}

func TestParseClaudeRefusesARunThatDidNotMeasureTheArm(t *testing.T) {
	tests := []struct{ name, init string }{
		{"server not connected", strings.Replace(initLine, `"connected"`, `"failed"`, 1)},
		{"a built-in tool offered", strings.Replace(initLine, `"mcp__bench__get_alert"`, `"mcp__bench__get_alert","Bash"`, 1)},
		{"no tool offered", strings.Replace(initLine, `"mcp__bench__get_alert"`, ``, 1)},
		{"no init event", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var run Run

			err := ParseClaude(strings.NewReader(tt.init+"\n"+resultLine), &run)

			if err != nil || run.Outcome != OutcomeSetupError || run.Error == "" {
				t.Errorf("err=%v outcome=%q error=%q", err, run.Outcome, run.Error)
			}
		})
	}
}

func TestParseClaudeReportsOutputWithoutAResult(t *testing.T) {
	var run Run

	err := ParseClaude(strings.NewReader(initLine), &run)

	if err == nil {
		t.Error("want an error")
	}
}

func TestFromBenchPreservesPythonAlongsideTheOriginalArms(t *testing.T) {
	report := &bench.Report{Models: []bench.ModelReport{{Model: "m", Runs: []bench.Run{
		{Task: "chain-3", Mode: bench.ModePlain, Repeat: 1, Outcome: "answered", Passed: true, Rounds: 4},
		{Task: "chain-3", Mode: bench.ModeCodeTypeScript, Repeat: 1, Outcome: "round_limit", Rounds: 30},
		{Task: "chain-3", Mode: bench.ModeCodePython, Repeat: 1},
	}}}}

	runs := FromBench(report, 4000)

	if len(runs) != 3 || runs[0].Arm != ArmDirect || runs[1].Arm != ArmPneumatube || runs[2].Arm != "code-python" || !runs[0].Passed ||
		runs[1].Outcome != "round_limit" || *runs[1].Rounds != 30 || runs[0].InputTokens != nil || runs[0].ChainPad != 4000 {
		t.Errorf("got %+v", runs)
	}
}

func TestTableShowsCostRangesAndWhetherTheyOverlap(t *testing.T) {
	tests := []struct {
		name  string
		costs []float64
		want  string
	}{
		{"dearer and apart", []float64{0.005, 0.006, 0.007}, "+200%, ranges apart"},
		{"dearer but overlapping", []float64{0.003, 0.004, 0.009}, "+100%, ranges overlap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &File{Client: "c", ClientVersion: "1"}
			for repeat, v := range []float64{0.001, 0.002, 0.004} {
				cell := Cell{Model: "m", Task: "count-open", Repeat: repeat, Arm: ArmDirect}
				direct, code := v, tt.costs[repeat]
				f.Put(Run{Cell: cell, Passed: true, CostUSD: &direct, DurationSeconds: 2})
				cell.Arm = ArmPneumatube
				f.Put(Run{Cell: cell, CostUSD: &code, DurationSeconds: 1})
			}
			var out strings.Builder

			f.WriteTable(&out)

			if !strings.Contains(out.String(), "| 0.0020 (0.0010 to 0.0040) |") || !strings.Contains(out.String(), "| "+tt.want+" |") ||
				!strings.Contains(out.String(), "| 3 of 3 / 0 of 3 | - / - | - / - | - / - | - / - | 2.0 / 1.0 |") {
				t.Errorf("got\n%s", out.String())
			}
		})
	}
}

func TestParseClaudeCountsToolSearchAndKeepsEachRequestOnce(t *testing.T) {
	stream := strings.Join([]string{
		strings.Replace(initLine, `"mcp__bench__get_alert"`, `"mcp__bench__get_alert","ToolSearch"`, 1),
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"a","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":2,"cache_read_input_tokens":5,"cache_creation_input_tokens":7}}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"a","content":[{"type":"tool_use","id":"t1","name":"ToolSearch"}],"usage":{"input_tokens":2,"cache_read_input_tokens":5,"cache_creation_input_tokens":7}}}`,
		resultLine,
	}, "\n")
	run := Run{Cell: Cell{Arm: ArmDirectSearch}}

	err := ParseClaude(strings.NewReader(stream), &run)

	if err != nil || run.Outcome != OutcomeAnswered || run.ToolSearchCalls != 1 || !slices.Equal(run.Requests, []Request{{Input: 2, CacheRead: 5, CacheWrite: 7}}) {
		t.Errorf("err=%v run=%+v", err, run)
	}
}

func TestReusedFromElsewhereCountsOnlyWhatTheRunCannotHaveWritten(t *testing.T) {
	tests := []struct {
		name     string
		requests []Request
		want     int
	}{
		{"reads only its own earlier request", []Request{{Input: 2, CacheRead: 100, CacheWrite: 10}, {Input: 2, CacheRead: 112, CacheWrite: 50}}, 0},
		{"reads more than it had sent", []Request{{Input: 2, CacheRead: 100}, {Input: 2, CacheRead: 602}}, 500},
		{"one request", []Request{{CacheRead: 100}}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ReusedFromElsewhere(tt.requests)

			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestPutReplacesTheRunOfACell(t *testing.T) {
	f := &File{}
	f.Put(Run{Cell: Cell{Task: "a"}, Outcome: OutcomeSetupError})

	f.Put(Run{Cell: Cell{Task: "a"}, Outcome: OutcomeAnswered})

	if len(f.Runs) != 1 || f.Find(Cell{Task: "a"}).Outcome != OutcomeAnswered {
		t.Errorf("got %+v", f.Runs)
	}
}

func TestLegacyResultsLoadAndKeepTheirArmLabels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local.json")
	const legacy = `{"schema_version":1,"client":"pneumatube-bench","runs":[
		{"model":"m","arm":"direct","task":"chain-3","repeat":1,"passed":true},
		{"model":"m","arm":"pneumatube","task":"chain-3","repeat":1,"passed":true}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := Load(path)

	if err != nil {
		t.Fatal(err)
	}
	var table strings.Builder
	f.WriteTable(&table)
	if len(f.Runs) != 2 || !strings.Contains(table.String(), "correct (direct / pneumatube)") {
		t.Errorf("legacy arm labels missing from %s", table.String())
	}
}
