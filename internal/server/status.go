package server

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/health"
)

// Snapshot returns the health of every upstream and the state of the script slots and of the
// shutdown, as the operator's status endpoint reports them.
func (s *Server) Snapshot() health.Snapshot {
	return health.Assemble(s.opts.Health.Snapshot(), s.serverState())
}

// serverState reads the slots of the pool and of every profile, and whether the server is draining.
func (s *Server) serverState() health.Server {
	states := make([]*slotState, len(s.profiles))
	for i, p := range s.profiles {
		states[i] = &p.slots
	}
	pool, each := s.admit.usage(states)
	state := health.Server{Slots: pool, Profiles: make([]health.Profile, len(s.profiles))}
	for i, p := range s.profiles {
		state.Profiles[i] = health.Profile{Name: p.cfg.Name, Slots: each[i]}
		if p.slots.canQueue() {
			state.Profiles[i].QueueLimit = p.slots.maxQueued
		}
	}
	s.mu.Lock()
	state.Draining = s.draining
	s.mu.Unlock()
	return state
}

// snapshot returns what this profile may see: its own upstreams and its own slots.
func (p *profile) snapshot() health.Snapshot {
	return p.srv.Snapshot().Only(p.cfg.Name, p.cfg.Upstreams)
}

// statusInput is the status tool's input: none.
type statusInput struct{}

// statusTool answers the status tool with the profile's own snapshot, as the reply object and as
// compact JSON, the way execute answers. A server that is not ready is still a report, not an
// error: the tool did its job.
func (p *profile) statusTool(_ context.Context, _ *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, any, error) {
	snapshot := p.snapshot()
	return textResult(compactJSON(snapshot), false), snapshot, nil
}
