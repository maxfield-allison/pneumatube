package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// FuzzLineReader checks the frame bound: whatever the peer sends, the reader returns lines no
// longer than the bound, fails with errFrameTooLarge instead of buffering more, and ends.
func FuzzLineReader(f *testing.F) {
	for _, seed := range lineSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxBytes = 100
		lr := newLineReader(bytes.NewReader(data), maxBytes)
		for range len(data) + 1 {
			line, err := lr.next()
			if err != nil {
				return
			}
			if len(line) > maxBytes {
				t.Fatalf("returned a line of %d bytes; the bound is %d", len(line), maxBytes)
			}
		}
		t.Fatalf("reader returned lines beyond the %d bytes it was given", len(data))
	})
}

// FuzzServiceRequest feeds an arbitrary first frame through the checks a service makes before it
// runs anything. An accepted request must have limits the service can serve: none negative, and
// the largest final frame they could produce within the service's bound.
func FuzzServiceRequest(f *testing.F) {
	for _, seed := range requestSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		svc := &Service{maxFrame: DefaultMaxFrameBytes, ceilings: toWire(DefaultCeilings())}
		var req clientFrame
		if json.Unmarshal(data, &req) != nil {
			return
		}
		got, err := svc.buildRequest(req)
		if err != nil {
			return
		}
		lim := got.Limits.WithDefaults()
		for name, v := range map[string]int{
			"max_calls": lim.MaxCalls, "max_parallel_calls": lim.MaxParallelCalls, "max_code_bytes": lim.MaxCodeBytes,
			"max_result_bytes": lim.MaxResultBytes, "max_log_bytes": lim.MaxLogBytes, "max_heap_mib": lim.MaxHeapMiB,
		} {
			if v <= 0 {
				t.Fatalf("accepted request with %s = %d after defaults", name, v)
			}
		}
		if lim.MaxResultBytes > svc.maxFrame || lim.MaxLogBytes > svc.maxFrame {
			t.Fatalf("accepted result limit %d and log limit %d for a frame bound of %d", lim.MaxResultBytes, lim.MaxLogBytes, svc.maxFrame)
		}
		if lim.WallTime <= 0 || lim.CallTimeout <= 0 {
			t.Fatalf("accepted a non-positive time limit: wall %s, call %s", lim.WallTime, lim.CallTimeout)
		}
		// The executor's own checks run on the same request and must not panic on it either.
		_, _, _ = runner.Precheck(got)
	})
}

// FuzzClientSession plays a hostile runner service against the client's frame loop. Whatever it
// sends, the client ends, the handler runs only for functions the request named, and never more
// often than the call limit.
func FuzzClientSession(f *testing.F) {
	for _, seed := range sessionSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxCalls = 3
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		client, server := net.Pipe()
		defer closeQuietly(client)
		go func() { _, _ = io.Copy(io.Discard, server) }() // drain the answers the client writes
		defer closeQuietly(server)

		var invoked atomic.Int64
		var badName atomic.Value
		req := runner.Request{
			Language: runner.TypeScript, Functions: []string{"get_count"},
			Limits: runner.Limits{MaxCalls: maxCalls},
			Handler: func(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
				invoked.Add(1)
				if name != "get_count" {
					badName.Store(name)
				}
				return json.RawMessage(`{"n":42}`), nil
			},
		}
		s := newClientSession(ctx, &frameWriter{conn: client}, req, req.Limits.WithDefaults())
		res, err := s.read(ctx, newLineReader(bytes.NewReader(data), 1<<16))
		s.cancelAll()
		s.calls.Wait()

		if name := badName.Load(); name != nil {
			t.Fatalf("handler ran for %q, which the request did not name", name)
		}
		if n := invoked.Load(); n > maxCalls {
			t.Fatalf("handler ran %d times; the call limit is %d", n, maxCalls)
		}
		if err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrUnavailable) && !errors.Is(err, runner.ErrInvalidRequest) {
			t.Fatalf("unexpected error kind: %v", err)
		}
		if err == nil && res.Logs == nil {
			t.Fatalf("result has nil logs; a result that crossed the wire must match a local one")
		}
	})
}

