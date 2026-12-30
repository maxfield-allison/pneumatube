package main

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

func testSuites(t *testing.T, pads ...int) []suite {
	t.Helper()
	suites, err := loadSuites("../../"+singleTaskFile, "../../"+chainTaskFile, "count-open", pads)
	if err != nil {
		t.Fatal(err)
	}
	return suites
}

func TestSuitesAskTheSingleLookupAtOneSizeOnly(t *testing.T) {
	suites := testSuites(t, 0, 4000)

	cells, planned := plan(&clientbench.File{}, options{models: []string{"a", "b"}, arms: twoArms(), repeat: 3}, suites)

	if planned != 108 || len(cells) != 108 {
		t.Errorf("planned %d, to run %d, want 108", planned, len(cells))
	}
}

func TestPlanRunsOnlyCellsThatHaveNoMeasurement(t *testing.T) {
	suites := testSuites(t, 0)
	opts := options{models: []string{"a"}, arms: twoArms(), repeat: 1}
	f := &clientbench.File{}
	all, _ := plan(f, opts, suites)
	f.Put(clientbench.Run{Cell: all[0], Outcome: clientbench.OutcomeAnswered})
	f.Put(clientbench.Run{Cell: all[1], Outcome: clientbench.OutcomeSetupError})

	cells, _ := plan(f, opts, suites)

	if !slices.Equal(cells, all[1:]) {
		t.Errorf("got %v", cells)
	}
}

func twoArms() []string { return []string{clientbench.ArmDirect, clientbench.ArmPneumatube} }

func TestPlanGivesEveryArmEveryPlaceInTheOrder(t *testing.T) {
	suites := testSuites(t, 0)
	arms := []string{clientbench.ArmDirect, clientbench.ArmDirectSearch, clientbench.ArmPneumatube}

	cells, planned := plan(&clientbench.File{}, options{models: []string{"a"}, arms: arms, repeat: 3, only: []string{"chain-6"}}, suites)

	first := []string{cells[0].Arm, cells[3].Arm, cells[6].Arm}
	slices.Sort(first)
	if planned != 9 || !slices.Equal(first, arms) {
		t.Errorf("planned %d, first arms %v", planned, first)
	}
}

func TestPlanLeavesOutASkippedModelAndArm(t *testing.T) {
	opts := options{models: []string{"a", "b"}, arms: twoArms(), repeat: 1, skip: []string{"b:pneumatube"}}

	_, planned := plan(&clientbench.File{}, opts, testSuites(t, 0))

	if planned != 15 {
		t.Errorf("planned %d, want 15", planned)
	}
}

func TestMarkerHasNoDigitAndDiffersEachTime(t *testing.T) {
	a, errA := marker()
	b, errB := marker()

	if errA != nil || errB != nil || a == b || len(a) != 12 || strings.ContainsAny(a+b, "0123456789") {
		t.Errorf("got %q and %q (%v, %v)", a, b, errA, errB)
	}
}

func TestPlanMeasuresEveryArmAtEveryCatalogueSize(t *testing.T) {
	opts := options{models: []string{"a"}, arms: twoArms(), repeat: 1, only: []string{"chain-3"}, extraTools: []int{0, 340}}

	cells, planned := plan(&clientbench.File{}, opts, testSuites(t, 0))

	seen := map[clientbench.Cell]bool{}
	for _, c := range cells {
		seen[c] = true
	}
	if planned != 4 || len(seen) != 4 || cells[0].ExtraTools != 0 || cells[2].ExtraTools != 340 {
		t.Errorf("planned %d: %v", planned, cells)
	}
}

func TestSelectedKeepsTheNamedTasksAndDropsAnEmptySize(t *testing.T) {
	suites := testSuites(t, 0, 4000)

	kept := selected(suites, []string{"count-open"})

	if len(kept) != 1 || kept[0].pad != 0 || len(kept[0].tasks) != 1 || kept[0].tasks[0].ID != "count-open" {
		t.Errorf("got %+v", kept)
	}
}

func TestReasoningEffortReachesBenchOnlyWhenSet(t *testing.T) {
	without := benchArgs(options{}, "c", "t", "r")
	with := benchArgs(options{effort: "none"}, "c", "t", "r")

	if slices.Contains(without, "--reasoning-effort") || !slices.Equal(with[len(with)-2:], []string{"--reasoning-effort", "none"}) {
		t.Errorf("without %v, with %v", without, with)
	}
}

func TestReasoningEffortIsForTheLocalClientAndFromTheList(t *testing.T) {
	base := []string{"--models", "m", "--out", "o", "--pneumatube", "p", "--endpoint", "http://127.0.0.1:1/v1"}
	for _, args := range [][]string{{"--client", "claude", "--reasoning-effort", "none"}, {"--client", "local", "--reasoning-effort", "max"}} {
		_, err := parseOptions(append(args, base...), io.Discard)

		if err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestCodexIsOnlyPrinted(t *testing.T) {
	suites := testSuites(t, 0)
	var out strings.Builder

	err := printCodex(options{models: []string{"m"}, out: t.TempDir()}, suites, &out)

	if err != nil || strings.Count(out.String(), "\n") != 10 || !strings.HasPrefix(out.String(), `["codex","exec","--json"`) {
		t.Errorf("err=%v out=%s", err, out.String())
	}
}
