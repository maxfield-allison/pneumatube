package upstream_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// healthClock is a time source for the health record that a test moves by hand.
type healthClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *healthClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *healthClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// recording returns a health record on a clock the test moves, and the option that hands it to a
// client under the name "fake".
func recording() (*health.Record, *healthClock, func(*upstream.Options)) {
	clock := &healthClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	record := health.New(health.Options{DegradedWindow: time.Minute, Now: clock.Now})
	return record, clock, func(o *upstream.Options) { o.Health = record }
}

func fakeHealth(t *testing.T, record *health.Record) health.Upstream {
	t.Helper()
	u, ok := record.Upstream("fake")
	if !ok {
		t.Fatal("the upstream is not in the health record")
	}
	return u
}

func TestConnectRegistersTheUpstreamAsOkAndAListingRecordsItsToolCount(t *testing.T) {
	record, _, withRecord := recording()
	g := startGated(t, withRecord)
	registered := fakeHealth(t, record)

	if _, _, err := g.client.ListTools(context.Background()); err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	if registered.State != health.StateOK || registered.Catalogue.LastRefresh != nil {
		t.Errorf("after connecting: %+v, want ok and no refresh yet", registered)
	}
	listed := fakeHealth(t, record)
	if lr := listed.Catalogue.LastRefresh; lr == nil || lr.Result != health.RefreshOK || listed.Catalogue.Tools != 20 {
		t.Errorf("after listing: %+v, want a good refresh of 20 tools", listed)
	}
}

func TestAnUpstreamThatGoesDownIsUnreachableAndComesBackDegradedThenOk(t *testing.T) {
	record, clock, withRecord := recording()
	g := startGated(t, withRecord)
	echoOK(t, g.client)
	g.gateway.Stop()

	_, downErr := call(t, g.client, "echo", `{"text":"ping"}`)
	down := fakeHealth(t, record)
	if err := g.gateway.Start(); err != nil {
		t.Fatal(err)
	}
	echoOK(t, g.client)
	back := fakeHealth(t, record)
	clock.advance(2 * time.Minute)
	later := fakeHealth(t, record)

	if downErr == nil || down.State != health.StateUnreachable {
		t.Errorf("while down: err = %v, state = %s, want a failed call and unreachable", downErr, down.State)
	}
	if back.State != health.StateDegraded {
		t.Errorf("right after the upstream returned: state = %s, want degraded for the window", back.State)
	}
	if later.State != health.StateOK || later.LastSuccess == nil {
		t.Errorf("after the window: %+v, want ok with a last success", later)
	}
}

func TestARefusedCredentialShowsAsCredentialRefusedUntilItIsRenewed(t *testing.T) {
	record, _, withRecord := recording()
	g := startGated(t, withRecord)
	echoOK(t, g.client)
	g.token.set(oldToken, nil)
	g.gate.Require(newToken)

	_, err := call(t, g.client, "echo", `{"text":"ping"}`)
	refused := fakeHealth(t, record)
	g.token.set(newToken, nil)
	echoOK(t, g.client)
	renewed := fakeHealth(t, record)

	if err == nil || refused.State != health.StateCredentialRefused || refused.CredentialRefusals != 1 {
		t.Errorf("after the refusal: err = %v, state = %s, refusals = %d, want credential_refused and one refusal", err, refused.State, refused.CredentialRefusals)
	}
	if renewed.State != health.StateOK || renewed.CredentialRefusals != 1 {
		t.Errorf("after the token was renewed: state = %s, refusals = %d, want ok and the count kept", renewed.State, renewed.CredentialRefusals)
	}
}

func TestAFailedListingKeepsTheLastToolCountAndMarksTheCatalogueStale(t *testing.T) {
	record, _, withRecord := recording()
	g := startGated(t, withRecord)
	if _, _, err := g.client.ListTools(context.Background()); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	g.gateway.Stop()

	_, _, err := g.client.ListTools(context.Background())

	got := fakeHealth(t, record)
	if err == nil || !got.Catalogue.Stale || got.Catalogue.Tools != 20 || got.State != health.StateUnreachable {
		t.Errorf("err = %v, upstream = %+v, want a stale catalogue of the 20 tools it had, and unreachable", err, got)
	}
	if lr := got.Catalogue.LastRefresh; lr == nil || lr.Result != health.RefreshFailed || lr.Failure != "unavailable" {
		t.Errorf("last refresh = %+v, want a failure of kind unavailable", lr)
	}
}

func TestAListingRefusedForItsCredentialIsReportedAsARefusal(t *testing.T) {
	record, _, withRecord := recording()
	g := startGated(t, withRecord)
	g.token.set(oldToken, nil)
	g.gate.Require(newToken)

	_, _, err := g.client.ListTools(context.Background())

	if got := fakeHealth(t, record); err == nil || got.State != health.StateCredentialRefused {
		t.Errorf("err = %v, state = %s, want credential_refused", err, got.State)
	}
}

func TestAReplacedSessionIsCounted(t *testing.T) {
	record, _, withRecord := recording()
	g := startGated(t, withRecord)
	echoOK(t, g.client)
	g.gateway.ForgetSessions()

	echoOK(t, g.client)

	if got := fakeHealth(t, record); got.SessionReplaced != 1 || got.State != health.StateOK {
		t.Errorf("upstream = %+v, want one replaced session and ok: the replacement was not a failure", got)
	}
}

func TestARepeatedReadIsCountedAndLeavesTheUpstreamDegradedForTheWindow(t *testing.T) {
	record, _, withRecord := recording()
	c, _ := droppingClient(t, 1, func(o *upstream.Options) { withRecord(o); o.ReadRetries = 1 })

	res, err := markedCall(context.Background(), c, "echo", `{"text":"ping"}`)

	got := fakeHealth(t, record)
	if err != nil || res.Attempts != 2 {
		t.Fatalf("echo = %v with %d attempts, want the repeat to answer", err, res.Attempts)
	}
	if got.ReadRetries != 1 || got.State != health.StateDegraded || got.LastSuccess == nil {
		t.Errorf("upstream = %+v, want one retry, a success, and degraded for the failed first attempt", got)
	}
}

func TestAToolsOwnErrorAndAnUnknownToolDoNotMarkTheUpstreamDown(t *testing.T) {
	record, _, withRecord := recording()
	c := connect(t, nil, withRecord)

	_, toolErr := call(t, c, "always_fails", `{}`)
	_, unknownErr := call(t, c, "no_such_tool", `{}`)

	got := fakeHealth(t, record)
	if toolErr == nil || unknownErr == nil || got.State != health.StateOK || got.LastSuccess != nil {
		t.Errorf("errors = %v and %v, upstream = %+v, want ok and no success recorded", toolErr, unknownErr, got)
	}
}

func TestACallThatTheCallerCancelsSaysNothingAboutTheUpstream(t *testing.T) {
	record, _, withRecord := recording()
	c := connect(t, nil, withRecord)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := c.CallTool(ctx, "echo", []byte(`{"text":"x"}`))

	if got := fakeHealth(t, record); err == nil || got.State != health.StateOK {
		t.Errorf("err = %v, state = %s, want a failed call and ok", err, got.State)
	}
}