func lineSeeds() []string {
	return []string{
		"{\"a\":1}\n{\"b\":2}\r\n",
		"",
		"\n",
		"no newline at the end",
		strings.Repeat("x", 100) + "\n",
		strings.Repeat("x", 101) + "\n",
		strings.Repeat("x", 1<<17),               // far past the bound, no newline: the length-prefix case
		strings.Repeat("x", 99) + "\r\n" + "y\n", // CRLF at the bound
		"\x00\x00\x00\xff\xfe\n",                 // NUL bytes and invalid UTF-8
		strings.Repeat("{", 5000) + "\n",         // deep nesting
		"{\"t\":\"ping\"}\n{\"t\":\"ping\"}\n",
	}
}

func requestSeeds() []string {
	return []string{
		`{"t":"execute","v":1,"language":"typescript","code":"return 1","functions":["get_count"],"limits":{"wall_time_ms":10000,"call_timeout_ms":5000,"max_calls":50,"max_parallel_calls":8,"max_code_bytes":65536,"max_result_bytes":32768,"max_log_bytes":16384,"max_heap_mib":256}}`,
		`{"t":"execute","v":1,"language":"python","code":"1"}`,
		`{"t":"ping"}`,
		`{"t":"execute","v":2,"language":"typescript","code":""}`,
		`{"t":"execute","v":1,"language":"typescript","limits":{"max_result_bytes":4611686018427387904}}`,
		`{"t":"execute","v":1,"language":"typescript","limits":{"max_result_bytes":4611686018427387904,"max_log_bytes":4611686018427387904}}`,
		`{"t":"execute","v":1,"language":"typescript","limits":{"max_log_bytes":9223372036854775807}}`,
		`{"t":"execute","v":1,"language":"typescript","limits":{"wall_time_ms":9223372036854775807,"call_timeout_ms":9223372036854775807}}`,
		`{"t":"execute","v":1,"language":"typescript","limits":{"max_calls":-1}}`,
		`{"t":"execute","v":1,"language":"typescript","functions":["a","a"]}`,
		`{"t":"execute","v":1,"language":"typescript","functions":["__proto__","A b",""]}`,
		`{"t":"execute","v":1,"v":2,"language":"python","language":"typescript"}`,
		"{\"t\":\"execute\",\"v\":1,\"language\":\"typescript\",\"code\":\"\xff\\u0000\"}",
		`{"t":"execute","v":1e999}`,
		`null`,
		`[]`,
	}
}

func sessionSeeds() []string {
	call := `{"t":"call","id":1,"seq":1,"name":"get_count","args":{}}` + "\n"
	return []string{
		call + `{"t":"done","result":{"ok":true,"result":42,"logs":[],"calls":[]}}` + "\n",
		call + call + call + call + call + `{"t":"done","result":null}` + "\n",
		`{"t":"call","id":1,"name":"not_allowed","args":{}}` + "\n" + `{"t":"cancel","id":1}` + "\n",
		`{"t":"call","id":-1,"seq":-5,"name":"get_count","args":[1,2]}` + "\n" + `{"t":"cancel","id":-1}` + "\n",
		`{"t":"failed","code":"busy","message":"all slots in use"}` + "\n",
		`{"t":"failed","code":"invalid_request","message":"no"}` + "\n",
		`{"t":"failed"}` + "\n",
		`{"t":"done","result":{"ok":false,"error":{"type":"x","message":"y","line":-3},"calls":[{"seq":99}]}}` + "\n",
		`{"t":"unknown"}` + "\n",
		"not json\n",
		strings.Repeat("x", 1<<17),
		strings.Repeat("[", 5000) + "\n",
		"{\"t\":\"call\",\"id\":1,\"name\":\"get_count\",\"args\":\"\xff\x00\"}\n",
		`{"t":"call","id":1,"id":2,"t":"done","name":"get_count"}` + "\n",
	}
}
