package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/policy"
)

// statusRig is a one-slot server with a health record, holding scripts until the test lets them go.
func statusRig(t *testing.T, maxQueued int, tweak func(*Options)) (*queueRig, *health.Record) {
	t.Helper()
	record := health.New(health.Options{})
	record.CatalogueRefreshed("fake", 3)
	rig := newQueueRig(t, longWait, maxQueued, func(o *Options) {
		o.Health = record
		if tweak != nil {
			tweak(o)
		}
	})
	return rig, record
}

func TestSnapshotCountsTheSlotsInUseAndTheScriptsWaitingForOne(t *testing.T) {
	rig, _ := statusRig(t, 4, nil)
	idle := rig.srv.Snapshot().Server
	holder := rig.hold(t, "holder")
	waiting := rig.run(context.Background(), "waiting")
	rig.waitQueued(t, 1)

	busy := rig.srv.Snapshot().Server

	if idle.Slots != (health.Slots{InUse: 0, Limit: 1, Waiting: 0}) {
		t.Errorf("idle slots = %+v, want none in use of 1", idle.Slots)
	}
	if busy.Slots != (health.Slots{InUse: 1, Limit: 1, Waiting: 1}) {
		t.Errorf("busy slots = %+v, want 1 of 1 in use and 1 waiting", busy.Slots)
	}
	if len(busy.Profiles) != 1 || busy.Profiles[0].Name != "default" || busy.Profiles[0].Slots != busy.Slots || busy.Profiles[0].QueueLimit != 4 {
		t.Errorf("profiles = %+v, want the default profile with the pool's numbers and a queue limit of 4", busy.Profiles)
	}
	rig.exec.proceed <- struct{}{}
	rig.exec.proceed <- struct{}{}
	replyWithin(t, holder)
	replyWithin(t, waiting)
}

func TestSnapshotSaysDrainingOnceTheServerStopsStartingScripts(t *testing.T) {
	rig, _ := statusRig(t, 4, nil)
	before := rig.srv.Snapshot()

	rig.srv.stopStartingScripts()

	after := rig.srv.Snapshot()
	if before.Server.Draining || !before.Ready {
		t.Errorf("before: draining = %v, ready = %v, want serving and ready", before.Server.Draining, before.Ready)
	}
	if !after.Server.Draining || after.Ready || after.Reason != health.ReasonDraining {
		t.Errorf("after: draining = %v, ready = %v, reason = %q, want draining and not ready", after.Server.Draining, after.Ready, after.Reason)
	}
}

func TestSnapshotShowsEachProfilesCapAndQueueAndAProfileSeesOnlyItsOwn(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rig, record := statusRig(t, 4, func(o *Options) {
		o.MaxConcurrent = 3
		o.Profiles = []Profile{{
			Name: "small", DefaultLanguage: catalogue.TypeScript, Filter: filter, MaxConcurrent: 1,
			Upstreams: []string{"fake"},
		}}
	})
	record.Register("other")

	all := rig.srv.Snapshot()
	small := rig.srv.byName["small"].snapshot()

	if len(all.Server.Profiles) != 2 || all.Server.Profiles[1] != (health.Profile{Name: "small", Slots: health.Slots{Limit: 1}}) {
		t.Errorf("profiles = %+v, want the second to be small with a limit of 1 and no queue", all.Server.Profiles)
	}
	if all.Server.Slots.Limit != 3 || len(all.Upstreams) != 2 {
		t.Errorf("pool limit = %d, upstreams = %d, want 3 and both upstreams", all.Server.Slots.Limit, len(all.Upstreams))
	}
	if len(small.Upstreams) != 1 || small.Upstreams[0].Name != "fake" || len(small.Server.Profiles) != 1 || small.Server.Profiles[0].Name != "small" {
		t.Errorf("small's snapshot = %+v, want its own upstream and its own slots only", small)
	}
}

func TestSnapshotIsNotReadyWhileEveryUpstreamIsDown(t *testing.T) {
	rig, record := statusRig(t, 4, nil)
	record.CallFailed("fake", guidance.KindUnavailable)

	got := rig.srv.Snapshot()

	if got.Ready || got.Reason != health.ReasonNoUpstream {
		t.Errorf("ready = %v, reason = %q, want not ready because no upstream is usable", got.Ready, got.Reason)
	}
}

// get returns the status code and body of one GET.
func get(t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func TestReadyzFlipsToUnavailableWhenTheServerDrainsAndBackWhenAnUpstreamAnswers(t *testing.T) {
	rig, record := statusRig(t, 4, nil)
	mux := http.NewServeMux()
	health.Register(mux, rig.srv.Snapshot)
	front := httptest.NewServer(mux)
	t.Cleanup(front.Close)

	serving, _ := get(t, front.URL+"/readyz")
	record.CallFailed("fake", guidance.KindUnavailable)
	down, downBody := get(t, front.URL+"/readyz")
	record.CallSucceeded("fake")
	recovered, _ := get(t, front.URL+"/readyz")
	rig.srv.stopStartingScripts()
	draining, drainingBody := get(t, front.URL+"/readyz")

	if serving != http.StatusOK || recovered != http.StatusOK {
		t.Errorf("readyz while serving = %d and after the upstream answered = %d, want 200 both times", serving, recovered)
	}
	if down != http.StatusServiceUnavailable || !strings.Contains(downBody, "no upstream is usable") {
		t.Errorf("readyz with the only upstream down = %d %s, want 503 and its reason", down, downBody)
	}
	if draining != http.StatusServiceUnavailable || !strings.Contains(drainingBody, "shutting down") {
		t.Errorf("readyz while draining = %d %s, want 503 and its reason", draining, drainingBody)
	}
}
