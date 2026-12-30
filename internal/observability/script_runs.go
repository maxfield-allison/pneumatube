package observability

import (
	"fmt"
	"io"
)

// ScriptSource describes how a script was requested.
type ScriptSource uint8

const (
	ScriptUnknown ScriptSource = iota
	ScriptSaved
	ScriptAdHoc
	ScriptTool
)

var scriptSources = [...]string{ScriptUnknown: "unknown", ScriptSaved: "saved", ScriptAdHoc: "ad_hoc", ScriptTool: "script_tool"}

// ScriptRunResult describes how a script attempt ended.
type ScriptRunResult uint8

const (
	ScriptRunError ScriptRunResult = iota
	ScriptRunOK
	ScriptRunOKWithCallError
	ScriptRunOKIncomplete
)

var scriptRunResults = [...]string{
	ScriptRunError:           "error",
	ScriptRunOK:              "ok",
	ScriptRunOKWithCallError: "ok_with_call_error",
	ScriptRunOKIncomplete:    "ok_incomplete",
}

// CountScriptRun records one completed script attempt. Only the fixed source and result
// categories are accepted. Unknown enum values fold into unknown and error, respectively.
func (o *Observer) CountScriptRun(source ScriptSource, result ScriptRunResult) {
	if source >= ScriptSource(len(scriptSources)) {
		source = ScriptUnknown
	}
	if result >= ScriptRunResult(len(scriptRunResults)) {
		result = ScriptRunError
	}
	o.usage.scriptRuns[source][result].Add(1)
}

func (u *usage) writeScriptRuns(w io.Writer) {
	const metric = "pneumatube_script_runs_total"
	writeFamily(w, metric, "counter", "Completed script attempts by source and result, including successful replies with a failed or interrupted upstream call or incomplete call coverage.")
	for i, source := range scriptSources {
		for j, result := range scriptRunResults {
			fmt.Fprintf(w, "%s{source=%q,result=%q} %d\n", metric, source, result, u.scriptRuns[i][j].Load())
		}
	}
}
