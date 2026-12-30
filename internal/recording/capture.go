package recording

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Capture owns the staging file for one opt-in execution. The published file
// exists only after the trace has been validated and fully written.
type Capture struct {
	path string
	file *os.File

	trace *Trace
	err   error
}

// NewCapture checks the destination before any tool call can run.
func NewCapture(path string) (*Capture, error) {
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("recording path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pneumatube-recording-*")
	if err != nil {
		return nil, err
	}
	return &Capture{path: path, file: f}, nil
}

// Close removes the private staging file, whether or not the capture was published.
func (c *Capture) Close() {
	_ = c.file.Close()
	_ = os.Remove(c.file.Name())
}

// Wrap records the dispatched exchanges of the executor's one request.
func (c *Capture) Wrap(executor runner.Executor) runner.Executor {
	return captureExecutor{capture: c, executor: executor}
}

type captureExecutor struct {
	capture  *Capture
	executor runner.Executor
}

func (e captureExecutor) Execute(ctx context.Context, req runner.Request) (runner.Result, error) {
	var observed exchanges
	observed.calls = make(map[int]Call)
	handler := req.Handler
	req.Handler = func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		result, err := handler(ctx, seq, name, args)
		observed.add(seq, name, args, result)
		return result, err
	}
	result, err := e.executor.Execute(ctx, req)
	if err == nil && ctx.Err() == nil {
		e.capture.trace, e.capture.err = observed.finish(req, result)
	}
	return result, err
}

type exchanges struct {
	mu    sync.Mutex
	bytes int
	calls map[int]Call
	err   error
}

func (e *exchanges) add(seq int, name string, args, result json.RawMessage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return
	}
	e.bytes += len(name) + len(args) + len(result)
	if e.bytes > maxBytes || len(e.calls) >= maxCalls {
		e.err = fmt.Errorf("recording exceeds the size or call limit")
		return
	}
	if _, exists := e.calls[seq]; exists {
		e.err = fmt.Errorf("runner repeated call sequence %d", seq)
		return
	}
	e.calls[seq] = Call{Function: name, Arguments: bytes.Clone(args), Result: bytes.Clone(result)}
}

func (e *exchanges) finish(req runner.Request, result runner.Result) (*Trace, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return nil, e.err
	}
	if result.Error != nil {
		switch result.Error.Type {
		case runner.ErrTypeCanceled, runner.ErrTypeTimeout, runner.ErrTypeRunnerDied,
			runner.ErrTypeCodeTooLarge, runner.ErrTypeInvalidCode:
			return nil, fmt.Errorf("script ended with %s and cannot be recorded", result.Error.Type)
		}
	}
	if result.OmittedCalls != 0 || len(result.Calls) != len(e.calls) {
		return nil, fmt.Errorf("runner omitted or refused a call or the trace is incomplete")
	}
	trace := Trace{
		Version: 1, Language: req.Language, SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(req.Code))),
		Functions: append([]string{}, req.Functions...), Calls: make([]Call, 0, len(e.calls)),
	}
	for i, summary := range result.Calls {
		call, present := e.calls[i+1]
		if !present || summary.Seq != i+1 || call.Function != summary.Name {
			return nil, fmt.Errorf("incomplete recording at call %d", i+1)
		}
		switch summary.Outcome {
		case runner.OutcomeOK:
			if call.Result == nil {
				call.Result = json.RawMessage("null")
			}
		case runner.OutcomeError:
			call.Result = nil
			call.Error, _ = json.Marshal(summary.Error)
		default:
			return nil, fmt.Errorf("call %d ended with %s and cannot be replayed", i+1, summary.Outcome)
		}
		trace.Calls = append(trace.Calls, call)
	}
	if err := trace.validate(); err != nil {
		return nil, err
	}
	return &trace, nil
}

// Publish closes the completed trace and links it at its final name without
// replacing a file created by another process.
func (c *Capture) Publish() error {
	if c.err != nil {
		return c.err
	}
	if c.trace == nil {
		return fmt.Errorf("script did not produce a recording")
	}
	body, err := encodeJSON(c.trace)
	if err != nil {
		return err
	}
	if len(body) > maxBytes {
		return fmt.Errorf("recording exceeds %d bytes", maxBytes)
	}
	if _, err := c.file.Write(body); err != nil {
		return err
	}
	if err := c.file.Sync(); err != nil {
		return err
	}
	if err := c.file.Close(); err != nil {
		return err
	}
	return os.Link(c.file.Name(), c.path)
}
