package health_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

// clock is a time source a test moves by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newRecord(c *clock, window time.Duration) *health.Record {
	return health.New(health.Options{DegradedWindow: window, Now: c.Now})
}

func stateOf(t *testing.T, r *health.Record, name string) health.State {
	t.Helper()
	u, ok := r.Upstream(name)
	if !ok {
		t.Fatalf("upstream %q is not in the record", name)
	}
	return u.State
}

func TestAnUpstreamStartsOkAndStaysOkWhileCallsSucceed(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)

	r.Register("fake")
	r.CallSucceeded("fake")

	u, _ := r.Upstream("fake")
	if u.State != health.StateOK || u.LastSuccess == nil || !u.LastSuccess.Equal(c.Now()) {
		t.Errorf("upstream = %+v, want ok with a last success at %s", u, c.Now())
	}
}

func TestAConnectionThatFailsLeavesTheUpstreamUnreachableUntilSomethingAnswers(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("fake")
	r.CallSucceeded("fake")

	c.advance(10 * time.Second)
	r.CallFailed("fake", guidance.KindUnavailable)
	c.advance(5 * time.Minute) // far past the degraded window: only an answer ends it
	got := stateOf(t, r, "fake")
	u, _ := r.Upstream("fake")
	c.advance(time.Second)
	r.CallSucceeded("fake")

	if got != health.StateUnreachable {
		t.Errorf("state after the failure = %s, want unreachable", got)
	}
	if u.ForSeconds != 300 {
		t.Errorf("for_seconds = %d, want 300 since the failure", u.ForSeconds)
	}
	if after := stateOf(t, r, "fake"); after != health.StateOK {
		t.Errorf("state right after the recovery = %s, want ok: the failure is older than the window", after)
	}
}

func TestARecoveredFailureKeepsTheUpstreamDegradedOnlyForTheWindowAndThenItIsOkAgain(t *testing.T) {
	c := newClock()
	r := newRecord(c, 30*time.Second)
	r.Register("fake")
	r.CallFailed("fake", guidance.KindUnavailable)
	c.advance(5 * time.Second)
	r.CallSucceeded("fake")
	failureAt := c.Now().Add(-5 * time.Second)

	c.advance(24 * time.Second) // 29 seconds after the failure
	within := stateOf(t, r, "fake")
	c.advance(10 * time.Second) // 39 seconds after it, and nobody has asked since the window ended
	u, _ := r.Upstream("fake")

	if within != health.StateDegraded {
		t.Errorf("state inside the window = %s, want degraded", within)
	}
	if u.State != health.StateOK {
		t.Errorf("state after the window = %s, want ok", u.State)
	}
	if want := failureAt.Add(30 * time.Second); !u.Since.Equal(want) {
		t.Errorf("since = %s, want %s, the moment the window ended and not the moment of the read", u.Since, want)
	}
}

func TestATimeoutDegradesTheUpstreamWithoutMakingItUnreachable(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("fake")

	r.CallFailed("fake", guidance.KindTimeout)

	if got := stateOf(t, r, "fake"); got != health.StateDegraded {
		t.Errorf("state = %s, want degraded", got)
	}
}

func TestARefusedCredentialIsTheStateUntilTheUpstreamAnswersAgain(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("fake")
	r.CallSucceeded("fake")

	r.CallFailed("fake", guidance.KindUnauthorized)
	refused, _ := r.Upstream("fake")
	c.advance(time.Hour)
	stillRefused := stateOf(t, r, "fake")
	r.CallSucceeded("fake")

	if refused.State != health.StateCredentialRefused || refused.CredentialRefusals != 1 {
		t.Errorf("after the refusal: state = %s, refusals = %d, want credential_refused and 1", refused.State, refused.CredentialRefusals)
	}
	if stillRefused != health.StateCredentialRefused {
		t.Errorf("an hour later the state = %s, want credential_refused until an answer", stillRefused)
	}
	if got := stateOf(t, r, "fake"); got != health.StateOK {
		t.Errorf("state after a success = %s, want ok", got)
	}
}

func TestAnAnswerThatIsNotAResultStillShowsTheUpstreamIsThere(t *testing.T) {
	for _, kind := range []guidance.Kind{guidance.KindToolError, guidance.KindRejected, guidance.KindTooLarge} {
		t.Run(string(kind), func(t *testing.T) {
			r := newRecord(newClock(), time.Minute)
			r.CallFailed("fake", guidance.KindUnavailable)

			r.CallFailed("fake", kind)

			u, _ := r.Upstream("fake")
			if u.State == health.StateUnreachable || u.LastSuccess != nil {
				t.Errorf("upstream = %+v, want it no longer unreachable and still without a success", u)
			}
		})
	}
}

