package clientbench

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
)

// row is one task, size and model: what the arms are compared on.
type row struct {
	model, task string
	chainPad    int
	extraTools  int
}

// spread is the median and the ends of one measure over the runs of an arm.
type spread struct {
	median, low, high float64
}

// overlaps reports whether the two ranges share a value.
func (s spread) overlaps(o spread) bool { return s.low <= o.high && o.low <= s.high }

func intValue(p *int) (float64, bool) {
	if p == nil {
		return 0, false
	}
	return float64(*p), true
}

func costValue(r Run) (float64, bool) {
	if r.CostUSD == nil {
		return 0, false
	}
	return *r.CostUSD, true
}

// measure summarizes a value over the runs. It is not reported unless every run has the value,
// so that a missing one never passes for a low one.
func measure(runs []Run, value func(Run) (float64, bool)) (spread, bool) {
	values := make([]float64, 0, len(runs))
	for _, r := range runs {
		v, ok := value(r)
		if !ok {
			return spread{}, false
		}
		values = append(values, v)
	}
	if len(values) == 0 {
		return spread{}, false
	}
	slices.Sort(values)
	middle := len(values) / 2
	median := values[middle]
	if len(values)%2 == 0 {
		median = (values[middle-1] + values[middle]) / 2
	}
	return spread{median: median, low: values[0], high: values[len(values)-1]}, true
}

// WriteTable writes two Markdown tables for the file, one line per model, record size and
// task: the cost per question, with each arm's range and whether Pneumatube's overlaps it, and
// the other medians.
func (f *File) WriteTable(w io.Writer) {
	grouped := map[row]map[string][]Run{}
	present := map[string]bool{}
	codeArms := map[string]bool{}
	for _, r := range f.Runs {
		key := row{model: r.Model, task: r.Task, chainPad: r.ChainPad, extraTools: r.ExtraTools}
		if grouped[key] == nil {
			grouped[key] = map[string][]Run{}
		}
		grouped[key][r.Arm] = append(grouped[key][r.Arm], r)
		present[r.Arm] = true
		_, code := r.BenchMode.Language()
		codeArms[r.Arm] = code || UsesPneumatube(r.Arm)
	}
	rows := make([]row, 0, len(grouped))
	for key := range grouped {
		rows = append(rows, key)
	}
	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(a.model, b.model), cmp.Compare(a.extraTools, b.extraTools), cmp.Compare(a.chainPad, b.chainPad),
			cmp.Compare(taskOrder(a.task), taskOrder(b.task)), cmp.Compare(a.task, b.task))
	})
	// The column of added tools appears only where a run had some.
	sized := slices.ContainsFunc(rows, func(r row) bool { return r.extraTools > 0 })
	arms := slices.DeleteFunc(Arms(), func(arm string) bool { return !present[arm] })
	var custom []string
	for label := range present {
		if !slices.Contains(arms, label) {
			custom = append(custom, label)
		}
	}
	slices.Sort(custom)
	arms = append(arms, custom...)
	fmt.Fprintf(w, "### %s (%s)\n\n", f.Client, f.ClientVersion)
	writeCosts(w, rows, grouped, arms, codeArms, sized)
	fmt.Fprintln(w)
	writeOthers(w, rows, grouped, arms, sized)
}

func writeHeader(w io.Writer, header []string) {
	fmt.Fprintf(w, "| %s |\n|%s\n", strings.Join(header, " | "), strings.Repeat(" --- |", len(header)))
}

// names are the first columns of a table.
func names(sized bool) []string {
	if sized {
		return []string{"model", "added tools", "pad", "task"}
	}
	return []string{"model", "pad", "task"}
}

// values are a row's entries in those columns.
func (r row) values(sized bool) []string {
	if sized {
		return []string{r.model, fmt.Sprint(r.extraTools), fmt.Sprint(r.chainPad), r.task}
	}
	return []string{r.model, fmt.Sprint(r.chainPad), r.task}
}

// writeCosts compares each arm that has Pneumatube with each that does not.
func writeCosts(w io.Writer, rows []row, grouped map[row]map[string][]Run, arms []string, codeArms map[string]bool, sized bool) {
	header := names(sized)
	var pairs [][2]string
	for _, arm := range arms {
		header = append(header, arm+" cost USD, median (range)")
	}
	for _, code := range arms {
		for _, direct := range arms {
			if codeArms[code] && !codeArms[direct] {
				pairs = append(pairs, [2]string{code, direct})
				header = append(header, code+" vs "+direct)
			}
		}
	}
	writeHeader(w, header)
	for _, key := range rows {
		cells := key.values(sized)
		for _, arm := range arms {
			s, ok := measure(grouped[key][arm], costValue)
			if !ok {
				cells = append(cells, "-")
				continue
			}
			cells = append(cells, fmt.Sprintf("%.4f (%.4f to %.4f)", s.median, s.low, s.high))
		}
		for _, pair := range pairs {
			cells = append(cells, compare(grouped[key][pair[0]], grouped[key][pair[1]]))
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
	}
}

func compare(code, direct []Run) string {
	c, haveCode := measure(code, costValue)
	d, haveDirect := measure(direct, costValue)
	if !haveCode || !haveDirect || d.median == 0 {
		return "-"
	}
	ranges := "ranges apart"
	if c.overlaps(d) {
		ranges = "ranges overlap"
	}
	return fmt.Sprintf("%+.0f%%, %s", (c.median-d.median)/d.median*100, ranges)
}

// writeOthers gives the other medians, the arms of a cell separated by slashes.
func writeOthers(w io.Writer, rows []row, grouped map[row]map[string][]Run, arms []string, sized bool) {
	measures := []struct {
		name, format string
		value        func(Run) (float64, bool)
	}{
		{"rounds", countFormat, func(r Run) (float64, bool) { return intValue(r.Rounds) }},
		{"input tok", countFormat, func(r Run) (float64, bool) { return intValue(r.InputTokens) }},
		{"cached tok", countFormat, func(r Run) (float64, bool) { return intValue(r.CachedTokens) }},
		{"output tok", countFormat, func(r Run) (float64, bool) { return intValue(r.OutputTokens) }},
		{"seconds", "%.1f", func(r Run) (float64, bool) { return r.DurationSeconds, true }},
	}
	order := strings.Join(arms, " / ")
	header := append(names(sized), "correct ("+order+")")
	for _, m := range measures {
		header = append(header, m.name)
	}
	writeHeader(w, header)
	for _, key := range rows {
		correct := make([]string, len(arms))
		for i, arm := range arms {
			correct[i] = passed(grouped[key][arm])
		}
		cells := append(key.values(sized), strings.Join(correct, " / "))
		for _, m := range measures {
			values := make([]string, len(arms))
			for i, arm := range arms {
				values[i] = "-"
				if s, ok := measure(grouped[key][arm], m.value); ok {
					values[i] = fmt.Sprintf(m.format, s.median)
				}
			}
			cells = append(cells, strings.Join(values, " / "))
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
	}
}

// countFormat prints a count or a number of tokens.
const countFormat = "%.0f"

// taskOrder puts the chains in order of length, after any other task.
func taskOrder(task string) int {
	return slices.Index([]string{"chain-3", "chain-6", "chain-10", "chain-wide"}, task)
}

func passed(runs []Run) string {
	if len(runs) == 0 {
		return "-"
	}
	var n int
	for _, r := range runs {
		if r.Passed {
			n++
		}
	}
	return fmt.Sprintf("%d of %d", n, len(runs))
}
