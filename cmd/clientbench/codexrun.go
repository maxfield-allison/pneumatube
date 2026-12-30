package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

// runCodex measures Codex through --codex-launcher, a program that runs it isolated from the user's files.
func runCodex(ctx context.Context, opts options, suites []suite, stderr io.Writer) error {
	versionArgs := []string{"--version"}
	if opts.codexNativeShell {
		versionArgs = append([]string{"--native-shell"}, versionArgs...)
	}
	clientVersion, err := versionOf(ctx, opts.codexLauncher, versionArgs...)
	if err != nil {
		return err
	}
	serverVersion, err := versionOf(ctx, opts.pneumatube, "version")
	if err != nil {
		return err
	}
	filename := "codex.json"
	if opts.codexNativeShell {
		filename = "codex-native-shell.json"
	}
	path := filepath.Join(opts.out, filename)
	results, err := openResults(path, clientbench.File{Client: "codex", ClientVersion: clientVersion, Pneumatube: serverVersion})
	if err != nil {
		return err
	}
	arm := claudeArm{binary: opts.codexLauncher, opts: opts}
	defer arm.stop()
	if err := arm.start(ctx, suites); err != nil {
		return err
	}
	cells, planned := plan(results, opts, suites)
	for n, cell := range cells {
		if results.Attempts >= planned+opts.extraRuns {
			return fmt.Errorf("stopping: %d client runs started, the cap for %d cells", results.Attempts, planned)
		}
		results.Attempts++
		run, err := arm.runCodexCell(ctx, results.Attempts, cell)
		if err != nil {
			return errors.Join(err, results.Save(path))
		}
		results.Put(run)
		if err := results.Save(path); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "%d/%d %s pad=%d tools+%d %s #%d: %s passed=%v in=%s calls=%s %s\n", n+1, len(cells), cell.Arm,
			cell.ChainPad, cell.ExtraTools, cell.Task, cell.Repeat, run.Outcome, run.Passed, show(run.InputTokens), show(run.ToolCalls), run.Error)
		if run.Outcome == clientbench.OutcomeSetupError {
			return fmt.Errorf("the run measured nothing: %s", run.Error)
		}
	}
	return nil
}

func (o options) codexArgs(model, prompt, serverURL string) []string {
	if o.codexNativeShell {
		return append([]string{"--native-shell"}, clientbench.CodexNativeShellArgs(model, prompt, serverURL)...)
	}
	return clientbench.CodexArgs(model, prompt, serverURL)
}

func show(n *int) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprint(*n)
}

func (a *claudeArm) runCodexCell(ctx context.Context, attempt int, cell clientbench.Cell) (clientbench.Run, error) {
	run := clientbench.Run{Cell: cell}
	size := upstreamSize{chainPad: cell.ChainPad, extraTools: cell.ExtraTools}
	url := a.servers[size].direct
	if clientbench.UsesPneumatube(cell.Arm) {
		url = a.servers[size].pneumatube
	}
	task := a.tasks[cell.ChainPad][cell.Task]
	word, err := marker()
	if err != nil {
		return run, err
	}
	run.Marker = word
	var rawPrefix string
	if a.opts.codexNativeShell {
		rawPrefix = "native-shell-"
	}
	run.Raw = filepath.Join("raw", fmt.Sprintf("%s%03d-%s-%s-%s-%s-%d.jsonl", rawPrefix, attempt, cell.Model, cell.Arm, size, cell.Task, cell.Repeat))
	rawPath := filepath.Join(a.opts.out, run.Raw)
	runCtx, cancel := context.WithTimeout(ctx, a.opts.timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, a.binary, a.opts.codexArgs(cell.Model, ask(word, task.Prompt), url)...) //nolint:gosec // the operator names the launcher; no shell
	var errText bytes.Buffer
	start := time.Now()
	runErr := capture(runCtx, cmd, rawPath, &errText)
	run.DurationSeconds = time.Since(start).Seconds()
	if ctx.Err() != nil {
		return run, ctx.Err()
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return run, fmt.Errorf("reading the raw output: %w", err)
	}
	parseErr := clientbench.ParseCodex(bytes.NewReader(raw), &run)
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		run.Outcome, run.Error = clientbench.OutcomeTimeout, "the run timed out"
	case parseErr != nil:
		run.Outcome = clientbench.OutcomeSetupError
		run.Error = fmt.Sprintf("%v; %v; %s", parseErr, runErr, tail(errText.String()))
	case *run.ToolCalls == 0:
		run.Error = "no MCP call was made"
	}
	clientbench.Score(&run, task)
	return run, nil
}

func tail(text string) string {
	const limit = 600
	text = strings.TrimSpace(text)
	return text[max(0, len(text)-limit):]
}
