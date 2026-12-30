package fakemcp

import (
	"bytes"
	"io"
	"net/http"
	"sync/atomic"
)

// DropToolCalls wraps h so that the first n tools/call requests lose their connection before any
// answer is sent, as a request that meets an upstream at the moment it dies does. Every other
// request, and every tools/call after the first n, reaches h. The returned counter holds how many
// tools/call requests were dropped so far.
func DropToolCalls(h http.Handler, n int64) (http.Handler, *atomic.Int64) {
	dropped := new(atomic.Int64)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && isToolCall(r) && claim(dropped, n) {
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close() // the peer is gone either way
				}
			}
			return
		}
		h.ServeHTTP(w, r)
	}), dropped
}

// claim takes one of the n drops, and reports whether one was left.
func claim(dropped *atomic.Int64, n int64) bool {
	for {
		taken := dropped.Load()
		if taken >= n {
			return false
		}
		if dropped.CompareAndSwap(taken, taken+1) {
			return true
		}
	}
}

// isToolCall reports whether the request carries a tools/call message. It reads the body and puts
// it back.
func isToolCall(r *http.Request) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return bytes.Contains(body, []byte(`"method":"tools/call"`))
}
