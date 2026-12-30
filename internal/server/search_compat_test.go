package server_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

func TestDisabledDiscoveryOptionsPreserveMainReplies(t *testing.T) {
	h := start(t, setup{
		chain: true, withDeno: true,
		profiles: []profileSetup{{
			name: "disabled", disableSearchRoutes: true, disableNextStepHints: true,
			// Limit this profile's search results to the functions this test exercises.
			policy: policy.Config{Deny: []string{"get_user"}},
		}},
		wrapExecutor: func(inner server.Executor) server.Executor {
			return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
				res, err := inner.Execute(ctx, req)
				for i := range res.Calls {
					res.Calls[i].DurationMS = 1
				}
				return res, err
			})
		},
	})
	session := h.connectProfile(t, "disabled", "")

	t.Run("search", func(t *testing.T) {
		const want = `get_alert({ alert_id: string }) -> { id: string; previous_service_id?: string; service_id?: string; summary?: string } - Look up one alert by id, such as A-17.
get_service({ service_id: string }) -> { id: string; deployment_id?: string; name?: string } - Look up one service by id.
get_host({ host_id: string }) -> { id: string; backup_rack_id?: string; name?: string; rack_id?: string } - Look up one physical host by id and the rack it sits in.
get_rack({ rack_id: string }) -> { id: string; name?: string; site_id?: string } - Look up one rack by id and the site it stands in.
To turn deployment_id into a name or details, call get_deployment({ deployment_id }).
To turn site_id into a name or details, call get_site({ site_id }).
1 weaker match was left out; search with other words if none of these fit.
`
		got := text(t, call(t, session, "search", map[string]any{"query": "alert service rack host"}))
		if got != want {
			t.Errorf("search reply = %q, want %q", got, want)
		}
	})

	t.Run("execute", func(t *testing.T) {
		got := text(t, call(t, session, "execute", map[string]any{"code": returnDeploymentID}))
		var fields struct {
			ReadAt string `json:"read_at"`
		}
		if err := json.Unmarshal([]byte(got), &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339, fields.ReadAt); err != nil {
			t.Fatal(err)
		}
		// Compare the execute reply with a fixed call duration and this run's timestamp.
		want := `{"ok":true,"result":{"deployment":"dep-checkout"},"logs":[],"error":null,"calls":[{"name":"get_service","duration_ms":1,"bytes":70,"outcome":"ok","origin":"fake/get_service#1"}],"result_truncated":false,"logs_truncated":false,"read_at":"` + fields.ReadAt + `"}`
		if got != want {
			t.Errorf("execute reply = %q, want %q", got, want)
		}
	})
}
