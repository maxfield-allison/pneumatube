package server_test

import (
	"strings"
	"testing"
)

func TestAResultHoldingAMissingValueAsTextCarriesAWarningAndIsCountedInTheLog(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	r := execute(t, session, `const u = await get_user({id: 7}); return ["a=" + u.no_such_field, "b=" + u.no_such_field, "c=" + u.name];`)

	if !r.OK || len(r.Warnings) != 1 {
		t.Fatalf("reply = %+v, want an ok reply with one warning", r)
	}
	if want := `the result holds the text "undefined" in 2 places: a missing value was probably turned into text. Return null for a missing value.`; r.Warnings[0] != want {
		t.Errorf("warning = %q, want %q", r.Warnings[0], want)
	}
	if scripts := h.logs.linesWithMsg(t, "script"); len(scripts) != 1 || scripts[0]["result_placeholders"] != float64(2) {
		t.Errorf("script lines = %v, want one line counting 2 placeholders", scripts)
	}
}

func TestAResultWithNullsAndOrdinaryWordsCarriesNoWarning(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	r := execute(t, session, `const u = await get_user({id: 7}); return {missing: u.no_such_field ?? null, count: 0 / 1, note: "undefinedBehaviour and NaNo are words", name: u.name};`)

	if !r.OK || len(r.Warnings) != 0 {
		t.Fatalf("reply = %+v, want an ok reply with no warning", r)
	}
	if scripts := h.logs.linesWithMsg(t, "script"); len(scripts) != 1 || scripts[0]["result_placeholders"] != float64(0) {
		t.Errorf("script lines = %v, want one line counting 0 placeholders", scripts)
	}
}

func TestEachKindOfPlaceholderTextGetsItsOwnWarning(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	r := execute(t, session, `return {"key undefined": "total=" + (0 / 0), "o": "user is " + {}};`)

	if !r.OK || len(r.Warnings) != 3 {
		t.Fatalf("reply = %+v, want an ok reply with three warnings", r)
	}
	for i, text := range []string{`"undefined" in 1 place:`, `"NaN" in 1 place:`, `"[object Object]" in 1 place:`} {
		if !strings.Contains(r.Warnings[i], text) {
			t.Errorf("warning %d = %q, want it to name %s", i, r.Warnings[i], text)
		}
	}
}

func TestAPythonResultHoldingNoneAsTextCarriesAWarning(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	r := execute(t, session, "u = await get_user(id=7)\n['owner=' + str(u.get('no_such_field')), 'undefined is only a word here', u.get('no_such_field')]")

	if !r.OK || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], `"None" in 1 place:`) {
		t.Fatalf("reply = %+v, want an ok reply with one warning that names None once", r)
	}
}
