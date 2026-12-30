package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/server"
)

// post sends one MCP request with the given Authorization header value, or none when it is empty.
func post(t *testing.T, url, authorization string) (status int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func TestHTTPRefusesARequestWithoutTheTokenWithA401AndNoDetail(t *testing.T) {
	h := start(t, setup{token: inboundToken})

	status, body := post(t, h.url, "")

	if status != http.StatusUnauthorized || body != "" {
		t.Fatalf("status=%d body=%q, want 401 and an empty body", status, body)
	}
}

func TestHTTPRefusesAWrongTokenWithA401AndNoDetail(t *testing.T) {
	h := start(t, setup{token: inboundToken})

	for _, header := range []string{"Bearer wrong-token", "Bearer " + inboundToken + "x", "Basic " + inboundToken, "Bearer", inboundToken} {
		status, body := post(t, h.url, header)

		if status != http.StatusUnauthorized || body != "" {
			t.Errorf("Authorization %q: status=%d body=%q, want 401 and an empty body", header, status, body)
		}
	}
}

func TestHTTPAcceptsTheRightTokenAndServesTheToolList(t *testing.T) {
	h := start(t, setup{token: inboundToken})
	session := h.connect(t, inboundToken)

	listed, err := session.ListTools(context.Background(), nil)

	if err != nil || len(listed.Tools) != 3 {
		t.Fatalf("tools=%d err=%v, want 3 tools", len(listed.Tools), err)
	}
}

func TestHTTPRefusesEveryPathWithoutTheTokenNotOnlyTheEndpoint(t *testing.T) {
	h := start(t, setup{token: inboundToken})

	status, body := post(t, strings.TrimSuffix(h.url, server.EndpointPath)+"/anything", "")

	if status != http.StatusUnauthorized || body != "" {
		t.Fatalf("status=%d body=%q, want 401 and an empty body", status, body)
	}
}

func TestRefusedRequestsAreLoggedWithoutTheTokenOrTheHeader(t *testing.T) {
	h := start(t, setup{token: inboundToken})

	post(t, h.url, "Bearer wrong-token-value")

	refused := h.logs.linesWithMsg(t, "request refused: missing or wrong bearer token")
	if len(refused) != 1 || strings.Contains(h.logs.String(), "wrong-token-value") || strings.Contains(h.logs.String(), inboundToken) {
		t.Fatalf("log = %s, want one refusal line and neither token", h.logs.String())
	}
}

func TestCheckListenRefusesANonLoopbackAddressWithoutATokenAndSaysHowToFixIt(t *testing.T) {
	err := server.CheckListen("0.0.0.0:8787", false)

	if err == nil || !strings.Contains(err.Error(), "without an inbound token") || !strings.Contains(err.Error(), "server.token") ||
		!strings.Contains(err.Error(), "127.0.0.1:8787") {
		t.Fatalf("err = %v, want a refusal that names server.token and a loopback address", err)
	}
}

func TestCheckListenAllowsLoopbackWithoutATokenAndAnyAddressWithOne(t *testing.T) {
	for _, tt := range []struct {
		addr     string
		hasToken bool
	}{{"127.0.0.1:8787", false}, {"[::1]:8787", false}, {"0.0.0.0:8787", true}, {":8787", true}} {
		if err := server.CheckListen(tt.addr, tt.hasToken); err != nil {
			t.Errorf("CheckListen(%q, %v) = %v, want no error", tt.addr, tt.hasToken, err)
		}
	}
}
