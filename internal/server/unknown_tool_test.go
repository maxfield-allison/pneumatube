package server_test

import (
	"strings"
	"testing"
	"time"
)

// A call to a removed tool fails and triggers a catalogue refresh. The error reports the refresh.

const refreshedMarker = "the catalogue was refreshed because the upstream did not know this tool"

func TestACallToAToolTheUpstreamRemovedRefreshesTheCatalogueAndSaysSoInItsError(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, unknownRefresh: time.Hour, observer: observer})
	session := h.connect(t, "")
	before := searchNames(t, session, "echo")

	h.fake.RemoveTool("echo")
	got := execute(t, session, `return await echo({text: "x"});`)
	after := searchNames(t, session, "echo")

	failureMessage(t, got)
	if !strings.Contains(got.Error.Message, refreshedMarker) {
		t.Errorf("message = %q, want it to say the catalogue was refreshed", got.Error.Message)
	}
	if got.Error.Retry != "no" || got.Error.Kind != "rejected" || got.Error.Function != "echo" || !strings.Contains(got.Error.Hint, "catalogue was refreshed") {
		t.Errorf("error = %+v, want retry no, kind rejected, function echo and a hint about the refresh", got.Error)
	}
	if got.Error.Status != nil {
		t.Errorf("status = %v, want none: the upstream is fine", got.Error.Status)
	}
	if !strings.Contains(before, "echo") || strings.Contains(after, "echo") {
		t.Errorf("search before = %q and after = %q, want echo listed before the refresh and gone after", before, after)
	}
	wantSample(t, scrape(t, observer), `pneumatube_unknown_tool_refresh_total{result="refreshed"}`, 1)
}

func TestASecondUnknownToolInsideTheIntervalFailsAsBeforeAndDoesNotListTheUpstreamAgain(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, unknownRefresh: time.Hour, observer: observer})
	session := h.connect(t, "")
	h.fake.RemoveTool("echo")
	execute(t, session, `return await echo({text: "x"});`)
	h.fake.RemoveTool("always_fails")

	got := execute(t, session, `return await always_fails({});`)
	names := searchNames(t, session, "always")

	failureMessage(t, got)
	if strings.Contains(got.Error.Message, refreshedMarker) || got.Error.Retry != "no" || got.Error.Kind != "rejected" {
		t.Errorf("error = %+v, want a plain rejection that does not claim a refresh", got.Error)
	}
	if !strings.Contains(names, "always_fails") {
		t.Errorf("search = %q, want the stale name still listed, because no second refresh ran", names)
	}
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_unknown_tool_refresh_total{result="refreshed"}`, 1)
	wantSample(t, body, `pneumatube_unknown_tool_refresh_total{result="limited"}`, 1)
}

func TestWithTheIntervalAtZeroAnUnknownToolFailsAsBeforeAndNothingIsRefreshed(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")
	h.fake.RemoveTool("echo")

	got := execute(t, session, `return await echo({text: "x"});`)
	names := searchNames(t, session, "echo")

	failureMessage(t, got)
	if strings.Contains(got.Error.Message, refreshedMarker) || !strings.Contains(names, "echo") {
		t.Errorf("message = %q, search = %q, want a plain rejection and the catalogue untouched", got.Error.Message, names)
	}
}

func TestAToolErrorOrARejectedArgumentDoesNotRefreshTheCatalogue(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{withDeno: true, unknownRefresh: time.Hour, observer: observer})
	session := h.connect(t, "")

	execute(t, session, `return await always_fails({});`)
	execute(t, session, `return await echo({text: 5});`)

	if body := scrape(t, observer); strings.Contains(body, `pneumatube_unknown_tool_refresh_total{`) {
		t.Errorf("metrics = %s, want no refresh counted for calls the upstream knew", body)
	}
}
