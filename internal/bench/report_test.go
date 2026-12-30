package bench

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"
)

// usedRun is an answered, passing run with the given token counts.
func usedRun(mode Mode, prompt, completion int) Run {
	total := prompt + completion
	return Run{Mode: mode, Passed: true, Outcome: OutcomeAnswered, Rounds: 1, PromptTokens: &prompt, CompletionTokens: &completion, TotalTokens: &total}
}

func TestPricesCostARunFromItsPromptAndCompletionTokens(t *testing.T) {
	prices := &Prices{Input: 2, Output: 10}

	cost := prices.cost(usedRun(ModePlain, 1_000_000, 100_000))

	// 1,000,000 prompt tokens at 2 per million is 2; 100,000 completion tokens at 10 per million is 1.
	if cost == nil || *cost != 3 {
		t.Fatalf("cost = %v, want 3", cost)
	}
	if got := prices.cost(Run{Mode: ModePlain}); got != nil {
		t.Errorf("cost of a run without token counts = %v, want nil", *got)
	}
	var none *Prices
	if got := none.cost(usedRun(ModePlain, 10, 1)); got != nil {
		t.Errorf("cost without prices = %v, want nil", *got)
	}
}

func TestSummarizeComparesEachCodeModeWithPlainByMedianTokensAndCost(t *testing.T) {
	prices := &Prices{Input: 1, Output: 1}
	plain, code := usedRun(ModePlain, 900, 100), usedRun(ModeCodeTypeScript, 550, 50)
	plain.Cost, code.Cost = prices.cost(plain), prices.cost(code)

	modes := summarize([]Run{plain, code}, []Mode{ModePlain, ModeCodeTypeScript})

	if modes[0].VsPlain != nil {
		t.Errorf("plain carries a comparison with itself: %+v", modes[0].VsPlain)
	}
	// 600 tokens against 1,000 is 40% fewer; the equal prices make the cost change the same.
	vs := modes[1].VsPlain
	if vs == nil || vs.MedianTotalTokens == nil || *vs.MedianTotalTokens != -0.4 || vs.MedianCost == nil || math.Abs(*vs.MedianCost+0.4) > 1e-9 {
		t.Fatalf("code mode against plain = %+v, want both changes -0.4", vs)
	}
	var table bytes.Buffer
	(&Report{Models: []ModelReport{{Model: "m", Modes: modes}}}).WriteTable(&table)
	if !strings.Contains(table.String(), "code-typescript against plain: median tokens -40%, median cost -40%\n") {
		t.Errorf("table lacks the comparison line:\n%s", table.String())
	}
}

func TestSummarizeLeavesTheComparisonOutWhenItCannotBeMade(t *testing.T) {
	code := usedRun(ModeCodeTypeScript, 550, 50)

	alone := summarize([]Run{code}, []Mode{ModeCodeTypeScript})
	if alone[0].VsPlain != nil {
		t.Errorf("a code mode without a plain run carries a comparison: %+v", alone[0].VsPlain)
	}

	unmetered := Run{Mode: ModePlain, Passed: true, Outcome: OutcomeAnswered, Rounds: 1}
	modes := summarize([]Run{unmetered, code}, []Mode{ModePlain, ModeCodeTypeScript})
	vs := modes[1].VsPlain
	if vs == nil || vs.MedianTotalTokens != nil || vs.MedianCost != nil || modes[1].MedianCost != nil {
		t.Errorf("comparison with a plain mode that has no token counts = %+v, want null changes and no cost", vs)
	}
	var table bytes.Buffer
	(&Report{Models: []ModelReport{{Model: "m", Modes: modes}}}).WriteTable(&table)
	if strings.Contains(table.String(), "against plain") || strings.Contains(table.String(), "med cost") {
		t.Errorf("table compares or prices modes it has no numbers for:\n%s", table.String())
	}
}

func TestSummarizeTotalsTheItemsOfEachMode(t *testing.T) {
	scored := func(mode Mode, expected, right int) Run {
		run := usedRun(mode, 10, 1)
		run.scoreItems(ItemScore{Expected: expected, Right: right})
		return run
	}
	plain := []Run{scored(ModePlain, 87, 80), scored(ModePlain, 87, 87), usedRun(ModePlain, 10, 1)}
	code := []Run{usedRun(ModeCodeTypeScript, 10, 1)}

	modes := summarize(append(plain, code...), []Mode{ModePlain, ModeCodeTypeScript})

	if got := modes[0]; got.ItemsExpected == nil || *got.ItemsExpected != 174 || *got.ItemsRight != 167 {
		t.Errorf("plain items = %v of %v, want 167 of 174 from the two runs that have items", got.ItemsRight, got.ItemsExpected)
	}
	if got := modes[1]; got.ItemsExpected != nil || got.ItemsRight != nil {
		t.Errorf("a mode without item runs has items %v of %v, want null", got.ItemsRight, got.ItemsExpected)
	}
	var table bytes.Buffer
	(&Report{Models: []ModelReport{{Model: "m", Modes: modes}}}).WriteTable(&table)
	if !strings.Contains(table.String(), "repairs  repeats  items\n") || !strings.Contains(table.String(), "167/174\n") {
		t.Errorf("table lacks the items column:\n%s", table.String())
	}
	if !regexp.MustCompile(`(?m)^code-typescript .* 0 +-$`).MatchString(table.String()) {
		t.Errorf("table does not show a dash for the mode without items:\n%s", table.String())
	}
}

func TestWriteTableLeavesTheItemsColumnOutWithoutItemTasks(t *testing.T) {
	modes := summarize([]Run{usedRun(ModePlain, 10, 1)}, []Mode{ModePlain})
	var table bytes.Buffer

	(&Report{Models: []ModelReport{{Model: "m", Modes: modes}}}).WriteTable(&table)

	if strings.Contains(table.String(), "items") {
		t.Errorf("table has an items column although no task has items:\n%s", table.String())
	}
}

func TestRunScoreItemsCapsTheNameListsButNotTheCounts(t *testing.T) {
	var missing []string
	for i := 0; i < 25; i++ {
		missing = append(missing, fmt.Sprintf("k%02d", i))
	}
	var run Run

	run.scoreItems(ItemScore{Expected: 25, Missing: missing})

	if len(run.ItemsMissing) != 20 || run.ItemsMissing[0] != "k00" || run.ItemsMissing[19] != "k19" || *run.ItemsMissingCount != 25 {
		t.Errorf("missing = %v with count %v, want the first 20 names and a count of 25", run.ItemsMissing, *run.ItemsMissingCount)
	}
	if run.ItemsWrong == nil || run.ItemsExtra == nil || len(run.ItemsWrong)+len(run.ItemsExtra) != 0 || *run.ItemsRight != 0 {
		t.Errorf("wrong = %#v, extra = %#v, want empty lists and not null", run.ItemsWrong, run.ItemsExtra)
	}
}
