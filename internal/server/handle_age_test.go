package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const storedAtHeader = "Pneumatube-Stored-At"

// readingHandles reads every comma-separated ID in the script's code, then succeeds, or fails
// when the code ends in "!".
func readingHandles() func(server.Executor) server.Executor {
	return func(server.Executor) server.Executor {
		return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
			code, fail := strings.CutSuffix(req.Code, "!")
			for i, name := range strings.Split(code, ",") {
				id, _ := json.Marshal(map[string]string{"id": name})
				if _, err := req.Handler(ctx, i+1, "pneumatube_read_handle", id); err != nil {
					return runner.Result{OK: false, Error: &runner.ErrorInfo{Type: "runtime_error", Message: err.Error()}}, nil //nolint:nilerr // the script's failure
				}
			}
			if fail {
				return runner.Result{OK: false, Error: &runner.ErrorInfo{Type: "runtime_error", Message: "boom"}}, nil
			}
			return runner.Result{OK: true, Value: json.RawMessage(`1`)}, nil
		})
	}
}

// peerHolding starts a stand-in peer that holds a handle for each ID, stored at the given time.
// An empty time makes the peer omit the timestamp.
func peerHolding(t *testing.T, storedAt map[string]string) string {
	t.Helper()
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		at, ok := storedAt[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if at != "" {
			w.Header().Set(storedAtHeader, at)
		}
		_, _ = w.Write([]byte(`1`))
	}))
	t.Cleanup(peer.Close)
	return "127.0.0.1:" + portOf(t, peer.URL)
}

var (
	oldID     = strings.Repeat("a", 32)
	newerID   = strings.Repeat("b", 32)
	unknownID = strings.Repeat("c", 32)
	garbledID = strings.Repeat("d", 32)
)

func TestAReplyCarriesTheOldestStoredTimeOfTheHandlesItRead(t *testing.T) {
	peers := peerHolding(t, map[string]string{
		oldID: "2026-01-02T03:04:05.9Z", newerID: "2026-02-03T04:05:06Z", unknownID: "", garbledID: "yesterday",
	})
	h := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: peers, wrapExecutor: readingHandles()})
	session := h.connect(t, inboundToken)
	tests := []struct {
		name string
		code string
		want string
	}{
		{"one handle", newerID, "2026-02-03T04:05:06Z"},
		{"the oldest of two", newerID + "," + oldID, "2026-01-02T03:04:05Z"},
		{"a peer that sends no time", oldID + "," + unknownID, "unknown"},
		{"a peer that sends no usable time", garbledID, "unknown"},
		{"a script that fails after reading", oldID + "!", "2026-01-02T03:04:05Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reply := callSaved(t, session, map[string]any{"code": tt.code})

			if reply.OldestHandleStoredAt != tt.want || reply.ReadAt == "" {
				t.Fatalf("oldest_handle_stored_at = %q, want %q: %+v", reply.OldestHandleStoredAt, tt.want, reply)
			}
		})
	}
}

func TestAStoredResultMadeFromAHandleKeepsTheHandlesAge(t *testing.T) {
	for _, tt := range []struct{ name, source, want string }{
		{"a known time", oldID, "2026-01-02T03:04:05Z"},
		{"an unknown time", unknownID, "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			peers := peerHolding(t, map[string]string{oldID: "2026-01-02T03:04:05Z", unknownID: ""})
			h := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: peers, wrapExecutor: readingHandles()})
			session := h.connect(t, inboundToken)
			stored := callSaved(t, session, map[string]any{"code": tt.source, "store_result": true})
			if stored.Handle == nil || stored.OldestHandleStoredAt != tt.want {
				t.Fatalf("storing from a handle: %+v", stored)
			}

			reply := callSaved(t, session, map[string]any{"code": stored.Handle.ID})

			if reply.OldestHandleStoredAt != tt.want {
				t.Fatalf("oldest_handle_stored_at = %q, want %q", reply.OldestHandleStoredAt, tt.want)
			}
		})
	}
}

func TestALocalHandleCarriesItsStoredTimeAndOtherRepliesCarryNone(t *testing.T) {
	holder := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:1", wrapExecutor: returning(`1`)})
	before := time.Now().Add(-time.Second)
	stored := text(t, call(t, holder.connect(t, inboundToken), "execute", map[string]any{"code": "return 1", "store_result": true}))
	id := storeOn(t, holder, `1`)
	after := time.Now()
	reader := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:" + portOf(t, holder.base), wrapExecutor: readingHandles()})
	session := reader.connect(t, inboundToken)

	reply := callSaved(t, session, map[string]any{"code": id})

	at, err := time.Parse(time.RFC3339, reply.OldestHandleStoredAt)
	if err != nil || at.Before(before.Truncate(time.Second)) || at.After(after) {
		t.Fatalf("oldest_handle_stored_at = %q (%v), want between %s and %s", reply.OldestHandleStoredAt, err, before, after)
	}
	refused := text(t, call(t, session, "execute", map[string]any{"code": oldID}))
	for name, body := range map[string]string{"a script that read no handle": stored, "a refused handle read": refused} {
		if strings.Contains(body, "oldest_handle_stored_at") {
			t.Errorf("%s carries a stored time: %s", name, body)
		}
	}
}
