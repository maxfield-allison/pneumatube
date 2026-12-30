package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

type oneHost string

func TestPeerLookupsDisableProxySelection(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	peers := newHandlePeers("peers:7070", slog.Default(), nil)

	transport, ok := peers.client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatal("peer lookups must use a dedicated HTTP transport with proxy selection disabled")
	}
}

func (h oneHost) LookupHost(context.Context, string) ([]string, error) {
	return []string{string(h)}, nil
}

// peerPort serves handler as a peer and returns its port.
func peerPort(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	peer := httptest.NewServer(handler)
	t.Cleanup(func() { peer.CloseClientConnections(); peer.Close() })
	_, port, err := net.SplitHostPort(peer.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// closedPort returns a port that refuses connections.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func TestAFailedPeerLookupLogsItsCategoryAndNeverTheURLOrTheID(t *testing.T) {
	const id = "s3cret-handle-argument"
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	tests := []struct {
		name    string
		id      string
		handler http.HandlerFunc // nil means that nothing listens
		// canceled ends the caller's context before the lookup.
		canceled bool
		// want is what the warning holds; empty means that nothing is logged.
		want []string
	}{
		{name: "refused", id: id, want: []string{"failure=refused"}},
		{name: "timed out", id: id, handler: hang, want: []string{"failure=timeout"}},
		{name: "not a 200", id: id, handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
			want: []string{"failure=status", "status=502"}},
		{name: "not a stored result", id: id, handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not json")) },
			want: []string{"failure=invalid_reply"}},
		{name: "an ID that makes no URL", id: id + "\x7f", handler: hang, want: []string{"failure=other"}},
		{name: "canceled", id: id, handler: hang, canceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var port string
			if tt.handler == nil {
				port = closedPort(t)
			} else {
				port = peerPort(t, tt.handler)
			}
			var logs strings.Builder
			peers := newHandlePeers("peers:"+port, slog.New(slog.NewTextHandler(&logs, nil)), nil)
			peers.resolver = oneHost("127.0.0.1")
			peers.client.Timeout = 200 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.canceled {
				cancel()
			}

			_, found := peers.fetch(ctx, EndpointPath, secret.Value{}, tt.id)

			got := logs.String()
			if found || strings.Contains(got, "s3cret") || strings.Contains(got, "/handles/") {
				t.Fatalf("found = %v, log = %q, want no value and no URL or ID", found, got)
			}
			if len(tt.want) == 0 && got != "" {
				t.Errorf("log = %q, want nothing", got)
			}
			for _, part := range tt.want {
				if !strings.Contains(got, part) {
					t.Errorf("log = %q, want %q", got, part)
				}
			}
		})
	}
}
