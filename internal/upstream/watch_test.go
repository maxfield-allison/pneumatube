package upstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// changeWait bounds how long a test waits for the upstream's notification to arrive.
const changeWait = 15 * time.Second

// watchedUpstream is the fake with a client that counts its tool-list-changed notifications.
type watchedUpstream struct {
	fake   *fakemcp.Fake
	client *upstream.Client
	count  *atomic.Int64
	// changed receives a signal for each notification, up to a buffer of 1024.
	changed chan struct{}
}

// watched starts the fake and a client that counts the upstream's tool-list-changed notifications.
func watched(t *testing.T, mutate func(*upstream.Options)) watchedUpstream {
	t.Helper()
	fake := fakemcp.New(fakemcp.Options{})
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	var count atomic.Int64
	changed := make(chan struct{}, 1024)
	opts := upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 5 * time.Second, CallTimeout: 5 * time.Second,
		OnToolsChanged: func() {
			count.Add(1)
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	c, err := upstream.Connect(context.Background(), opts)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() }) // best effort: the test server may already be gone
	return watchedUpstream{fake: fake, client: c, count: &count, changed: changed}
}

func waitForChange(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	select {
	case <-changed:
	case <-time.After(changeWait):
		t.Fatalf("no tool-list-changed notification within %s", changeWait)
	}
}

func toolNames(t *testing.T, c *upstream.Client) string {
	t.Helper()
	tools, _, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return strings.Join(names, ",")
}

func TestAnAddedToolIsReportedAsAChangeAndShowsInTheNextList(t *testing.T) {
	w := watched(t, nil)
	if strings.Contains(toolNames(t, w.client), "fresh_tool") {
		t.Fatal("fresh_tool is listed before it was added")
	}

	w.fake.AddTextTool("fresh_tool", "A tool added while the client is connected.")
	waitForChange(t, w.changed)

	if got := toolNames(t, w.client); !strings.Contains(got, "fresh_tool") {
		t.Fatalf("tools after the notification = %q, want fresh_tool among them", got)
	}
}

func TestARemovedToolIsReportedAsAChange(t *testing.T) {
	w := watched(t, nil)

	w.fake.RemoveTool("echo")
	waitForChange(t, w.changed)

	if got := toolNames(t, w.client); strings.Contains(got, "echo,") || strings.HasSuffix(got, ",echo") {
		t.Fatalf("tools after the notification = %q, want echo gone", got)
	}
}

func TestTheWatchOutlivesTheResponseSizeLimit(t *testing.T) {
	// Each notification is about 70 bytes, so 60 of them are far more than the limit below. A
	// total cap on the stream, as every ordinary response has, would have ended it after a dozen.
	w := watched(t, func(o *upstream.Options) { o.MaxResponseBytes = 2048 })

	for i := 0; i < 60; i++ {
		w.fake.AddTextTool(fmt.Sprintf("extra_%02d", i), "An extra tool.")
		waitForChange(t, w.changed)
	}

	if got := w.count.Load(); got != 60 {
		t.Fatalf("saw %d notifications, want 60 on one stream", got)
	}
}

func TestACallIsStillRefusedAtTheResponseSizeLimitWhileWatching(t *testing.T) {
	w := watched(t, func(o *upstream.Options) { o.MaxResponseBytes = 2048 })
	args := fmt.Sprintf(`{"text":%q}`, strings.Repeat("x", 4000))

	_, err := w.client.CallTool(context.Background(), "echo", json.RawMessage(args))

	if !errors.Is(err, upstream.ErrTooLarge) {
		t.Fatalf("CallTool = %v, want ErrTooLarge for a 4000-byte answer under a 2048-byte limit", err)
	}
}

func TestAnOversizedEventOnTheWatchEndsTheWatchInsteadOfFillingMemory(t *testing.T) {
	fake := fakemcp.New(fakemcp.Options{})
	h := fake.Handler()
	// The upstream answers the event stream with one event that never ends: 1 MiB of data and no
	// blank line to close it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: "+strings.Repeat("x", 1<<20)) // the client hangs up; the error is not the test's concern
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	logs := &syncBuffer{}
	c, err := upstream.Connect(context.Background(), upstream.Options{
		Name: "fake", URL: srv.URL, ConnectTimeout: 5 * time.Second, CallTimeout: 5 * time.Second,
		Logger:         slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		OnToolsChanged: func() {},
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() }) // best effort: the test server may already be gone

	deadline := time.Now().Add(changeWait)
	for !strings.Contains(logs.String(), "the watch on the upstream's tool list ended") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	if !strings.Contains(logs.String(), "the watch on the upstream's tool list ended") {
		t.Fatalf("the watch did not end on a 1 MiB event; log:\n%s", logs.String())
	}
}

func TestClosingTheClientStopsTheWatch(t *testing.T) {
	w := watched(t, nil)
	w.fake.AddTextTool("before_close", "Added before the client closes.")
	waitForChange(t, w.changed)

	if err := w.client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	seen := w.count.Load()
	w.fake.AddTextTool("after_close", "Added after the client closed.")
	time.Sleep(300 * time.Millisecond)

	if got := w.count.Load(); got != seen {
		t.Fatalf("notifications grew from %d to %d after Close, want the watch stopped", seen, got)
	}
}

// syncBuffer is a log sink that the watch goroutine and the test both touch.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
