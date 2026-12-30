package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/audit"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const auditUsage = `Usage: pneumatube audit --replay trace.json [--timeout 10s] <script-file>
       pneumatube audit --samples <directory> [--timeout 10s]

Replays the script against a recording made with "pneumatube run --record" and checks whether
each result value, or its parts, matches what the calls returned. A match cannot establish how
the script obtained the value. The report also counts placeholder text such as "undefined",
which can come from a missing value or occur in the upstream data.
With --samples it audits every sample that "pneumatube serve" kept in the directory (see the
samples section of the configuration) and adds totals.
The replay needs no upstream, credentials or network. The report names values from the result,
so handle it as you handle the recording.
Exit status: 0 when the report shows no placeholder text, 1 when it shows some, or when a
script failed or left its recording, 2 on a usage error or an unreadable input file, 3 when
scripts cannot run (for example Deno or the Python runner is missing, run make tools).

`

// auditCommand implements `pneumatube audit`.
func auditCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, auditUsage); fs.PrintDefaults() }
	replayPath := fs.String("replay", "", "the recording of the script's calls")
	samplesDir := fs.String("samples", "", "a directory of samples kept by serve")
	timeout := fs.Duration("timeout", runner.DefaultWallTime, "wall-clock limit for each script")
	var files []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return exitOK
			}
			return exitUsage
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		files, rest = append(files, rest[0]), rest[1:]
	}
	switch {
	case *timeout <= 0:
	case *samplesDir != "" && *replayPath == "" && len(files) == 0:
		return auditSamples(ctx, *samplesDir, *timeout, stdout, stderr)
	case *samplesDir == "" && *replayPath != "" && len(files) == 1:
		return auditRecording(ctx, *replayPath, files[0], *timeout, stdout, stderr)
	}
	fmt.Fprint(stderr, auditUsage)
	return exitUsage
}

// auditRecording audits one script against one recording.
func auditRecording(ctx context.Context, replayPath, scriptPath string, timeout time.Duration, stdout, stderr io.Writer) int {
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the script: %v\n", err)
		return exitUsage
	}
	trace, err := recording.Load(replayPath)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the recording: %v\n", err)
		return exitUsage
	}
	report, code, err := auditOne(ctx, trace, string(script), timeout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return code
	}
	if !writeAudit(report, stdout, stderr) {
		return exitScriptFailed
	}
	if len(report.Placeholders) > 0 {
		return exitScriptFailed
	}
	return exitOK
}

func writeAudit(report any, stdout, stderr io.Writer) bool {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(stderr, "pneumatube: writing the audit report: %v\n", err)
		return false
	}
	return true
}

// auditOne replays the script against the recording and audits its result. A script that fails,
// or whose calls differ from the recording, has no result to audit: the error says why and code
// is the exit code it stands for.
func auditOne(ctx context.Context, trace *recording.Trace, script string, timeout time.Duration, stderr io.Writer) (report *audit.Report, code int, err error) {
	replay := recording.NewReplay(trace)
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	sup, err := newLocalSupervisor(trace.Language, logger)
	if err != nil {
		return nil, exitCannotRun, fmt.Errorf("cannot start the sandbox: %w", err)
	}
	defer func() {
		if cerr := sup.Close(); cerr != nil && err == nil {
			report, code, err = nil, exitCannotRun, fmt.Errorf("closing the sandbox: %w", cerr)
		}
	}()
	res, err := sup.Execute(ctx, replay.Request(script, runner.Limits{WallTime: timeout}))
	if err != nil {
		if errors.Is(err, runner.ErrInvalidRequest) {
			return nil, exitUsage, err
		}
		return nil, exitCannotRun, err
	}
	if cerr := replay.Check(res); cerr != nil {
		return nil, exitScriptFailed, fmt.Errorf("the script left the recording: %w", cerr)
	}
	if !res.OK {
		if res.Error != nil {
			return nil, exitScriptFailed, fmt.Errorf("the script failed: %s: %s", res.Error.Type, res.Error.Message)
		}
		return nil, exitScriptFailed, errors.New("the script failed")
	}
	report, err = audit.New(trace, res.Value, res.ResultTruncated)
	if err != nil {
		return nil, exitScriptFailed, fmt.Errorf("audit failed: %w", err)
	}
	return report, exitOK, nil
}

// samplesReport is the version 1 report of `pneumatube audit --samples`.
type samplesReport struct {
	Version int            `json:"version"`
	Samples []sampleAudit  `json:"samples"`
	Totals  samplesSummary `json:"totals"`
}

// sampleAudit is one sample: its report, or the reason it has none.
type sampleAudit struct {
	Name   string        `json:"name"`
	Report *audit.Report `json:"report"`
	Error  string        `json:"error,omitempty"`
}

// samplesSummary totals the samples that were audited.
type samplesSummary struct {
	Samples int `json:"samples"`
	Audited int `json:"audited"`
	Failed  int `json:"failed"`
	// WithPlaceholders counts audited samples whose result holds placeholder text.
	WithPlaceholders int          `json:"with_placeholders"`
	UpstreamBytes    int          `json:"upstream_bytes"`
	ResultBytes      int          `json:"result_bytes"`
	Values           audit.Values `json:"values"`
}

// sourceExtensions are the script files a sample can have beside its recording.
var sourceExtensions = map[runner.Language]string{runner.TypeScript: ".ts", runner.JavaScript: ".js", runner.Python: ".py"}

// maxAuditedSamples bounds one run. serve keeps at most 1000 samples in a directory.
const maxAuditedSamples = 1000

// auditSamples audits every recording in dir that has its script beside it, in name order, which
// is the order serve took them.
func auditSamples(ctx context.Context, dir string, timeout time.Duration, stdout, stderr io.Writer) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the samples directory: %v\n", err)
		return exitUsage
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok && entry.Type().IsRegular() {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) > maxAuditedSamples {
		fmt.Fprintf(stderr, "pneumatube: the directory holds %d recordings; the limit is %d\n", len(names), maxAuditedSamples)
		return exitUsage
	}
	report := samplesReport{Version: 1, Samples: []sampleAudit{}}
	for _, name := range names {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "pneumatube: interrupted")
			return exitScriptFailed
		}
		one := sampleAudit{Name: name}
		var code int
		one.Report, code, err = auditSample(ctx, filepath.Join(dir, name), timeout, stderr)
		if code == exitCannotRun {
			fmt.Fprintf(stderr, "pneumatube: %v\n", err)
			return code
		}
		report.Totals.add(one.Report)
		if err != nil {
			one.Error = err.Error()
		}
		report.Samples = append(report.Samples, one)
	}
	if !writeAudit(report, stdout, stderr) {
		return exitScriptFailed
	}
	if report.Totals.Failed > 0 || report.Totals.WithPlaceholders > 0 {
		return exitScriptFailed
	}
	return exitOK
}

// auditSample audits the sample whose files start with base.
func auditSample(ctx context.Context, base string, timeout time.Duration, stderr io.Writer) (*audit.Report, int, error) {
	trace, err := recording.Load(base + ".json")
	if err != nil {
		return nil, exitScriptFailed, fmt.Errorf("reading the recording: %w", err)
	}
	script, err := os.ReadFile(base + sourceExtensions[trace.Language])
	if err != nil {
		return nil, exitScriptFailed, fmt.Errorf("reading the script: %w", err)
	}
	return auditOne(ctx, trace, string(script), timeout, stderr)
}

func (t *samplesSummary) add(report *audit.Report) {
	t.Samples++
	if report == nil {
		t.Failed++
		return
	}
	t.Audited++
	if len(report.Placeholders) > 0 {
		t.WithPlaceholders++
	}
	t.UpstreamBytes += report.UpstreamBytes
	t.ResultBytes += report.ResultBytes
	t.Values.Total += report.Values.Total
	t.Values.Copied += report.Values.Copied
	t.Values.Composed += report.Values.Composed
	t.Values.Derived += report.Values.Derived
	t.Values.WithPlaceholder += report.Values.WithPlaceholder
}
