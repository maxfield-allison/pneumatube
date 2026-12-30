package server

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/policy"
)

func TestTheStatusToolOfAProfileShowsOnlyItsOwnUpstreamsAndSlots(t *testing.T) {
	filter, err := policy.New(policy.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s := newStatusServer(t, fixedExecutor{}, func(o *Options) {
		o.StatusTool, o.MaxConcurrent = true, 3
		o.Profiles = []Profile{{Name: "small", DefaultLanguage: catalogue.TypeScript, Filter: filter, MaxConcurrent: 1, Upstreams: []string{"fake"}}}
	})
	s.record.Register("other")

	decode := func(p *profile) health.Snapshot {
		res, _, err := p.statusTool(context.Background(), nil, statusInput{})
		if err != nil {
			t.Fatal(err)
		}
		var got health.Snapshot
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	all, small := decode(s.srv.profiles[0]), decode(s.srv.byName["small"])

	if len(all.Upstreams) != 2 || len(all.Server.Profiles) != 1 || all.Server.Profiles[0].Name != DefaultProfile {
		t.Errorf("the default profile sees %+v, want both upstreams and its own slots only", all)
	}
	if len(small.Upstreams) != 1 || small.Upstreams[0].Name != "fake" || len(small.Server.Profiles) != 1 || small.Server.Profiles[0].Name != "small" || small.Server.Profiles[0].Limit != 1 {
		t.Errorf("small sees %+v, want its own upstream and its own slots only", small)
	}
}
