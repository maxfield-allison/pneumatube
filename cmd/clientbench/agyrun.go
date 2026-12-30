package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/bench"
	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

const (
	agyKeyEnv  = "GEMINI_API_KEY"
	agyResults = "agy.json"
)

func (o options) agyArgs(args ...string) []string {
	if o.agyStandIn {
		return append([]string{"--stand-in"}, args...)
	}
	return args
}

func (o options) agyCellArgs(cell clientbench.Cell, prompt string) []string {
	return o.agyArgs("--arm", cell.Arm, "--pneumatube", o.pneumatube, "--chain-pad", strconv.Itoa(cell.ChainPad),
		"--extra-tools", strconv.Itoa(cell.ExtraTools), "--model="+cell.Model, "--prompt="+prompt)
}

func printAgy(opts options, suites []suite, stdout io.Writer) error {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	cells, _ := plan(&clientbench.File{}, opts, suites)
	for _, cell := range cells {
		argv := append([]string{"cmd/clientbench/agy-isolated.sh"}, opts.agyCellArgs(cell, taskForCell(suites, cell).Prompt)...)
		if err := enc.Encode(argv); err != nil {
			return fmt.Errorf("printing a command line: %w", err)
		}
	}
	return nil
}

func taskForCell(suites []suite, cell clientbench.Cell) bench.Task {
	for _, suite := range suites {
		if suite.pad == cell.ChainPad {
			for _, task := range suite.tasks {
				if task.ID == cell.Task {
					return task
				}
			}
		}
	}
	panic("the cell was not in the task suite")
}

// agyCleanupGrace bounds the launcher's own cleanup before it is killed.
const agyCleanupGrace = 6 * time.Minute

type agyLauncher struct {
	path, key string
}

func (a agyLauncher) invoke(ctx context.Context, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, a.path, args...) //nolint:gosec // operator-supplied launcher, no shell
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	// After SIGTERM the launcher removes its containers and volumes one Docker
	// call at a time, and each call can take most of a minute on a busy host.
	cmd.WaitDelay = agyCleanupGrace
	cmd.Env = []string{}
	for _, name := range []string{"PATH", "TMPDIR", "AGY_BIN", "AGY_FAKEMCP", "AGY_DENO", "AGY_BOX_SUFFIX", "AGY_BOX_IMAGE"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if a.key != "" {
		cmd.Env = append(cmd.Env, agyKeyEnv+"="+a.key)
	}
	var out, diagnostics bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	err = cmd.Run()
	return a.redact(out.Bytes()), a.redact(diagnostics.Bytes()), err
}

func (a agyLauncher) redact(data []byte) []byte {
	if a.key != "" {
		return bytes.ReplaceAll(data, []byte(a.key), []byte("[redacted]"))
	}
	return data
}

func runAgy(ctx context.Context, opts options, suites []suite, stderr io.Writer) error {
	launcher := agyLauncher{path: opts.agyLauncher}
	if !opts.agyStandIn {
		launcher.key = os.Getenv(agyKeyEnv)
		if launcher.key == "" {
			return errors.New("GEMINI_API_KEY is required in key mode, or use --agy-stand-in")
		}
	}
	versionCtx, cancel := context.WithTimeout(ctx, opts.timeout)
	version, diagnostics, err := launcher.invoke(versionCtx, opts.agyArgs("--version")...)
	cancel()
	if err != nil {
		return fmt.Errorf("asking the agy launcher for its version: %w %s", err, tail(string(diagnostics)))
	}
	serverVersion, err := versionOf(ctx, opts.pneumatube, "version")
	if err != nil {
		return err
	}
	path := filepath.Join(opts.out, agyResults)
	results, err := openResults(path, clientbench.File{
		Client: clientAgy, ClientVersion: strings.TrimSpace(string(version)), Pneumatube: serverVersion,
		StandIn: opts.agyStandIn,
	})
	if err != nil {
		return err
	}
	if results.StandIn != opts.agyStandIn {
		return errors.New("use separate --out directories for stand-in and key mode")
	}
	if err := os.MkdirAll(filepath.Join(opts.out, "raw"), 0o700); err != nil {
		return fmt.Errorf("making the Antigravity output directory: %w", err)
	}
	return runAgyCells(ctx, opts, suites, launcher, results, stderr)
}

func runAgyCells(ctx context.Context, opts options, suites []suite, launcher agyLauncher, results *clientbench.File, stderr io.Writer) error {
	path := filepath.Join(opts.out, agyResults)
	cells, planned := plan(results, opts, suites)
	for n, cell := range cells {
		if results.Attempts >= planned+opts.extraRuns {
			return fmt.Errorf("stopping: %d client runs started, the cap for %d cells", results.Attempts, planned)
		}
		results.Attempts++
		run, err := runAgyCell(ctx, opts, launcher, results.Attempts, cell, taskForCell(suites, cell))
		if err != nil {
			return errors.Join(err, results.Save(path))
		}
		results.Put(run)
		if err := results.Save(path); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "%d/%d %s pad=%d tools+%d %s #%d: %s passed=%v in=%s calls=%s %s\n",
			n+1, len(cells), cell.Arm, cell.ChainPad, cell.ExtraTools, cell.Task, cell.Repeat,
			run.Outcome, run.Passed, show(run.InputTokens), show(run.ToolCalls), run.Error)
		switch run.Outcome {
		case clientbench.OutcomeRateLimited:
			fmt.Fprintln(stderr, "Antigravity was rate limited. Rerun with the same --out to resume.")
			return nil
		case clientbench.OutcomeSetupError:
			return fmt.Errorf("the run measured nothing: %s", run.Error)
		}
	}
	return nil
}

func runAgyCell(ctx context.Context, opts options, launcher agyLauncher, attempt int, cell clientbench.Cell, task bench.Task) (clientbench.Run, error) {
	run := clientbench.Run{Cell: cell}
	word, err := marker()
	if err != nil {
		return run, err
	}
	run.Marker = word
	runCtx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	start := time.Now()
	raw, diagnostics, launchErr := launcher.invoke(runCtx, opts.agyCellArgs(cell, ask(word, task.Prompt))...)
	run.DurationSeconds = time.Since(start).Seconds()
	run.Raw = filepath.Join("raw", fmt.Sprintf("agy-%03d.json", attempt))
	if err := os.WriteFile(filepath.Join(opts.out, run.Raw), raw, 0o600); err != nil {
		return run, fmt.Errorf("writing the raw Antigravity output: %w", err)
	}
	if ctx.Err() != nil {
		return run, ctx.Err()
	}
	parseErr := clientbench.ParseAgy(raw, diagnostics, launchErr != nil, &run)
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		run.Outcome, run.Error = clientbench.OutcomeTimeout, "Antigravity turn exceeded --timeout"
	case parseErr != nil:
		run.Outcome, run.Error = clientbench.OutcomeSetupError, parseErr.Error()
	}
	clientbench.Score(&run, task)
	return run, nil
}
