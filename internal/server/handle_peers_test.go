package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// storeOn runs a script on h that returns value and asks for a handle, and returns its ID.
func storeOn(t *testing.T, h *harness, value string) string {
	t.Helper()
	reply := callSaved(t, h.connect(t, inboundToken), map[string]any{"code": "return 1", "store_result": true})
	if !reply.OK || reply.Handle == nil {
		t.Fatalf("storing a result: %+v", reply)
	}
	return reply.Handle.ID
}

// returning answers every script with value.
func returning(value string) func(server.Executor) server.Executor {
	return func(server.Executor) server.Executor {
		return testExecutor(func(context.Context, runner.Request) (runner.Result, error) {
			return runner.Result{OK: true, Value: json.RawMessage(value)}, nil
		})
	}
}

// readingHandle answers every script with the handle the script's code names.
func readingHandle() func(server.Executor) server.Executor {
	return func(server.Executor) server.Executor {
		return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
			id, _ := json.Marshal(map[string]string{"id": req.Code})
			value, err := req.Handler(ctx, 1, "pneumatube_read_handle", id)
			if err != nil {
				// A refused read is the script's failure, as the real runner reports it, not the runner's.
				return runner.Result{OK: false, Error: &runner.ErrorInfo{Type: "runtime_error", Message: err.Error()}}, nil //nolint:nilerr // see above
			}
			return runner.Result{OK: true, Value: value}, nil
		})
	}
}

func portOf(t *testing.T, base string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

func TestAScriptOnOneCopyReadsAHandleThatAnotherCopyStored(t *testing.T) {
	holder := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:1", wrapExecutor: returning(`{"vms":3}`)})
	id := storeOn(t, holder, `{"vms":3}`)
	reader := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:" + portOf(t, holder.base), wrapExecutor: readingHandle()})

	reply := callSaved(t, reader.connect(t, inboundToken), map[string]any{"code": id})

	if !reply.OK || string(reply.Result) != `{"vms":3}` {
		t.Fatalf("the other copy's handle was not read: %+v", reply)
	}
}

func TestAHandleIDThatIsAPathNeverReachesAPeer(t *testing.T) {
	holder := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:1", wrapExecutor: returning(`{"vms":3}`)})
	id := storeOn(t, holder, `{"vms":3}`)
	reader := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:" + portOf(t, holder.base), wrapExecutor: readingHandle()})

	for _, path := range []string{"../handles/" + id, id + "?a=b", id + "#a", "." + id[1:]} {
		reply := callSaved(t, reader.connect(t, inboundToken), map[string]any{"code": path})

		if reply.OK || reply.Error == nil || !strings.Contains(reply.Error.Message, "result handle is unavailable") {
			t.Errorf("an ID that is a path was sent to the peer: %+v", reply)
		}
	}
}

func TestAHandleNoCopyHoldsIsUnavailable(t *testing.T) {
	holder := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:1", wrapExecutor: returning(`1`)})
	reader := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:" + portOf(t, holder.base), wrapExecutor: readingHandle()})

	reply := callSaved(t, reader.connect(t, inboundToken), map[string]any{"code": strings.Repeat("a", 32)})

	if reply.OK || reply.Error == nil || !strings.Contains(reply.Error.Message, "result handle is unavailable") {
		t.Fatalf("a missing handle was not refused: %+v", reply)
	}
}

func TestThePeerEndpointAnswersOnlyTheTokenThatStoredTheHandle(t *testing.T) {
	holder := start(t, setup{token: inboundToken, resultHandles: true, handlePeers: "localhost:1", wrapExecutor: returning(`{"ok":true}`)})
	id := storeOn(t, holder, `{"ok":true}`)
	get := func(token, id string) int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, holder.base+server.EndpointPath+"/handles/"+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close() // only the status matters here
		return resp.StatusCode
	}

	if got := get(inboundToken, id); got != http.StatusOK {
		t.Errorf("the storing token got %d, want 200", got)
	}
	if got := get("another-token", id); got != http.StatusUnauthorized {
		t.Errorf("another token got %d, want 401", got)
	}
	if got := get(inboundToken, strings.Repeat("b", len(id))); got != http.StatusNotFound {
		t.Errorf("an unknown ID got %d, want 404", got)
	}
}

func TestWithoutPeersTheHandleEndpointIsNotServed(t *testing.T) {
	h := start(t, setup{token: inboundToken, resultHandles: true, wrapExecutor: returning(`1`)})
	id := storeOn(t, h, `1`)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h.base+server.EndpointPath+"/handles/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+inboundToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close() // only the status matters here

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a single copy served its handles over HTTP: %d", resp.StatusCode)
	}
}
