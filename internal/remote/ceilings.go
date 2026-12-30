package remote

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	limitWallTime      = "wall_time_ms"
	limitCallTimeout   = "call_timeout_ms"
	limitCalls         = "max_calls"
	limitParallelCalls = "max_parallel_calls"
	limitCodeBytes     = "max_code_bytes"
	limitResultBytes   = "max_result_bytes"
	limitLogBytes      = "max_log_bytes"
	limitHeapMiB       = "max_heap_mib"
	limitFrameBytes    = "frame_bytes"
)

// DefaultCeilings bounds the execution limits that a peer may request.
func DefaultCeilings() runner.Limits {
	return runner.Limits{
		WallTime: 15 * time.Minute, CallTimeout: 5 * time.Minute,
		MaxCalls: 10000, MaxParallelCalls: runner.MaxParallelCallsLimit,
		MaxCodeBytes: 1 << 20, MaxHeapMiB: runner.DefaultMaxHeapMiB,
		MaxResultBytes: runner.MaxOutputLimitBytes, MaxLogBytes: runner.MaxOutputLimitBytes,
	}
}

func serviceCeilings(l runner.Limits) (wireLimits, error) {
	if l.WallTime < 0 || l.CallTimeout < 0 ||
		(l.WallTime > 0 && l.WallTime < time.Millisecond) ||
		(l.CallTimeout > 0 && l.CallTimeout < time.Millisecond) {
		return wireLimits{}, fmt.Errorf("runner time ceilings must be at least 1ms")
	}
	w := toWire(l)
	if err := checkWireLimits(w); err != nil {
		return wireLimits{}, fmt.Errorf("runner ceilings: %w", err)
	}
	// These also cap the runner's own frame buffers.
	if w.MaxResultBytes > runner.MaxOutputLimitBytes || w.MaxLogBytes > runner.MaxOutputLimitBytes {
		return wireLimits{}, fmt.Errorf("runner result and log ceilings must not exceed %d bytes", runner.MaxOutputLimitBytes)
	}
	defaults := toWire(DefaultCeilings())
	return wireLimits{
		WallTimeMS:       cmp.Or(w.WallTimeMS, defaults.WallTimeMS),
		CallTimeoutMS:    cmp.Or(w.CallTimeoutMS, defaults.CallTimeoutMS),
		MaxCalls:         cmp.Or(w.MaxCalls, defaults.MaxCalls),
		MaxParallelCalls: cmp.Or(w.MaxParallelCalls, defaults.MaxParallelCalls),
		MaxCodeBytes:     cmp.Or(w.MaxCodeBytes, defaults.MaxCodeBytes),
		MaxResultBytes:   cmp.Or(w.MaxResultBytes, defaults.MaxResultBytes),
		MaxLogBytes:      cmp.Or(w.MaxLogBytes, defaults.MaxLogBytes),
		MaxHeapMiB:       cmp.Or(w.MaxHeapMiB, defaults.MaxHeapMiB),
	}, nil
}

func checkCeilings(l, ceiling wireLimits) error {
	for _, field := range []struct {
		name       string
		value, max int64
	}{
		{limitWallTime, l.WallTimeMS, ceiling.WallTimeMS},
		{limitCallTimeout, l.CallTimeoutMS, ceiling.CallTimeoutMS},
		{limitCalls, int64(l.MaxCalls), int64(ceiling.MaxCalls)},
		{limitParallelCalls, int64(l.MaxParallelCalls), int64(ceiling.MaxParallelCalls)},
		{limitCodeBytes, int64(l.MaxCodeBytes), int64(ceiling.MaxCodeBytes)},
		{limitResultBytes, int64(l.MaxResultBytes), int64(ceiling.MaxResultBytes)},
		{limitLogBytes, int64(l.MaxLogBytes), int64(ceiling.MaxLogBytes)},
		{limitHeapMiB, int64(l.MaxHeapMiB), int64(ceiling.MaxHeapMiB)},
	} {
		if field.value > field.max {
			return &CeilingError{Limit: field.name, Requested: field.value, Maximum: field.max}
		}
	}
	return nil
}

// CeilingError is a structured refusal for a request above a service limit.
type CeilingError struct {
	Limit     string `json:"limit"`
	Requested int64  `json:"requested"`
	Maximum   int64  `json:"maximum"`
}

func (e *CeilingError) Error() string {
	flag := e.flag()
	if flag == "" {
		return "the runner service refused an execution limit"
	}
	return fmt.Sprintf("limit %s (%d) exceeds the runner service ceiling of %d; adjust --%s on the runner service", e.Limit, e.Requested, e.Maximum, flag)
}

func (e *CeilingError) flag() string {
	switch e.Limit {
	case limitWallTime, limitCallTimeout:
		return "max-" + strings.ReplaceAll(strings.TrimSuffix(e.Limit, "_ms"), "_", "-")
	case limitFrameBytes:
		return "max-frame-bytes"
	case limitCalls, limitParallelCalls, limitCodeBytes, limitResultBytes, limitLogBytes, limitHeapMiB:
		return strings.ReplaceAll(e.Limit, "_", "-")
	default:
		return ""
	}
}
