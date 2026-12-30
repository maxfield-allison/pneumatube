package observability

import (
	"fmt"
	"io"
	"sync/atomic"
)

// HandlePeerResult is how a search of the other copies for a result handle ended.
type HandlePeerResult uint8

const (
	// HandlePeerFound means another copy held the handle and sent it.
	HandlePeerFound HandlePeerResult = iota
	// HandlePeerMissing means every copy answered and none held it: it expired or its copy restarted.
	HandlePeerMissing
	// HandlePeerFailed means the peers could not be listed, or one of them did not answer.
	HandlePeerFailed
)

var handlePeerResults = [...]string{"found", "missing", "failed"}

type handlePeerCounters [len(handlePeerResults)]atomic.Uint64

// CountHandlePeerLookup adds one search of the other copies for a handle this copy lacked. It is
// safe for concurrent use and takes no lock.
func (o *Observer) CountHandlePeerLookup(result HandlePeerResult) {
	if o == nil || int(result) >= len(handlePeerResults) {
		return
	}
	o.usage.peers[result].Add(1)
}

func (c *handlePeerCounters) write(w io.Writer) {
	const metric = "pneumatube_handle_peer_lookups_total"
	writeFamily(w, metric, "counter", "Searches of the other copies of this server for a result handle this copy did not hold, by result.")
	for i, result := range handlePeerResults {
		fmt.Fprintf(w, "%s{result=%q} %d\n", metric, result, c[i].Load())
	}
}
