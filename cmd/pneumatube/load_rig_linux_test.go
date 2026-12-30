package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// loadRig is a real `serve` command, started through the same function the binary uses, on a
// loopback port, with the real Deno runner and an in-process fake upstream. Clients reach it over
// real HTTP. Everything runs in the test process, so the test can count its goroutines,
// descriptors and child processes.
type loadRig struct {
	t         *testing.T
	fake      *fakemcp.Fake
	upstream  *httptest.Server
	endpoint  string
	meter     *logMeter
	transport *http.Transport
	conns     *connTracker

	stop context.CancelFunc
	exit chan int

	once     sync.Once
	exitCode int
}

// loadSettings are the limits a rig is started with.
type loadSettings struct {
	// wallTime is how long a script may run; scripts of the "wall" scenario outlive it.
	wallTime time.Duration
	// callTimeout bounds one upstream call.
	callTimeout time.Duration
	// maxResultBytes is the size past which a script's result is truncated.
	maxResultBytes int
	// slots is limits.max_concurrent_scripts.
	slots int
	// idleConns is how many idle client connections the clients keep, one per session.
	idleConns int
	// queueWait is limits.queue_wait as written in the file, such as "0s"; empty leaves the default.
	queueWait string
}

func (s loadSettings) yaml(upstreamURL string) string {
	text := fmt.Sprintf("upstream:\n  name: demo\n  url: %s\nlimits:\n  wall_time: %s\n  call_timeout: %s\n  max_result_bytes: %d\n  max_concurrent_scripts: %d\n",
		upstreamURL, s.wallTime, s.callTimeout, s.maxResultBytes, s.slots)
	if s.queueWait != "" {
		text += "  queue_wait: " + s.queueWait + "\n"
	}
	return text
}

// startLoadRig starts the fake upstream and the server, and waits until the server answers. The
// rig is shut down when the test ends; shutdown does it earlier, for a test that checks what the
// shutdown left behind.
func startLoadRig(t *testing.T, settings loadSettings) *loadRig {
	t.Helper()
	denotest.Require(t)
	fake := fakemcp.New(fakemcp.Options{})
	upstream := httptest.NewServer(fake.Handler())
	cfg := writeTemp(t, t.TempDir(), "pneumatube.yaml", settings.yaml(upstream.URL))
	ctx, stop := context.WithCancel(context.Background())
	r := &loadRig{t: t, fake: fake, upstream: upstream, meter: newLogMeter(), conns: &connTracker{}, stop: stop, exit: make(chan int, 1)}
	r.transport = &http.Transport{DialContext: r.conns.dial, MaxIdleConnsPerHost: settings.idleConns}
	stdout := &lockedBuffer{}
	go func() {
		r.exit <- serveWithInput(ctx, []string{"--config", cfg, "--listen", "127.0.0.1:0"}, strings.NewReader(""), stdout, r.meter)
	}()
	t.Cleanup(func() { r.shutdown() })
	r.endpoint = r.awaitEndpoint(stdout)
	return r
}

// awaitEndpoint waits for the "serving MCP at" line of stdout and returns the URL on it.
func (r *loadRig) awaitEndpoint(stdout *lockedBuffer) string {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case code := <-r.exit:
			r.t.Fatalf("serve exited with %d before it was serving; log: %s", code, strings.Join(r.meter.samples(), "\n"))
		default:
		}
		if _, rest, ok := strings.Cut(stdout.String(), "serving MCP at "); ok && strings.Contains(rest, "\n") {
			url, _, _ := strings.Cut(rest, "\n")
			return url
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatal("serve never printed its address")
	return ""
}

// shutdown stops the server the way SIGTERM does, waits for it to return, then closes the
// upstream and the clients' idle connections. It returns serve's exit code, and is safe to call
// more than once.
func (r *loadRig) shutdown() int {
	r.once.Do(func() {
		r.stop()
		select {
		case r.exitCode = <-r.exit:
		case <-time.After(60 * time.Second):
			r.t.Error("serve did not stop within 60s of its context ending")
			r.exitCode = -1
		}
		r.upstream.CloseClientConnections()
		r.upstream.Close()
		r.transport.CloseIdleConnections()
	})
	return r.exitCode
}

// connect opens one MCP client session over the rig's own HTTP transport.
func (r *loadRig) connect() (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	transport := &mcp.StreamableClientTransport{Endpoint: r.endpoint, HTTPClient: &http.Client{Transport: r.transport}, DisableStandaloneSSE: true}
	return mcp.NewClient(&mcp.Implementation{Name: "load-client", Version: "0"}, nil).Connect(ctx, transport, nil)
}

// connTracker remembers the client's connections, so that a test can cut them without the
// client saying goodbye.
type connTracker struct {
	mu    sync.Mutex
	conns []net.Conn
}

func (c *connTracker) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.conns = append(c.conns, conn)
	c.mu.Unlock()
	return conn, nil
}

// cutAll closes every connection the client has opened, abruptly, as a crashed client would.
func (c *connTracker) cutAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		_ = conn.Close() // closing a connection that is already closed is not a problem here
	}
	c.conns = nil
}

// logMeter is the server's standard error. It keeps counts and a few samples of lines that need a
// look, not the lines, so a run of any length costs a fixed amount of memory.
type logMeter struct {
	mu       sync.Mutex
	size     int64
	lines    int64
	levels   map[string]int64
	outcomes map[string]int64 // "script" lines by outcome
	notable  []string
}

const maxNotableLines = 10

func newLogMeter() *logMeter {
	return &logMeter{levels: map[string]int64{}, outcomes: map[string]int64{}}
}

// Write takes one log record: slog's handlers write each record in a single call.
func (m *logMeter) Write(p []byte) (int, error) {
	var rec struct {
		Level   string `json:"level"`
		Msg     string `json:"msg"`
		Outcome string `json:"outcome"`
	}
	parsed := json.Unmarshal(p, &rec) == nil
	m.mu.Lock()
	defer m.mu.Unlock()
	m.size += int64(len(p))
	m.lines += int64(bytes.Count(p, []byte("\n")))
	if !parsed {
		rec.Level = "UNPARSED"
	}
	m.levels[rec.Level]++
	if rec.Msg == "script" {
		m.outcomes[rec.Outcome]++
	}
	if rec.Level != "INFO" && len(m.notable) < maxNotableLines {
		m.notable = append(m.notable, strings.TrimSpace(truncateText(string(p), 300)))
	}
	return len(p), nil
}

// logCounts is a reading of the meter.
type logCounts struct {
	bytes, lines int64
	levels       map[string]int64
	outcomes     map[string]int64
}

func (m *logMeter) counts() logCounts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return logCounts{bytes: m.size, lines: m.lines, levels: maps.Clone(m.levels), outcomes: maps.Clone(m.outcomes)}
}

// samples returns the first lines that were not at INFO level.
func (m *logMeter) samples() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.notable...)
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
