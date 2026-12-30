// Package preview reports a read prefix and first write intent from local evidence.
package preview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const policyVersion = "fixture-only-v3"

var (
	errWriteBoundary = errors.New("reached the fixture write boundary")
	// ErrScript means the runner failed or refused a call before it could establish a preview.
	ErrScript = errors.New("script did not reach a valid preview boundary")
)

// Read records a fixture observation without exposing the input or result.
type Read struct {
	Order        int    `json:"order"`
	Name         string `json:"name"`
	ArgsSHA256   string `json:"args_sha256"`
	ResultSHA256 string `json:"result_sha256"`
}

// Intent records the first requested write with the arguments seen by the runner.
type Intent struct {
	Order int             `json:"order"`
	Name  string          `json:"name"`
	Args  json.RawMessage `json:"args"`
}

// Report contains a local preview observation. Its digest carries no authority.
type Report struct {
	Session        string  `json:"session"`
	Policy         string  `json:"policy"`
	Reads          []Read  `json:"reads"`
	Intent         *Intent `json:"intent"`
	Continuation   string  `json:"continuation"`
	WritesExecuted int     `json:"writes_executed"`
	Authority      string  `json:"authority"`
	Digest         string  `json:"digest"`
}

// Run executes TypeScript on the local supervisor with fixture functions only.
// If ctx ends during execution, Run returns the context error without a report.
func Run(ctx context.Context, sandbox *runner.Supervisor, session string, script Script) (Report, error) {
	if strings.TrimSpace(session) == "" || !utf8.ValidString(session) {
		return Report{}, errors.New("preview requires a non-empty UTF-8 session ID")
	}
	if script.code == "" {
		return Report{}, errors.New("preview requires a validated script")
	}
	fixture := script.fixture
	readNames := slices.Sorted(maps.Keys(fixture.reads))
	functions := slices.Concat(readNames, fixture.writes)
	// The supervisor's FIFO gate makes the first write boundary independent of goroutine scheduling.
	limits := (runner.Limits{MaxParallelCalls: 1}).WithDefaults()
	report := Report{
		Session: session, Policy: policyVersion, Reads: []Read{}, Continuation: "complete", Authority: "none",
	}
	runCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	request := runner.Request{
		Language: runner.TypeScript, Code: script.code, Functions: functions, Limits: limits,
		Handler: func(callCtx context.Context, order int, name string, args json.RawMessage) (json.RawMessage, error) {
			if report.Intent == nil {
				if result, ok := fixture.reads[name]; ok {
					report.Reads = append(report.Reads, Read{order, name, digest(args), digest(result)})
					return result, nil
				}
				report.Intent = &Intent{Order: order, Name: name, Args: args}
				report.Continuation = "unknown"
				stop(errWriteBoundary)
			}
			// Wait for the supervisor to end the script before returning. An ordinary tool
			// error would let a catch block continue with evidence the preview cannot trust.
			<-callCtx.Done()
			return nil, errWriteBoundary
		},
	}
	result, err := sandbox.Execute(runCtx, request)
	// Only the parent can cancel the preview. The first proposed write stops
	// the child context on purpose and still needs full boundary validation.
	if contextErr := ctx.Err(); contextErr != nil {
		return Report{}, contextErr
	}
	if err != nil {
		return Report{}, fmt.Errorf("running the preview sandbox: %w", err)
	}
	if resultErr := checkResult(result, report, context.Cause(runCtx)); resultErr != nil {
		return Report{}, resultErr
	}
	// Bind the exact source bytes and the policy, including the effective runner limits and the
	// classification of fixture functions. The report binds the ordered read and write prefix.
	bound, err := json.Marshal(struct {
		Report
		ScriptSHA256 string          `json:"script_sha256"`
		ReadsAllowed []string        `json:"reads_allowed"`
		WriteNames   []string        `json:"write_names"`
		Language     runner.Language `json:"language"`
		Limits       runner.Limits   `json:"limits"`
	}{report, digest([]byte(script.source)), readNames, fixture.writes, request.Language, limits})
	if err != nil {
		return Report{}, fmt.Errorf("encoding the preview digest input: %w", err)
	}
	report.Digest = digest(bound)
	return report, nil
}

func checkResult(result runner.Result, report Report, cause error) error {
	if report.Intent == nil {
		if !result.OK || result.OmittedCalls != 0 {
			return ErrScript
		}
	} else if !errors.Is(cause, errWriteBoundary) || !result.CanceledByCaller() {
		// Runtime diagnostics describe generated code and may contain fixture values.
		return ErrScript
	}

	readCount := 0
	confirmedBoundary := report.Intent == nil
	for _, call := range result.Calls {
		if report.Intent != nil && call.Seq == report.Intent.Order {
			confirmedBoundary = call.Outcome == runner.OutcomeInterrupted
			break
		}
		if call.Outcome != runner.OutcomeOK {
			return fmt.Errorf("%w: a call before the boundary failed or was refused", ErrScript)
		}
		readCount++
	}
	if readCount != len(report.Reads) || !confirmedBoundary || result.IgnoredLines != 0 {
		return fmt.Errorf("%w: the runner did not confirm the observed call prefix", ErrScript)
	}
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
