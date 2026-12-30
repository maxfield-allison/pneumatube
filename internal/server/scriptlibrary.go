package server

import (
	"slices"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

const (
	errTypeInvalidExecute = "invalid_execute"
	errTypeScriptHidden   = "script_unavailable"
	errTypeScriptArgs     = "invalid_script_arguments"
	errTypeScriptResult   = "invalid_script_result"
)

// scriptNotANameMessage answers a `script` value that no saved script could be named, which is
// most often code. It never repeats the value.
const scriptNotANameMessage = "`script` takes a saved script's name; put code in `code`, or use search to find a saved script"

// ScriptRevision identifies the loaded source used for a saved-script invocation.
type ScriptRevision struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

func (p *profile) hasLibrary() bool {
	return len(p.cfg.Scripts) > 0 && slices.Contains(p.srv.opts.Languages, catalogue.TypeScript)
}

func checkSavedResult(entry scriptlibrary.Entry, result *runner.Result) {
	if result.OK && (result.ResultTruncated || entry.ValidateResult(result.Value) != nil) {
		result.OK, result.Value = false, nil
		result.Error = &runner.ErrorInfo{
			Type: errTypeScriptResult, Message: "saved script result did not fit the limit or match the output schema",
		}
	}
	if result.Error != nil && result.Error.Line > 0 {
		// The binding occupies line 1 of the runner body. Repair only shows reviewed source.
		result.Error.Line--
	}
}
