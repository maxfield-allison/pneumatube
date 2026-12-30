package server

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/maxfield-allison/pneumatube/internal/audit"
	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// placeholderWarnings turns the placeholder text found in a script's result into one fixed
// sentence per kind, with the total count. The sentences carry no text from the result. What
// counts as placeholder text, and why it matters, is in the audit package.
func placeholderWarnings(lang catalogue.Language, value json.RawMessage) (warnings []string, total int) {
	for _, found := range audit.Placeholders(runnerLanguage(lang), value) {
		total += found.Count
		places := "places"
		if found.Count == 1 {
			places = "place"
		}
		warnings = append(warnings, fmt.Sprintf(
			"the result holds the text %q in %d %s: a missing value was probably turned into text. Return null for a missing value.",
			found.Text, found.Count, places))
	}
	return warnings, total
}

// returnWord finds the keyword return anywhere in a script, comments and strings included.
var returnWord = regexp.MustCompile(`\breturn\b`)

// nullResultWarning warns about a possible write or a missing return when the result is null.
// noReturn excludes safety warnings for scripts whose source contains a return.
func (t *callTracker) nullResultWarning(lang catalogue.Language, code string, res runner.Result, visible *catalogue.Catalogue) (warning string, noReturn bool) {
	if lang == catalogue.Python || string(res.Value) != "null" {
		return "", false
	}
	hasReturn := returnWord.MatchString(code)
	if t.mayHaveAttemptedWrite(res, visible) {
		return "the script result is null and a call may have written. Check which changes took effect and do not repeat a write unless you confirm it is safe.", !hasReturn
	}
	if hasReturn {
		return "", false
	}
	for _, c := range res.Calls {
		if c.Outcome == runner.OutcomeOK {
			return "the script has no return, so its result is empty even though a call succeeded. Review the call outcomes, then end the script with return and the value you need before running it again.", true
		}
	}
	return "", false
}
