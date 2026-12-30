package fakemcp_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// get returns the status and body of one GET request with the given header value.
func get(t *testing.T, url, header, value string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(header, value)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }() // the body was read in full below
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestGateAdmitsOnlyTheValueItRequiresNow(t *testing.T) {
	gate := fakemcp.NewGate("X-Token", "first")
	srv := httptest.NewServer(gate.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "served") // the client's read error is not the test's concern
	})))
	t.Cleanup(srv.Close)

	okBefore, _ := get(t, srv.URL, "X-Token", "first")
	gate.Require("second")
	staleStatus, staleBody := get(t, srv.URL, "X-Token", "first")
	okAfter, _ := get(t, srv.URL, "X-Token", "second")

	if okBefore != http.StatusOK || okAfter != http.StatusOK {
		t.Errorf("statuses with the required value = %d and %d, want 200 both times", okBefore, okAfter)
	}
	if staleStatus != http.StatusUnauthorized || !strings.Contains(staleBody, `"first"`) {
		t.Errorf("stale value got %d %q, want 401 echoing the value it sent", staleStatus, staleBody)
	}
	if gate.Refused() != 1 {
		t.Errorf("refused = %d, want 1", gate.Refused())
	}
}

func TestGatewayServesTheSameAddressAfterARestartWithAFreshHandler(t *testing.T) {
	starts := 0
	gateway, err := fakemcp.NewGateway(func() http.Handler {
		starts++
		body := "start " + strconv.Itoa(starts)
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body) // the client's read error is not the test's concern
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Stop)
	url := gateway.URL()
	_, first := get(t, url, "X-Any", "x")

	gateway.Stop()
	gateway.Stop() // stopping a stopped gateway is harmless
	if err := gateway.Start(); err != nil {
		t.Fatal(err)
	}
	_, second := get(t, url, "X-Any", "x")

	if gateway.URL() != url || first != "start 1" || second != "start 2" {
		t.Fatalf("url %q then %q, bodies %q then %q, want one address and a new handler per start", url, gateway.URL(), first, second)
	}
	if err := gateway.Start(); err == nil {
		t.Fatal("Start of a running gateway succeeded, want an error")
	}
}

func TestGatewayForgetSessionsServesAFreshHandlerOverTheSameConnections(t *testing.T) {
	starts := 0
	gateway, err := fakemcp.NewGateway(func() http.Handler {
		starts++
		body := "handler " + strconv.Itoa(starts)
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body) // the client's read error is not the test's concern
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Stop)
	_, before := get(t, gateway.URL(), "X-Any", "x")

	gateway.ForgetSessions()
	_, after := get(t, gateway.URL(), "X-Any", "x")

	if before != "handler 1" || after != "handler 2" {
		t.Fatalf("bodies %q then %q, want a fresh handler without a restart", before, after)
	}
}
