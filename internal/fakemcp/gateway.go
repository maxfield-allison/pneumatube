package fakemcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// relistenAttempts and relistenPause bound how long Start waits for its address to be free
	// again, which another process using the same loopback port can briefly prevent.
	relistenAttempts = 50
	relistenPause    = 20 * time.Millisecond
)

// Gateway serves a handler on one loopback address that a test can stop and start again. Stop
// drops every connection, open event streams included, and each Start serves the handler that
// newHandler returns then, so a restarted gateway has no memory of the sessions it had before,
// as a restarted gateway process would not.
type Gateway struct {
	addr       string
	newHandler func() http.Handler

	mu      sync.Mutex
	handler http.Handler // what the running server serves now
	server  *http.Server
	stopped chan struct{} // closes when the running server's Serve has returned
}

// NewGateway starts a gateway on a free loopback port. newHandler runs at every start.
func NewGateway(newHandler func() http.Handler) (*Gateway, error) {
	g := &Gateway{newHandler: newHandler, addr: "127.0.0.1:0"}
	if err := g.Start(); err != nil {
		return nil, err
	}
	return g, nil
}

// URL returns the address the gateway serves, which Stop and Start keep.
func (g *Gateway) URL() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return "http://" + g.addr
}

// Start serves again on the address of the first start. It fails when the gateway is running or
// when the address stays in use.
func (g *Gateway) Start() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.server != nil {
		return errors.New("fakemcp: the gateway is already running")
	}
	listener, err := g.listen()
	if err != nil {
		return err
	}
	// The first start asked for a free port, and every later one needs that same port.
	g.addr = listener.Addr().String()
	g.handler = g.newHandler()
	server := &http.Server{Handler: http.HandlerFunc(g.serve), ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// Serve always returns an error once the server is closed, and that is how Stop ends it.
		_ = server.Serve(listener)
	}()
	g.server, g.stopped = server, stopped
	return nil
}

// serve passes a request to the handler in use now.
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	h := g.handler
	g.mu.Unlock()
	h.ServeHTTP(w, r)
}

// ForgetSessions replaces the handler with a fresh one and keeps every connection open. It is how a
// backend that restarts behind a proxy looks: the connection to the proxy survives, and the backend
// no longer knows the sessions it had, so it answers a request with an old session id with 404.
func (g *Gateway) ForgetSessions() {
	handler := g.newHandler()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.handler = handler
}

// listen opens the gateway's address, waiting briefly for it to be free after a stop.
func (g *Gateway) listen() (net.Listener, error) {
	var lastErr error
	for range relistenAttempts {
		listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", g.addr)
		if err == nil {
			return listener, nil
		}
		lastErr = err
		time.Sleep(relistenPause)
	}
	return nil, fmt.Errorf("fakemcp: listening again on %s: %w", g.addr, lastErr)
}

// Stop closes the listener and every connection, including requests still being served, and
// returns once the server has stopped. It does nothing when the gateway is already stopped.
func (g *Gateway) Stop() {
	g.mu.Lock()
	server, stopped := g.server, g.stopped
	g.server, g.stopped = nil, nil
	g.mu.Unlock()
	if server == nil {
		return
	}
	// Close only fails when closing the listener does, and the server is gone either way.
	_ = server.Close()
	<-stopped
}
