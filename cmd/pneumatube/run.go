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
	"sort"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/recording"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const runUsage = `Usage: pneumatube run [--language typescript|javascript|python] [--timeout 10s] <script-file>
                      [--fixture tools.json | --config file.yaml [--profile name] | --replay trace.json]
                      [--record trace.json] [--runner host:port]

Runs the script in the sandbox and prints the result object as JSON on stdout.
--language is required unless --config or --replay supplies the language.
For standalone and fixture runs, --runner selects a runner service.
With --config, set runners.deno or runners.python in the file to use a runner service.
Exit status: 0 when the script succeeded, 1 when it failed, 2 on a usage error or
an unreadable input file, 3 when scripts cannot run (for example Deno or the Python
runner is missing, run make tools; or the runner service cannot be reached or is busy).

The fixture file maps each callable function name to the JSON value it returns.
Those names are the only functions the script can call, whatever arguments it passes.

With --config instead, the script's functions are the upstream's tools, named as "pneumatube
inspect" shows them, and each call goes to the upstream. The output is the reply the execute tool
would send a model, repair fields included, so an operator sees what a model sees. --profile
names the profile whose functions and limits apply (the default profile when omitted).
--language then defaults to the profile's default_language, and --timeout overrides its wall time.

--record captures completed call exchanges from a read-only profile or a fixture.
--replay uses a recording as the only call source. It uses the local sandbox and the
recorded language, and checks the function, arguments and order of each call.

