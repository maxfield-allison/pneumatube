package clientbench

import "github.com/maxfield-allison/pneumatube/internal/bench"

// BenchArm is the default clientbench label for a bench mode.
func BenchArm(mode bench.Mode) string {
	switch mode {
	case bench.ModePlain:
		return ArmDirect
	case bench.ModeCodeTypeScript:
		return ArmPneumatube
	default:
		return string(mode)
	}
}

// FromBench imports the verdicts and metrics from every mode in a bench report.
func FromBench(report *bench.Report, chainPad int) []Run {
	var runs []Run
	for _, model := range report.Models {
		for _, r := range model.Runs {
			run := Run{
				Cell:      Cell{Model: model.Model, Arm: BenchArm(r.Mode), Task: r.Task, ChainPad: chainPad, Repeat: r.Repeat},
				BenchMode: r.Mode, OfferedTools: r.ToolsOffered, VisibleTools: new(r.ToolsVisible),
				Outcome: string(r.Outcome), Error: r.Error, Passed: r.Passed, Answer: r.Answer,
				ItemsExpected: r.ItemsExpected, ItemsRight: r.ItemsRight,
				Rounds: &r.Rounds, ToolCalls: &r.ToolCalls,
				InputTokens: r.PromptTokens, OutputTokens: r.CompletionTokens,
				CostUSD: r.Cost, DurationSeconds: r.WallSeconds,
			}
			if r.FailedExpectation != nil {
				run.Failed = *r.FailedExpectation
			}
			runs = append(runs, run)
		}
	}
	return runs
}