func TestACallTheUpstreamNeverSawChangesNothing(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.Register("fake")

	r.CallFailed("fake", guidance.KindRefused)

	if got := stateOf(t, r, "fake"); got != health.StateOK {
		t.Errorf("state = %s, want ok", got)
	}
}

func TestAFailedRefreshDegradesAnUpstreamThatAnswersAndAGoodOneRestoresIt(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("fake")
	r.CatalogueRefreshed("fake", 7)
	c.advance(20 * time.Second)

	r.CallSucceeded("fake")
	r.CatalogueFailed("fake", guidance.KindRejected)
	failed, _ := r.Upstream("fake")
	c.advance(time.Hour)
	stillFailed := stateOf(t, r, "fake")
	r.CatalogueRefreshed("fake", 8)
	restored, _ := r.Upstream("fake")

	if failed.State != health.StateDegraded || !failed.Catalogue.Stale || failed.Catalogue.Tools != 7 {
		t.Errorf("after the failed refresh: %+v, want degraded with a stale catalogue of the 7 tools it still has", failed)
	}
	if lr := failed.Catalogue.LastRefresh; lr == nil || lr.Result != health.RefreshFailed || lr.Failure != "rejected" {
		t.Errorf("last refresh = %+v, want a failure of kind rejected", lr)
	}
	if stillFailed != health.StateDegraded {
		t.Errorf("an hour later the state = %s, want degraded until a refresh works", stillFailed)
	}
	if restored.State != health.StateOK || restored.Catalogue.Stale || restored.Catalogue.Tools != 8 {
		t.Errorf("after a good refresh: %+v, want ok with 8 tools", restored)
	}
}

func TestARefreshThatCannotReachTheUpstreamMakesItUnreachable(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.Register("fake")

	r.CatalogueFailed("fake", guidance.KindUnavailable)

	if got := stateOf(t, r, "fake"); got != health.StateUnreachable {
		t.Errorf("state = %s, want unreachable", got)
	}
}

func TestARefreshFailureOfNoKnownKindLeavesReachabilityAlone(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.Register("fake")

	r.CatalogueFailed("fake", "")

	u, _ := r.Upstream("fake")
	if u.State != health.StateDegraded || u.Catalogue.LastRefresh == nil || u.Catalogue.LastRefresh.Failure != health.FailureOther {
		t.Errorf("upstream = %+v, want degraded with a failure of kind %q", u, health.FailureOther)
	}
}

func TestCatalogueAgeCountsFromTheLastGoodRefreshNotTheLastAttempt(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.CatalogueRefreshed("fake", 3)
	c.advance(90 * time.Second)

	r.CatalogueFailed("fake", guidance.KindTimeout)

	u, _ := r.Upstream("fake")
	if u.Catalogue.AgeSeconds == nil || *u.Catalogue.AgeSeconds != 90 {
		t.Errorf("age = %v, want 90 seconds since the last good refresh", u.Catalogue.AgeSeconds)
	}
}

func TestTheCountersRiseWithTheirEvents(t *testing.T) {
	r := newRecord(newClock(), time.Minute)

	r.SessionReplaced("fake")
	r.SessionReplaced("fake")
	r.ReadRetried("fake")
	r.CallFailed("fake", guidance.KindUnauthorized)
	r.CatalogueFailed("fake", guidance.KindUnauthorized)

	u, _ := r.Upstream("fake")
	if u.SessionReplaced != 2 || u.ReadRetries != 1 || u.CredentialRefusals != 2 {
		t.Errorf("counters = %d replaced, %d retries, %d refusals, want 2, 1 and 2", u.SessionReplaced, u.ReadRetries, u.CredentialRefusals)
	}
}

func TestWorstPicksTheUpstreamInTheWorstStateAmongTheNamedOnes(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.Register("a")
	r.CallFailed("b", guidance.KindTimeout)
	r.CallFailed("c", guidance.KindUnavailable)

	all, _ := r.Worst(nil)
	some, _ := r.Worst([]string{"a", "b"})
	_, none := r.Worst([]string{"missing"})

	if all.Name != "c" || some.Name != "b" || none {
		t.Errorf("worst of all = %q, of a and b = %q, of a missing name found = %v, want c, b and false", all.Name, some.Name, none)
	}
}

