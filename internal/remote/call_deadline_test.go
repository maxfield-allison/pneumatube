package remote_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestTheClientsHandlerLearnsWhetherACallRanOutOfTimeOrItsScriptEnded(t *testing.T) {
	tests := []struct {
		name   string
		limits runner.Limits
		want   error
	}{
		{"the call's time limit", runner.Limits{CallTimeout: 300 * time.Millisecond}, guidance.ErrCallDeadline},
		{"the script's wall_time", runner.Limits{WallTime: time.Second, CallTimeout: 20 * time.Second}, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))
			causes := make(chan error, 1)

			_, err := client.Execute(context.Background(), runner.Request{
				Language: runner.TypeScript, Code: `return await hang({});`, Functions: []string{"hang"}, Limits: tt.limits,
				Handler: func(ctx context.Context, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
					<-ctx.Done()
					causes <- context.Cause(ctx)
					return nil, ctx.Err()
				},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			select {
			case got := <-causes:
				if !errors.Is(got, tt.want) {
					t.Errorf("cause = %v, want %v", got, tt.want)
				}
			case <-time.After(waitLimit):
				t.Fatal("the call was never stopped")
			}
		})
	}
}