`

// scriptOptions holds the parsed flags of the run command.
type scriptOptions struct {
	language runner.Language
	fixture  string
	timeout  time.Duration
	runner   string
	file     string
	record   string
	replay   string
	capture  *recording.Capture
	// config is the path of a configuration file, as an alternative to a fixture.
	config string
	// profile is the profile of the configuration to run in; empty means the default one.
	profile string
	// timeoutSet is true when --timeout was given, so that it can override the configuration.
	timeoutSet bool
}

// runScript implements `pneumatube run`.
func runScript(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code, done := parseRunFlags(args, stderr)
	if done {
		return code
	}
	script, err := os.ReadFile(opts.file)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: reading the script: %v\n", err)
		return exitUsage
	}
	if opts.record != "" {
		opts.capture, err = recording.NewCapture(opts.record)
		if err != nil {
			fmt.Fprintf(stderr, "pneumatube: --record: %v\n", err)
			return exitUsage
		}
		defer opts.capture.Close()
	}
	if opts.config != "" {
		return runWithConfig(ctx, opts, string(script), stdout, stderr)
	}
	return runInSandbox(ctx, opts, string(script), stdout, stderr)
}

func runInSandbox(ctx context.Context, opts scriptOptions, script string, stdout, stderr io.Writer) int {
	req, replay, err := localScriptRequest(opts, script)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitUsage
	}
	opts.language = req.Language
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	exec, release, code := openExecutor(opts, logger, stderr)
	if exec == nil {
		return code
	}
	defer func() {
		if cerr := release(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()

	if opts.capture != nil {
		exec = opts.capture.Wrap(exec)
	}
	res, err := exec.Execute(ctx, req)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		if errors.Is(err, runner.ErrInvalidRequest) {
			return exitUsage
		}
		return exitCannotRun
	}
	if replay != nil {
		if err := replay.Check(res); err != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", err)
			res.OK, res.Value = false, nil
			res.Error = &runner.ErrorInfo{Type: "replay_mismatch", Message: err.Error()}
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintf(stderr, "pneumatube: writing the result: %v\n", err)
		return exitCannotRun
	}
	if !publishRecording(opts.capture, stderr) {
		return exitCannotRun
	}
	if !res.OK {
		return exitScriptFailed
	}
	return exitOK
}

func localScriptRequest(opts scriptOptions, script string) (runner.Request, *recording.Replay, error) {
	limits := runner.Limits{WallTime: opts.timeout}
	if opts.replay != "" {
		trace, err := recording.Load(opts.replay)
		if err != nil {
			return runner.Request{}, nil, fmt.Errorf("reading the recording: %w", err)
		}
		if opts.language != "" && opts.language != trace.Language {
			return runner.Request{}, nil, fmt.Errorf("--language differs from the recording's %s language", trace.Language)
		}
		replay := recording.NewReplay(trace)
		request := replay.Request(script, limits)
		return request, replay, nil
	}
	canned, err := loadFixture(opts.fixture)
	if err != nil {
		return runner.Request{}, nil, err
	}
	return runner.Request{
		Language: opts.language, Code: script, Functions: fixtureNames(canned), Limits: limits, Handler: fixtureHandler(canned),
	}, nil, nil
}

func publishRecording(capture *recording.Capture, stderr io.Writer) bool {
	if capture == nil {
		return true
	}
	if err := capture.Publish(); err != nil {
		fmt.Fprintf(stderr, "pneumatube: --record: %v\n", err)
		return false
	}
	return true
}

// openExecutor returns the executor the command runs scripts with and a function that releases
// it: a runner service when --runner is set, a local runner process otherwise. When it returns a
// nil executor the command is over and code is its exit code.
func openExecutor(opts scriptOptions, logger *slog.Logger, stderr io.Writer) (exec runner.Executor, release func() error, code int) {
	if opts.runner != "" {
		key, err := config.ResolveRunnerSecret(nil)
		if err != nil {
			fmt.Fprintf(stderr, "pneumatube: --runner: %v\n", err)
			return nil, nil, exitUsage
		}
		client, err := remote.NewClient(remote.ClientConfig{Addr: opts.runner, Secret: key})
		if err != nil {
			fmt.Fprintf(stderr, "pneumatube: --runner: %v\n", err)
			return nil, nil, exitUsage
		}
		return client, func() error { return nil }, exitOK
	}
	sup, err := newLocalSupervisor(opts.language, logger)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: cannot start the sandbox: %v\n", err)
		return nil, nil, exitCannotRun
	}
	return sup, sup.Close, exitOK
}

// newLocalSupervisor starts the engine that runs the language, and only that one: a machine with
// Deno but no Python can still run TypeScript, and the reverse.
func newLocalSupervisor(language runner.Language, logger *slog.Logger) (*runner.Supervisor, error) {
	engine, ok := runner.EngineFor(language)
	if !ok {
		return nil, fmt.Errorf("no engine runs %q", language)
	}
	return runner.New(runner.Config{Engines: []runner.Engine{engine}, Logger: logger})
}

// parseRunFlags reads the flags of the run command. When done is true the command is over and
// code is its exit code. Flags may come before or after the script file.
func parseRunFlags(args []string, stderr io.Writer) (opts scriptOptions, code int, done bool) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, runUsage)
		fs.PrintDefaults()
	}
	language := fs.String("language", "", "script language: typescript, javascript or python")
	fs.StringVar(&opts.fixture, "fixture", "", "JSON file mapping function name to its canned result")
	fs.StringVar(&opts.record, "record", "", "write a new private call recording")
	fs.StringVar(&opts.replay, "replay", "", "replay a call recording in the local sandbox")
	fs.DurationVar(&opts.timeout, "timeout", runner.DefaultWallTime, "wall-clock limit for the script")
	fs.StringVar(&opts.config, "config", "", "YAML configuration file; the script's functions are the upstream's tools")
	fs.StringVar(&opts.profile, "profile", "", "with --config, the profile whose functions and limits apply (default: the default profile)")
	fs.StringVar(&opts.runner, "runner", "", "host:port of a runner service for standalone and fixture runs")

	var files []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return opts, exitOK, true
			}
			return opts, exitUsage, true
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		files, rest = append(files, rest[0]), rest[1:]
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	opts.timeoutSet = given["timeout"]
	languageFromInput := *language == "" && (opts.config != "" || opts.replay != "")
	_, knownLanguage := runner.EngineFor(runner.Language(*language))
	switch {
	case !languageFromInput && !knownLanguage:
		fmt.Fprintf(stderr, "pneumatube: --language must be typescript, javascript or python, got %q\n\n%s", *language, runUsage)
	case opts.config != "" && given["fixture"]:
		fmt.Fprintf(stderr, "pneumatube: --config and --fixture cannot be used together\n\n%s", runUsage)
	case opts.config != "" && given["runner"]:
		fmt.Fprintf(stderr, "pneumatube: --runner cannot be used with --config. Set runners.deno or runners.python in the file.\n\n%s", runUsage)
	case given["replay"] && (opts.config != "" || opts.fixture != "" || given["runner"] || opts.record != ""):
		fmt.Fprintf(stderr, "pneumatube: --replay cannot be combined with --config, --fixture, --runner or --record\n\n%s", runUsage)
	case opts.record != "" && opts.config == "" && opts.fixture == "":
		fmt.Fprintf(stderr, "pneumatube: --record requires --config or --fixture\n\n%s", runUsage)
	case opts.profile != "" && opts.config == "":
		fmt.Fprintf(stderr, "pneumatube: --profile needs --config\n\n%s", runUsage)
	case opts.timeout <= 0:
		fmt.Fprintf(stderr, "pneumatube: --timeout must be longer than zero\n\n%s", runUsage)
	case len(files) != 1:
		fmt.Fprintf(stderr, "pneumatube: expected one script file, got %d\n\n%s", len(files), runUsage)
	default:
		opts.language, opts.file = runner.Language(*language), files[0]
		return opts, exitOK, false
	}
	return opts, exitUsage, true
}

// loadFixture reads the fixture file. An empty path means no functions.
func loadFixture(path string) (map[string]json.RawMessage, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the fixture: %w", err)
	}
	var canned map[string]json.RawMessage
	if err := json.Unmarshal(data, &canned); err != nil {
		return nil, fmt.Errorf("the fixture must be a JSON object of function name to result: %w", err)
	}
	for name := range canned {
		if err := runner.ValidateFunctionName(name); err != nil {
			return nil, fmt.Errorf("the fixture: %w", err)
		}
	}
	return canned, nil
}

// fixtureNames lists the fixture's function names in a stable order.
func fixtureNames(canned map[string]json.RawMessage) []string {
	names := make([]string, 0, len(canned))
	for name := range canned {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// fixtureHandler answers each call with its canned result, whatever the arguments. A name that
// is not in the fixture gets an error the script can catch.
func fixtureHandler(canned map[string]json.RawMessage) runner.CallHandler {
	return func(_ context.Context, _ int, name string, _ json.RawMessage) (json.RawMessage, error) {
		result, ok := canned[name]
		if !ok {
			return nil, fmt.Errorf("function %s is not in the fixture", name)
		}
		return result, nil
	}
}
