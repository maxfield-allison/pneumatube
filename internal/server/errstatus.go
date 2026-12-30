package server

import (
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// ErrorStatus is the compact status block an error reply carries when the script failed for a
// reason outside the script. It answers the question a model asks next, whether to wait, retry or
// give up, with the state the server holds anyway. It holds fixed words and counts: no URL, no
// credential, no upstream error text. Which fields appear depends on the cause:
//   - busy: slots_in_use, slots and waiting, for the pool or for the profile, whichever is full.
//   - shutting_down: draining, and the state of the upstream doing worst.
//   - an upstream call that failed as unavailable, timeout or unauthorized: that upstream's name,
//     state, how many seconds it has been in it and whether its catalogue is stale.
//   - runner_died and unavailable: the state of the upstream doing worst, so a model can tell a
//     runner fault from an upstream that is down.
type ErrorStatus struct {
	*UpstreamBrief
	*SlotsBrief
	// Draining is true when the server has begun to stop.
	Draining bool `json:"draining,omitempty"`
}

// UpstreamBrief is one upstream's state in a few fields.
type UpstreamBrief struct {
	Upstream string       `json:"upstream"`
	State    health.State `json:"state"`
	// ForS is how many whole seconds the upstream has been in State.
	ForS int64 `json:"for_s"`
	// CatalogueStale is true when the last refresh of the upstream's tool list failed.
	CatalogueStale bool `json:"catalogue_stale,omitempty"`
}

// SlotsBrief is the use of the script slots that refused the script.
type SlotsBrief struct {
	SlotsInUse int `json:"slots_in_use"`
	Slots      int `json:"slots"`
	Waiting    int `json:"waiting"`
}

// statusFor builds the status block for a failure, or nil when the setting is off or the cause
// lies inside the script. errType is the error's type, kind the failing call's kind when an
// upstream call caused it, and upstreamName the upstream that call went to.
func (p *profile) statusFor(errType string, kind guidance.Kind, upstreamName string) *ErrorStatus {
	if !p.srv.opts.StatusOnErrors {
		return nil
	}
	switch {
	case errType == ErrTypeBusy:
		return p.slotsStatus()
	case errType == ErrTypeShuttingDown:
		return &ErrorStatus{UpstreamBrief: p.worstUpstream(), Draining: true}
	case errType == runner.ErrTypeRunnerDied || errType == ErrTypeUnavailable:
		return statusOf(p.worstUpstream())
	case kind == guidance.KindUnavailable || kind == guidance.KindTimeout || kind == guidance.KindUnauthorized:
		if brief := p.upstreamBrief(upstreamName); brief != nil {
			return &ErrorStatus{UpstreamBrief: brief}
		}
		return statusOf(p.worstUpstream())
	}
	return nil
}

// outsideScript reports whether a failure came from outside the script: the server was busy,
// stopping or unable to run it, the runner died, or an upstream call failed as unavailable, timed
// out or refused the credential. No other script would have run better, so such a reply carries no
// stub and no failing line. It is the set of failures that carry a status block when
// resilience.status_on_errors is on.
func outsideScript(errType string, kind guidance.Kind) bool {
	switch errType {
	case ErrTypeBusy, ErrTypeShuttingDown, ErrTypeUnavailable, runner.ErrTypeRunnerDied:
		return true
	}
	return kind == guidance.KindUnavailable || kind == guidance.KindTimeout || kind == guidance.KindUnauthorized
}

// statusOf wraps a brief, or returns nil when there is none to report.
func statusOf(brief *UpstreamBrief) *ErrorStatus {
	if brief == nil {
		return nil
	}
	return &ErrorStatus{UpstreamBrief: brief}
}

// slotsStatus reports the slots that refused the script: the profile's own when its cap is full,
// and the pool's otherwise, with the profile's own queue.
func (p *profile) slotsStatus() *ErrorStatus {
	state := p.srv.serverState()
	brief := &SlotsBrief{SlotsInUse: state.Slots.InUse, Slots: state.Slots.Limit}
	for _, own := range state.Profiles {
		if own.Name != p.cfg.Name {
			continue
		}
		brief.Waiting = own.Waiting
		if own.InUse >= own.Limit {
			brief.SlotsInUse, brief.Slots = own.InUse, own.Limit
		}
	}
	return &ErrorStatus{SlotsBrief: brief}
}

// worstUpstream is the brief of the profile's upstream that is doing worst, or nil when the server
// has no health record.
func (p *profile) worstUpstream() *UpstreamBrief {
	worst, ok := p.srv.opts.Health.Worst(p.cfg.Upstreams)
	if !ok {
		return nil
	}
	return briefOf(worst)
}

// upstreamBrief is the brief of the named upstream, or nil when the record does not know it.
func (p *profile) upstreamBrief(name string) *UpstreamBrief {
	u, ok := p.srv.opts.Health.Upstream(name)
	if !ok {
		return nil
	}
	return briefOf(u)
}

func briefOf(u health.Upstream) *UpstreamBrief {
	return &UpstreamBrief{Upstream: u.Name, State: u.State, ForS: u.ForSeconds, CatalogueStale: u.Catalogue.Stale}
}

// addStatus puts the status block on the reply's error, when it has one that calls for it.
func (p *profile) addStatus(reply *ExecuteReply) {
	if e := reply.Error; e != nil {
		e.Status = p.statusFor(e.Type, e.Kind, e.upstream)
	}
}