func TestANilRecordAcceptsEveryReportAndAnswersWithNothing(t *testing.T) {
	var r *health.Record

	r.Register("fake")
	r.CallSucceeded("fake")
	r.CallFailed("fake", guidance.KindUnavailable)
	r.CatalogueRefreshed("fake", 1)
	r.CatalogueFailed("fake", guidance.KindTimeout)
	r.SessionReplaced("fake")
	r.ReadRetried("fake")

	if len(r.Snapshot()) != 0 {
		t.Errorf("a nil record holds %d upstreams, want none", len(r.Snapshot()))
	}
	if _, ok := r.Upstream("fake"); ok {
		t.Error("a nil record knows an upstream")
	}
}

func TestTheRecordHoldsUpUnderConcurrentReports(t *testing.T) {
	r := health.New(health.Options{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				switch i % 4 {
				case 0:
					r.CallSucceeded("fake")
				case 1:
					r.CallFailed("fake", guidance.KindUnavailable)
				case 2:
					r.CatalogueFailed("fake", guidance.KindTimeout)
				default:
					_ = r.Snapshot()
				}
			}
		}()
	}
	wg.Wait()

	if _, ok := r.Upstream("fake"); !ok {
		t.Error("the upstream is missing after the reports")
	}
}

func TestSnapshotJSONCarriesNoMoreThanTheDocumentedFields(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.CatalogueRefreshed("fake", 2)
	r.CallSucceeded("fake")

	whole, err := json.Marshal(health.Assemble(r.Snapshot(), health.Server{Slots: health.Slots{Limit: 4}}))

	if err != nil {
		t.Fatal(err)
	}
	want := `{"ready":true,"upstreams":[{"name":"fake","state":"ok","since":"2026-01-02T03:04:05Z","for_seconds":0,` +
		`"last_success":"2026-01-02T03:04:05Z","catalogue":{"tools":2,"stale":false,"age_seconds":0,` +
		`"last_refresh":{"at":"2026-01-02T03:04:05Z","result":"ok"}},"credential_refusals":0,"session_replacements":0,` +
		`"read_retries":0}],"server":{"draining":false,"slots":{"in_use":0,"limit":4,"waiting":0},"profiles":null}}`
	if string(whole) != want {
		t.Errorf("snapshot JSON =\n%s\nwant\n%s", whole, want)
	}
}

func TestAssembleIsReadyOnlyWhenAnUpstreamIsUsableAndTheServerIsNotDraining(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("ok")
	r.CallFailed("degraded", guidance.KindTimeout)
	r.CallFailed("down", guidance.KindUnavailable)
	r.CallFailed("refused", guidance.KindUnauthorized)
	snap := r.Snapshot()
	byName := func(names ...string) []health.Upstream {
		var out []health.Upstream
		for _, u := range snap {
			for _, n := range names {
				if u.Name == n {
					out = append(out, u)
				}
			}
		}
		return out
	}
	tests := []struct {
		name      string
		upstreams []health.Upstream
		draining  bool
		ready     bool
		reason    string
	}{
		{"one ok upstream", byName("ok"), false, true, ""},
		{"one degraded upstream", byName("degraded"), false, true, ""},
		{"the usable one among broken ones", byName("down", "refused", "degraded"), false, true, ""},
		{"only unreachable and refused upstreams", byName("down", "refused"), false, false, health.ReasonNoUpstream},
		{"a usable upstream while draining", byName("ok"), true, false, health.ReasonDraining},
		{"no upstream at all", nil, false, false, health.ReasonNoUpstreams},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := health.Assemble(tt.upstreams, health.Server{Draining: tt.draining})

			if got.Ready != tt.ready || got.Reason != tt.reason {
				t.Errorf("ready = %v, reason = %q, want %v and %q", got.Ready, got.Reason, tt.ready, tt.reason)
			}
		})
	}
}

func TestOnlyKeepsTheUpstreamsAndTheSlotsOfOneProfile(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.Register("a")
	r.Register("b")
	snap := health.Assemble(r.Snapshot(), health.Server{Profiles: []health.Profile{{Name: "one"}, {Name: "two"}}})

	got := snap.Only("two", []string{"b"})

	if len(got.Upstreams) != 1 || got.Upstreams[0].Name != "b" || len(got.Server.Profiles) != 1 || got.Server.Profiles[0].Name != "two" {
		t.Errorf("snapshot = %+v, want upstream b and profile two alone", got)
	}
	if all := snap.Only("one", nil); len(all.Upstreams) != 2 {
		t.Errorf("a nil name list kept %d upstreams, want both", len(all.Upstreams))
	}
	if !strings.Contains(health.ReasonNoUpstream, "usable") {
		t.Error("the reason constants changed their wording")
	}
}
