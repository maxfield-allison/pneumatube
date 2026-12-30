package server_test

import "testing"

// The status block through the real tool: a script fails because the upstream went away, and the
// reply says so in a few fields.

func TestAnExecuteErrorFromADownUpstreamCarriesItsStatusAndASuccessAndAScriptErrorDoNot(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true})
	session := h.connect(t, "")
	ok := execute(t, session, `return await echo({text: "x"});`)
	scriptError := execute(t, session, `throw new Error("my own mistake");`)
	h.gateway.Stop()

	down := execute(t, session, `return await echo({text: "x"});`)

	if !ok.OK {
		t.Fatalf("a call to a live upstream failed: %+v", ok.Error)
	}
	failureMessage(t, scriptError)
	if scriptError.Error.Status != nil {
		t.Errorf("a script error carries status %v, want none", scriptError.Error.Status)
	}
	failureMessage(t, down)
	if down.Error.Kind != "unavailable" || down.Error.Status["upstream"] != "fake" || down.Error.Status["state"] != "unreachable" {
		t.Errorf("error = %+v, want kind unavailable and a status that names fake as unreachable", down.Error)
	}
}

func TestTheSettingsOffLeavesAnErrorFromADownUpstreamWithoutAStatus(t *testing.T) {
	h := start(t, setup{withDeno: true, gated: true, withoutStatus: true})
	session := h.connect(t, "")
	h.gateway.Stop()

	down := execute(t, session, `return await echo({text: "x"});`)

	failureMessage(t, down)
	if down.Error.Status != nil {
		t.Errorf("status = %v, want none", down.Error.Status)
	}
}
