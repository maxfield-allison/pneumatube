package observability

import (
	"strings"
	"testing"
)

func TestHandlePeerLookupsAreCountedByResultAndAnUnknownResultIsIgnored(t *testing.T) {
	o := &Observer{usage: &usage{}}

	o.CountHandlePeerLookup(HandlePeerFound)
	o.CountHandlePeerLookup(HandlePeerFound)
	o.CountHandlePeerLookup(HandlePeerFailed)
	o.CountHandlePeerLookup(HandlePeerResult(9))
	var b strings.Builder
	o.usage.peers.write(&b)

	for _, want := range []string{
		`pneumatube_handle_peer_lookups_total{result="found"} 2`,
		`pneumatube_handle_peer_lookups_total{result="missing"} 0`,
		`pneumatube_handle_peer_lookups_total{result="failed"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in:\n%s", want, b.String())
		}
	}
}
