package server

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// pendingReplies tracks the calls a client has made and the server has not yet answered on the
// wire. The MCP SDK refuses to write a reply once its session is closing, so a graceful stop
// has to wait for this set to empty before it closes anything.
type pendingReplies struct {
	mu      sync.Mutex
	ids     map[jsonrpc.ID]struct{}
	changed chan struct{} // closed and replaced whenever the set changes
}

func newPendingReplies() *pendingReplies {
	return &pendingReplies{ids: map[jsonrpc.ID]struct{}{}, changed: make(chan struct{})}
}

func (p *pendingReplies) add(id jsonrpc.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ids[id] = struct{}{}
	p.signal()
}

func (p *pendingReplies) remove(id jsonrpc.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.ids, id)
	p.signal()
}

// signal wakes the waiters. The caller holds the lock.
func (p *pendingReplies) signal() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// waitEmpty returns when every call seen so far has had its reply written, or when ctx ends.
func (p *pendingReplies) waitEmpty(ctx context.Context) {
	for {
		p.mu.Lock()
		empty, changed := len(p.ids) == 0, p.changed
		p.mu.Unlock()
		if empty {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// trackedTransport wraps a transport so that pending sees every call that arrives and every reply
// that has been written.
type trackedTransport struct {
	inner   mcp.Transport
	pending *pendingReplies
}

// Connect implements mcp.Transport.
func (t trackedTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return trackedConn{Connection: conn, pending: t.pending}, nil
}

type trackedConn struct {
	mcp.Connection
	pending *pendingReplies
}

func (c trackedConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if req, ok := msg.(*jsonrpc.Request); ok && err == nil && req.IsCall() {
		c.pending.add(req.ID)
	}
	return msg, err
}

func (c trackedConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	err := c.Connection.Write(ctx, msg)
	// A reply that failed to write will never be written, so it stops being awaited either way.
	if resp, ok := msg.(*jsonrpc.Response); ok {
		c.pending.remove(resp.ID)
	}
	return err
}
