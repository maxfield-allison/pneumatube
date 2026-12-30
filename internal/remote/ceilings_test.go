package remote

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestServiceRefusesLimitsAboveEachOfItsCeilings(t *testing.T) {
	s, err := NewService(fixedExecutor{}, ServiceConfig{Ceilings: runner.Limits{
		WallTime: 10 * time.Second, CallTimeout: 5 * time.Second,
		MaxCalls: 50, MaxParallelCalls: 8, MaxCodeBytes: 65536,
		MaxResultBytes: 32768, MaxLogBytes: 16384, MaxHeapMiB: 256,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key   string
		value int
	}{
		{"wall_time_ms", 10000}, {"call_timeout_ms", 5000}, {"max_calls", 50},
		{"max_parallel_calls", 8}, {"max_code_bytes", 65536}, {"max_result_bytes", 32768},
		{"max_log_bytes", 16384}, {"max_heap_mib", 256},
	} {
		t.Run(tc.key, func(t *testing.T) {
			for _, limit := range []int{0, tc.value, tc.value + 1} {
				data, err := json.Marshal(map[string]int{tc.key: limit})
				if err != nil {
					t.Fatal(err)
				}
				var wire wireLimits
				if err = json.Unmarshal(data, &wire); err != nil {
					t.Fatal(err)
				}
				_, err = s.buildRequest(clientFrame{Version: 1, Language: runner.TypeScript, Limits: &wire})
				if limit <= tc.value && err != nil {
					t.Errorf("%s = %d should be accepted: %v", tc.key, limit, err)
				}
				if limit > tc.value && (err == nil || !strings.Contains(err.Error(), "limit "+tc.key+" (")) {
					t.Errorf("%s = %d should be refused with the limit named: %v", tc.key, limit, err)
				}
			}
		})
	}
}

func TestOmittedWireLimitsStillHaveToFitServiceCeilings(t *testing.T) {
	s, err := NewService(fixedExecutor{}, ServiceConfig{Ceilings: runner.Limits{MaxHeapMiB: 128}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.buildRequest(clientFrame{Version: 1, Language: runner.TypeScript})
	if err == nil || err.Error() != "limit max_heap_mib (256) exceeds the runner service ceiling of 128; adjust --max-heap-mib on the runner service" {
		t.Fatalf("omitted heap limit produced %v, want refusal for the default 256 MiB", err)
	}
}
