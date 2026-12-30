package upstream

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The upstream tells a client its tool list changed over a long-lived event stream. Ordinary
// calls must not use such a stream: their response bodies are capped in total, and a total cap
// would end a stream that is meant to stay open. So the watch is a second session of its own,
// opened only when the caller asks for it:
//
//   - it makes no tool calls and lists no tools, so the capped session that does is unchanged;
//   - its event streams are bounded per event by the MCP transport (maxNotificationEventBytes),
//     and every other response on it is still capped in total, like any other body;
//   - it sends the same configured headers and refuses redirects, as the main session does.
//
// A change notification carries no data, so a client that wants the new list asks for it.

const (
	// maxNotificationEventBytes bounds one server-sent event on the watch session. A change
	// notification is a few dozen bytes; the bound only stops an upstream from filling memory.
	maxNotificationEventBytes = 64 << 10
	// watchRetryFirst and watchRetryCap bound the pause before the watch reconnects, which doubles
	// from the first to the cap while the upstream stays unreachable.
	watchRetryFirst = time.Second
	watchRetryCap   = time.Minute
)

// startWatch opens the watch session and keeps it open until endWatch. It returns once the first
// attempt to connect has finished, whichever way, so that a change made after Connect returns is
// not missed; an upstream that cannot be watched is retried in the background and costs nothing
// but the notification.
func (c *Client) startWatch(ctx context.Context, onChange func()) {
	watchCtx, cancel := context.WithCancel(context.Background())
	c.stopWatch = cancel
	c.watchDone = make(chan struct{})
	first := make(chan struct{})
	go func() {
		defer close(c.watchDone)
		c.watch(watchCtx, onChange, sync.OnceFunc(func() { close(first) }))
	}()
	select {
	case <-first:
	case <-ctx.Done():
	}
}

// endWatch stops the watch and waits for it to end. It does nothing when no watch was started.
func (c *Client) endWatch() {
	if c.stopWatch == nil {
		return
	}
	c.stopWatch()
	<-c.watchDone
}

// watch connects, waits for the session to end, and connects again, until ctx ends. After a
// reconnect it calls onChange once, because a change made while the watch was down is lost.
func (c *Client) watch(ctx context.Context, onChange func(), attempted func()) {
	retry := watchRetryFirst
	reconnected := false
	for ctx.Err() == nil {
		session, err := c.dialWatch(ctx, onChange)
		attempted()
		if err != nil {
			if ctx.Err() == nil {
				c.logger.Warn("cannot watch the upstream for tool changes; the tool list is still refreshed on its interval",
					"error", c.redact.text(err.Error()), "retry_in", retry.String())
			}
			retry = c.pause(ctx, retry)
			continue
		}
		c.logger.Info("watching the upstream for tool changes")
		retry = watchRetryFirst
		if reconnected {
			onChange()
		}
		reconnected = true
		c.holdWatch(ctx, session)
		if ctx.Err() == nil {
			c.logger.Warn("the watch on the upstream's tool list ended; reconnecting", "retry_in", retry.String())
			retry = c.pause(ctx, retry)
		}
	}
}

// pause waits for d or until ctx ends, and returns the next, longer pause.
func (c *Client) pause(ctx context.Context, d time.Duration) time.Duration {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
	return min(2*d, watchRetryCap)
}

// holdWatch blocks until the session ends on its own or ctx ends, and then closes it.
func (c *Client) holdWatch(ctx context.Context, session *mcp.ClientSession) {
	ended := make(chan struct{})
	go func() {
		// The reason a watch session ended is not needed: the loop reconnects either way.
		_ = session.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
	}
	// Best effort: the session is being abandoned, so a close error tells the operator nothing.
	_ = session.Close()
	<-ended
}

// dialWatch opens one watch session. Its handler runs on the SDK's goroutine for every
// tools/list_changed notification.
func (c *Client) dialWatch(ctx context.Context, onChange func()) (*mcp.ClientSession, error) {
	transport := &mcp.StreamableClientTransport{
		Endpoint:     c.opts.URL,
		HTTPClient:   c.httpClient(true),
		MaxEventSize: maxNotificationEventBytes,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: clientImplementationName, Version: c.opts.ClientVersion}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { onChange() },
	})
	connectCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()
	session, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting the watch to the upstream %q: %w", c.opts.Name, err)
	}
	return session, nil
}
