package observability

import (
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
)

// maxSavedScriptSeries bounds the script label: a library larger than this counts the rest as
// "other", so a misconfigured library cannot grow the scrape without limit.
const maxSavedScriptSeries = 64

type savedScriptCounters = [len(scriptRunResults)]atomic.Uint64

// savedScripts counts saved-script runs by script name and result. Only registered names get a
// series; a name the library does not hold is counted as "other", so a model that invents a
// script name cannot add a series.
type savedScripts struct {
	mu     sync.RWMutex
	series map[string]*savedScriptCounters
}

func newSavedScripts() *savedScripts {
	return &savedScripts{series: map[string]*savedScriptCounters{fallbackLabel: {}}}
}

// RegisterSavedScripts gives each named saved script a series, zero included, so a rate has a
// start before the first run. Names that are not valid labels, and names past the limit, are
// left out and their runs count as "other". Calling it again with the same names changes nothing.
func (o *Observer) RegisterSavedScripts(names []string) {
	if o == nil {
		return
	}
	s := o.usage.saved
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		if _, known := s.series[name]; known || !validFunctionLabel(name) || len(s.series)-1 >= maxSavedScriptSeries {
			continue
		}
		s.series[name] = &savedScriptCounters{}
	}
}

// CountSavedScriptRun records one completed attempt to call a saved script.
func (o *Observer) CountSavedScriptRun(name string, result ScriptRunResult) {
	if o == nil {
		return
	}
	if result >= ScriptRunResult(len(scriptRunResults)) {
		result = ScriptRunError
	}
	s := o.usage.saved
	s.mu.RLock()
	counters, known := s.series[name]
	if !known {
		counters = s.series[fallbackLabel]
	}
	s.mu.RUnlock()
	counters[result].Add(1)
}

func (s *savedScripts) write(w io.Writer) {
	const metric = "pneumatube_saved_script_runs_total"
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.series))
	for name := range s.series {
		names = append(names, name)
	}
	slices.Sort(names)
	writeFamily(w, metric, "counter", "Attempts to call a saved script, by script and result. A name the library does not hold counts as script=\"other\".")
	for _, name := range names {
		for j, result := range scriptRunResults {
			fmt.Fprintf(w, "%s{script=%q,result=%q} %d\n", metric, name, result, s.series[name][j].Load())
		}
	}
}
