package health

import (
	"slices"
	"time"
)

// Upstream is the health of one upstream at the moment of a snapshot. It holds no URL, header,
// error text or tool name: only fixed words, counts and times.
type Upstream struct {
	Name  string `json:"name"`
	State State  `json:"state"`
	// Since is when the state last changed, and ForSeconds how many whole seconds ago that was.
	Since      time.Time `json:"since"`
	ForSeconds int64     `json:"for_seconds"`
	// LastSuccess is when a call last returned a result. It is absent until one has.
	LastSuccess *time.Time `json:"last_success,omitempty"`
	Catalogue   Catalogue  `json:"catalogue"`
	// The counts run from the start of the process.
	CredentialRefusals uint64 `json:"credential_refusals"`
	SessionReplaced    uint64 `json:"session_replacements"`
	ReadRetries        uint64 `json:"read_retries"`
}

// Catalogue is what the record knows about the last reading of an upstream's tool list.
type Catalogue struct {
	// Tools is how many tools the last good refresh listed.
	Tools int `json:"tools"`
	// Stale is true when the last refresh failed, so the catalogue in use is older than the
	// upstream's own list may be.
	Stale bool `json:"stale"`
	// AgeSeconds is how many whole seconds ago the last good refresh was. It is absent until
	// there has been one.
	AgeSeconds *int64 `json:"age_seconds,omitempty"`
	// LastRefresh is the last attempt, whether it worked or not. It is absent before the first.
	LastRefresh *Refresh `json:"last_refresh,omitempty"`
}

// Refresh is one attempt to read the tool list.
type Refresh struct {
	At time.Time `json:"at"`
	// Result is RefreshOK or RefreshFailed.
	Result string `json:"result"`
	// Failure says how a failed refresh failed, as one of the guidance kinds or FailureOther.
	Failure string `json:"failure,omitempty"`
}

// report builds the public view of an entry that has been settled to now.
func (e *entry) report(name string, now time.Time) Upstream {
	u := Upstream{
		Name: name, State: e.state, Since: stamp(e.since), ForSeconds: wholeSeconds(now.Sub(e.since)),
		Catalogue:          Catalogue{Tools: e.tools, Stale: e.refreshFailed},
		CredentialRefusals: e.refusals, SessionReplaced: e.replacements, ReadRetries: e.retries,
	}
	if !e.lastSuccess.IsZero() {
		at := stamp(e.lastSuccess)
		u.LastSuccess = &at
	}
	if !e.goodRefreshAt.IsZero() {
		age := wholeSeconds(now.Sub(e.goodRefreshAt))
		u.Catalogue.AgeSeconds = &age
	}
	if !e.refreshAt.IsZero() {
		u.Catalogue.LastRefresh = &Refresh{At: stamp(e.refreshAt), Result: e.refreshResult, Failure: e.refreshKind}
	}
	return u
}

// stamp writes a time in UTC to the second, which is all a person reading it needs.
func stamp(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// wholeSeconds is d in whole seconds, and never negative.
func wholeSeconds(d time.Duration) int64 { return max(int64(d/time.Second), 0) }

// Slots is the use of script slots at a moment.
type Slots struct {
	// InUse is how many scripts hold a slot, and Limit how many may.
	InUse int `json:"in_use"`
	Limit int `json:"limit"`
	// Waiting is how many scripts are queued for a slot.
	Waiting int `json:"waiting"`
}

// Profile is one profile's side of the script slots.
type Profile struct {
	Name string `json:"name"`
	Slots
	// QueueLimit is how many scripts of the profile may wait at once; zero means none may.
	QueueLimit int `json:"queue_limit"`
}

// Server is the state of the script slots and of the shutdown.
type Server struct {
	// Draining is true once the server has begun to stop and starts no new scripts.
	Draining bool `json:"draining"`
	// Slots is the pool every profile takes from.
	Slots Slots `json:"slots"`
	// Profiles lists each profile's own use and limit. A profile with no cap of its own has the
	// pool's limit.
	Profiles []Profile `json:"profiles"`
}

// Snapshot is the whole picture at one moment: the one `/status` serves and the status tool
// returns.
type Snapshot struct {
	// Ready is true when at least one upstream is usable and the server is not draining.
	Ready bool `json:"ready"`
	// Reason says why it is not ready, in a sentence. It is absent when it is.
	Reason    string     `json:"reason,omitempty"`
	Upstreams []Upstream `json:"upstreams"`
	Server    Server     `json:"server"`
}

// Assemble puts the parts together and decides whether the result is ready.
func Assemble(upstreams []Upstream, server Server) Snapshot {
	if upstreams == nil {
		upstreams = []Upstream{}
	}
	s := Snapshot{Upstreams: upstreams, Server: server}
	s.Ready, s.Reason = s.assess()
	return s
}

// Reasons a snapshot is not ready.
const (
	ReasonDraining    = "the server is shutting down"
	ReasonNoUpstream  = "no upstream is usable"
	ReasonNoUpstreams = "the server has no upstream to report on"
)

func (s Snapshot) assess() (bool, string) {
	switch {
	case s.Server.Draining:
		return false, ReasonDraining
	case len(s.Upstreams) == 0:
		return false, ReasonNoUpstreams
	case !slices.ContainsFunc(s.Upstreams, func(u Upstream) bool { return u.State.Usable() }):
		return false, ReasonNoUpstream
	}
	return true, ""
}

// Only returns the snapshot as one profile sees it: the upstreams it may use, and its own slots in
// place of the pool's other profiles. A nil names keeps every upstream.
func (s Snapshot) Only(profile string, names []string) Snapshot {
	var upstreams []Upstream
	for _, u := range s.Upstreams {
		if names == nil || slices.Contains(names, u.Name) {
			upstreams = append(upstreams, u)
		}
	}
	server := s.Server
	server.Profiles = nil
	for _, p := range s.Server.Profiles {
		if p.Name == profile {
			server.Profiles = []Profile{p}
		}
	}
	return Assemble(upstreams, server)
}
