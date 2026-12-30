package recording_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

func TestVersionOneReplaysAnErrorMessageWithoutItsLiveGuidance(t *testing.T) {
	const message = "the test upstream is unavailable"
	liveInfo := guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 700}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "recording.json")
	capture, err := recording.NewCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(capture.Close)
	executor := singleFailedCallExecutor{}
	request := runner.Request{
		Code: "return await list_records({})", Language: runner.TypeScript, Functions: []string{"list_records"},
		Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
			return nil, guidance.Wrap(errors.New(message), liveInfo)
		},
	}
	live, err := capture.Wrap(executor).Execute(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(live.Calls) != 1 || live.Calls[0].Info != liveInfo {
		t.Fatalf("live calls = %+v, want one failed call with guidance %+v", live.Calls, liveInfo)
	}
	if err := capture.Publish(); err != nil {
		t.Fatal(err)
	}
	trace, err := recording.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if trace.Version != 1 || len(trace.Calls) != 1 || string(trace.Calls[0].Error) != `"the test upstream is unavailable"` {
		t.Fatalf("want one version 1 call with the error stored as a JSON string, got %+v", trace)
	}
	replay := recording.NewReplay(trace)

	result, err := executor.Execute(ctx, replay.Request(request.Code, request.Limits))

	if err != nil {
		t.Fatal(err)
	}
	if err := replay.Check(result); err != nil {
		t.Fatal(err)
	}
	got := result.Calls[0]
	if got.Error != message || !got.IsZero() {
		t.Errorf("replayed error = %q with guidance %+v, want %q with no guidance", got.Error, got.Info, message)
	}
}

// singleFailedCallExecutor exercises the request handler and records the outcome
// the capture consumes without starting a sandbox.
type singleFailedCallExecutor struct{}

func (singleFailedCallExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	const tool = "list_records"
	_, err := req.Handler(ctx, 1, tool, json.RawMessage(`{}`))
	if err == nil {
		return runner.Result{}, errors.New("the test call should fail")
	}
	info, _ := guidance.Of(err)
	return runner.Result{
		Error: &runner.ErrorInfo{Type: "Error", Message: err.Error()},
		Calls: []runner.CallSummary{
			{Name: tool, Seq: 1, Outcome: runner.OutcomeError, Error: err.Error(), Info: info},
		},
	}, nil
}
