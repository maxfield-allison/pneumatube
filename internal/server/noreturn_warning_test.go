package server_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestExecuteWarnsAgainstRepeatingAWriteAfterNull(t *testing.T) {
	observer := newObserver(t)
	h := start(t, setup{
		withDeno: true, policy: policy.Config{AllowWrites: []string{"create_item"}},
		limits: runner.Limits{CallTimeout: 100 * time.Millisecond}, observer: observer,
		wrapCaller: func(dispatch.Caller) dispatch.Caller {
			return callerFunc(func(ctx context.Context, _ string, args json.RawMessage) (upstream.Result, error) {
				if strings.Contains(string(args), `"timeout"`) {
					<-ctx.Done()
					return upstream.Result{}, ctx.Err()
				}
				return upstream.Result{Value: json.RawMessage(`{"id":42}`)}, nil
			})
		},
	})
	session := h.connect(t, "")
	for _, tt := range []struct {
		name, code, result, outcome string
		wantWarning                 bool
	}{
		{"no return", `await create_item({title: "example"});`, "null", "ok", true},
		{"callback return", `await create_item({title: "example"}).then((item) => { return item.id; });`, "null", "ok", true},
		{"explicit null", `await create_item({title: "example"}); return null;`, "null", "ok", true},
		{"caught timeout", `try { await create_item({title: "timeout"}); } catch {} return null;`, "null", "timeout", true},
		{"returned write result", `return await create_item({title: "example"});`, `{"id":42}`, "ok", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := execute(t, session, tt.code)

			if !got.OK || string(got.Result) != tt.result || len(got.Calls) != 1 || got.Calls[0].Outcome != tt.outcome {
				t.Fatalf("reply = %+v, want result %s and one mocked call with outcome %s", got, tt.result, tt.outcome)
			}
			if !tt.wantWarning {
				if len(got.Warnings) != 0 {
					t.Errorf("warnings = %q, want none", got.Warnings)
				}
				return
			}
			const want = "the script result is null and a call may have written. Check which changes took effect and do not repeat a write unless you confirm it is safe."
			if len(got.Warnings) != 1 || got.Warnings[0] != want {
				t.Errorf("warnings = %q, want %q", got.Warnings, want)
			}
		})
	}
	body := scrape(t, observer)
	wantSample(t, body, `pneumatube_warnings_total{kind="no_return"}`, 1)
	wantSample(t, body, `pneumatube_warnings_total{kind="other"}`, 3)

	numeric := execute(t, session, `return 9007199254740992;`)
	if !numeric.OK || len(numeric.Warnings) != 1 || !strings.Contains(numeric.Warnings[0], "safe integer range") {
		t.Fatalf("reply = %+v, want an unsafe integer warning", numeric)
	}
	body = scrape(t, observer)
	wantSample(t, body, `pneumatube_warnings_total{kind="other"}`, 4)
	wantSample(t, body, `pneumatube_warnings_total{kind="no_return"}`, 1)
}
