package health_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

// serve mounts the endpoints over a snapshot the test can change.
func serve(t *testing.T, source func() health.Snapshot) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	health.Register(mux, source)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, url string) (int, string, http.Header) {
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
	return resp.StatusCode, strings.TrimSpace(string(body)), resp.Header
}

func TestHealthzAnswersOkWhateverTheUpstreamsAreDoing(t *testing.T) {
	srv := serve(t, func() health.Snapshot { return health.Assemble(nil, health.Server{Draining: true}) })

	code, body, header := get(t, srv.URL+"/healthz")

	if code != http.StatusOK || body != `{"alive":true}` || header.Get("Cache-Control") != "no-store" {
		t.Errorf("healthz = %d %s (%s), want 200 and alive, uncached, while draining and with no upstream", code, body, header.Get("Cache-Control"))
	}
}

func TestReadyzFollowsTheUpstreamsAndTheShutdown(t *testing.T) {
	c := newClock()
	r := newRecord(c, time.Minute)
	r.Register("fake")
	draining := false
	srv := serve(t, func() health.Snapshot { return health.Assemble(r.Snapshot(), health.Server{Draining: draining}) })
	readyz := srv.URL + "/readyz"

	okCode, okBody, _ := get(t, readyz)
	r.CallFailed("fake", guidance.KindTimeout)
	degradedCode, _, _ := get(t, readyz)
	r.CallFailed("fake", guidance.KindUnavailable)
	downCode, downBody, _ := get(t, readyz)
	r.CallSucceeded("fake")
	draining = true
	drainCode, drainBody, _ := get(t, readyz)

	if okCode != http.StatusOK || okBody != `{"ready":true}` {
		t.Errorf("ready: %d %s, want 200 and ready", okCode, okBody)
	}
	if degradedCode != http.StatusOK {
		t.Errorf("degraded: %d, want 200, since a degraded upstream still answers", degradedCode)
	}
	if downCode != http.StatusServiceUnavailable || downBody != `{"ready":false,"reason":"no upstream is usable"}` {
		t.Errorf("every upstream unreachable: %d %s, want 503 and its reason", downCode, downBody)
	}
	if drainCode != http.StatusServiceUnavailable || drainBody != `{"ready":false,"reason":"the server is shutting down"}` {
		t.Errorf("draining: %d %s, want 503 and its reason", drainCode, drainBody)
	}
}

func TestStatusServesTheWholeSnapshotEvenWhenTheServerIsNotReady(t *testing.T) {
	r := newRecord(newClock(), time.Minute)
	r.CallFailed("fake", guidance.KindUnauthorized)
	srv := serve(t, func() health.Snapshot {
		return health.Assemble(r.Snapshot(), health.Server{Slots: health.Slots{InUse: 2, Limit: 4, Waiting: 1}})
	})

	code, body, _ := get(t, srv.URL+"/status")

	var got health.Snapshot
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("status is not a snapshot: %v\n%s", err, body)
	}
	if code != http.StatusOK || got.Ready || got.Reason != health.ReasonNoUpstream {
		t.Errorf("status = %d, ready = %v, reason = %q, want 200 that reports not ready", code, got.Ready, got.Reason)
	}
	if len(got.Upstreams) != 1 || got.Upstreams[0].State != health.StateCredentialRefused || got.Server.Slots != (health.Slots{InUse: 2, Limit: 4, Waiting: 1}) {
		t.Errorf("snapshot = %+v, want the refused upstream and the slots", got)
	}
}

func TestTheEndpointsAnswerOnlyGet(t *testing.T) {
	srv := serve(t, func() health.Snapshot { return health.Snapshot{} })
	for _, path := range []string{"/healthz", "/readyz", "/status"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", path, resp.StatusCode)
		}
	}
}
