package observability

import (
	"fmt"
	"strings"
	"testing"
)

func TestRegisterSavedScriptsSkipsInvalidNamesAndStopsAtTheLimit(t *testing.T) {
	s := newSavedScripts()
	o := &Observer{usage: &usage{saved: s}}
	names := []string{"script_ok", "Not-A-Label", ""}
	for i := range maxSavedScriptSeries + 5 {
		names = append(names, fmt.Sprintf("script_%03d", i))
	}

	o.RegisterSavedScripts(names)
	o.CountSavedScriptRun("Not-A-Label", ScriptRunOK)
	var b strings.Builder
	s.write(&b)

	if got := len(s.series) - 1; got != maxSavedScriptSeries {
		t.Errorf("named series = %d, want the limit %d", got, maxSavedScriptSeries)
	}
	if strings.Contains(b.String(), "Not-A-Label") {
		t.Errorf("an invalid label got a series:\n%s", b.String())
	}
	if !strings.Contains(b.String(), `pneumatube_saved_script_runs_total{script="other",result="ok"} 1`) {
		t.Errorf("a run of an unregistered name was not counted as other:\n%s", b.String())
	}
}
