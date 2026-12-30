package remote_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestHandlerGetsTheSameCallNumbersLocallyAndThroughTheService(t *testing.T) {
	sup := newSupervisor(t)
	addr := startService(t, sup, remote.ServiceConfig{})
	executors := map[string]runner.Executor{"local process": sup, "runner service": newClient(t, addr)}
	for name, exec := range executors {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			req := runner.Request{
				Language: runner.TypeScript, Functions: []string{"first", "second"},
				Code: `await first({}); await second({}); await first({}); return 1;`,
				Handler: func(_ context.Context, seq int, name string, _ json.RawMessage) (json.RawMessage, error) {
					mu.Lock()
					defer mu.Unlock()
					seen = append(seen, fmt.Sprintf("%d:%s", seq, name))
					return json.RawMessage("null"), nil
				},
			}

			res, err := exec.Execute(t.Context(), req)

			if err != nil || !res.OK {
				t.Fatalf("Execute: ok=%v err=%v error=%+v", res.OK, err, res.Error)
			}
			slices.Sort(seen)
			if got := fmt.Sprint(seen); got != "[1:first 2:second 3:first]" {
				t.Errorf("the handler saw %s, want the calls numbered 1 to 3 in script order", got)
			}
			if len(res.Calls) != 3 || res.Calls[0].Seq != 1 || res.Calls[1].Seq != 2 || res.Calls[2].Seq != 3 {
				t.Errorf("summary = %+v, want the same numbers 1, 2 and 3", res.Calls)
			}
		})
	}
}
