package server

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// ToolLister reads the upstream's tool list. *upstream.Client is the production implementation.
type ToolLister interface {
	ListTools(ctx context.Context) ([]upstream.Tool, []upstream.Skip, error)
}

// Refresh replaces the catalogue with the tools accepted from the upstream and logs changed omissions.
// When the read fails, the last good catalogue stays in place and the failure is logged once.
func (s *Server) Refresh(ctx context.Context, lister ToolLister) error {
	tools, skipped, err := lister.ListTools(ctx)
	if err != nil {
		s.logger.Warn("catalogue refresh failed; keeping the last good catalogue", "error", err)
		return fmt.Errorf("refreshing the catalogue: %w", err)
	}
	s.catalogueMu.Lock()
	defer s.catalogueMu.Unlock()
	s.setTools(tools)
	s.reportToolOmissions(skipped)
	return nil
}

// ReportInitialToolOmissions records omissions from the read that supplied the initial catalogue.
func (s *Server) ReportInitialToolOmissions(skipped []upstream.Skip) {
	s.catalogueMu.Lock()
	defer s.catalogueMu.Unlock()
	s.reportToolOmissions(skipped)
}

// reportToolOmissions is called with catalogueMu held after a successful read.
func (s *Server) reportToolOmissions(skipped []upstream.Skip) {
	if len(skipped) == 0 {
		s.omissionCounts = nil
		return
	}
	// Only known reason categories reach the log. Unknown reason text may contain upstream data.
	const invalidEntry = "invalid_entry"
	known := map[string]string{
		"an empty entry in the tool list":  invalidEntry,
		"the tool has no name":             invalidEntry,
		"the tool name is not valid UTF-8": invalidEntry,
		fmt.Sprintf("the tool name is longer than %d bytes", upstream.MaxToolNameBytes): invalidEntry,
		"the upstream listed this name more than once; the first entry is used":         "duplicate_name",
		fmt.Sprintf("more than %d tools; the rest are ignored", upstream.MaxTools):      "tool_limit",
	}
	counts := make(map[string]int)
	for _, skip := range skipped {
		category, ok := known[skip.Reason]
		if !ok {
			category = "other"
		}
		counts[category]++
	}
	if maps.Equal(counts, s.omissionCounts) {
		return
	}
	s.omissionCounts = counts
	s.logger.Warn("catalogue omitted upstream tools. Run pneumatube check with the same configuration for details",
		"omitted", len(skipped), "reasons", counts)
}

// defaultChangeDebounce is how long a refresh waits after the upstream says its tools changed,
// so that a burst of changes costs one refresh.
const defaultChangeDebounce = 500 * time.Millisecond

// RunRefresh refreshes the catalogue every interval until ctx ends, and also after each signal on
// changed, which is how the upstream's tools-changed notification arrives. Signals that come
// within Options.ChangeDebounce of each other cost one refresh, so an upstream that announces
// changes in a stream cannot make the server list its tools in a stream. A nil changed means no
// notification. A refresh that fails is logged and tried again at the next interval or signal.
func (s *Server) RunRefresh(ctx context.Context, lister ToolLister, interval time.Duration, changed <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	debounce := s.opts.ChangeDebounce
	if debounce <= 0 {
		debounce = defaultChangeDebounce
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-changed:
			select {
			case <-ctx.Done():
				return
			case <-time.After(debounce):
			}
			drain(changed)
			ticker.Reset(interval)
		}
		// The failure is already logged by Refresh and the next tick or signal tries again.
		_ = s.Refresh(ctx, lister)
	}
}

// drain discards the signals waiting on ch without blocking.
func drain(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}
