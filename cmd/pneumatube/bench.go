package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/maxfield-allison/pneumatube/internal/bench"
	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
	"github.com/maxfield-allison/pneumatube/internal/server"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

const benchUsage = `Usage: pneumatube bench --config <file> [--profile <name>] --endpoint <base-url> --model <name>[,<name>...] --tasks <file>
                        [--modes plain,code-typescript,code-javascript,code-python] [--repeat n]
                        [--max-rounds n] [--plain-max-tools n] [--timeout d] [--temperature t]
                        [--reasoning-effort none|minimal|low|medium|high]
                        [--api-key-env NAME | --api-key-file PATH] [--system-prompt-file PATH]
                        [--no-server-instructions]
                        [--input-price p --output-price p] [--out results.json]

Measures whether a model does better with plain tool calls or with code mode, and in which script
language. It asks the model, at an OpenAI-compatible chat-completions endpoint (POST
<base-url>/chat/completions, with tools and tool_calls, no streaming), each task of the task file
in each mode, and reports success, rounds and tokens. The upstream and the policy come from the
configuration, as for serve; --profile measures what a model connected to that profile would see
(its policy, hints and stub format), the default profile when omitted.

Modes: plain gives the model the upstream's visible tools as function tools and runs each call
against the upstream; code-typescript, code-javascript and code-python give it the
tools "serve" offers, with that language as the default. The server's initialize instructions
are added to the system prompt unless --no-server-instructions is set. By default every mode whose runner is
available runs. The built-in system prompts are short, differ only in what the tools are, and are
printed in the JSON results.

--reasoning-effort sends reasoning_effort with every request, for a model that reasons; "none"
asks it not to. Nothing is sent without the flag, and the results say what was asked.

The task file is YAML:

  tasks:
    - id: open-owners            # letters, digits, "_", "-", "."; unique
      prompt: "For each open item, return one id=owner line."
      tools: [list_items, get_user]   # optional: the tools a plain run certainly needs
      max_rounds: 8                   # optional
      expect:                         # a run passes when its final answer meets every one given
        contains: [Ann]               # all of these, ignoring case
        contains_any: ["1=", "3="]   # at least one of these, ignoring case
        regex: '\bAnn\b'              # an RE2 expression
        not_contains: [Bo]            # none of these, ignoring case
        items:                        # one key=value line per item; see below
          "1": Ann
          "3": Ann

With items, the final answer is read as one key=value pair per line (list markers, backticks and
asterisks around a line are ignored; a later line for a key replaces an earlier one). The run passes
only when every expected key has its value, ignoring surrounding spaces, and the answer holds no
other short key (up to three words); a longer unexpected key is taken for prose. The results and
the table report how many items were right, not only whether all were.

The API key is read from the environment variable or the file named by the flag, never from the
command line, and appears in no output. A run ends as answered, round_limit, timeout,
endpoint_error or malformed_tool_call. Tokens are the endpoint's own usage numbers summed over
the rounds; where it reports none, the table shows request plus response bytes and the JSON has
null. With --input-price and --output-price, the prices of a million prompt and completion tokens,
each run and mode also carries a cost in that currency. When the plain mode ran, each code mode
gets a line saying how its median tokens and cost differ from plain's. A table per model goes to stdout; --out writes the full results as JSON; progress lines go
to stderr.
Exit status: 0 when the benchmark ran, whatever the pass rates; 1 when the upstream or the
endpoint cannot be used at all, or the results cannot be written; 2 on a usage or
configuration error (in plain mode, each task's listed tools must exist and be visible); 3 when a mode named in
--modes cannot run because its runner is missing.

`

const (
	defaultBenchMaxRounds    = 12
	defaultBenchTimeout      = 2 * time.Minute
	defaultPlainMaxTools     = 64
	maxBenchRepeat           = 100
	maxBenchRounds           = 100
	maxBenchPlainTools       = 1000
	maxTemperature           = 2.0
	maxKeyFileBytes          = 4 << 10
	maxSystemPromptFileBytes = 64 << 10
)

// stringList is a flag that may be repeated and holds comma-separated values.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(*l, item) {
			*l = append(*l, item)
		}
	}
	return nil
}

// benchOptions holds the parsed flags of the bench command.
type benchOptions struct {
	configPath     string
	profile        string
	endpoint       string
	models         stringList
	apiKeyEnv      string
	apiKeyFile     string
	tasksPath      string
	modes          string
	repeat         int
	maxRounds      int
	plainMaxTools  int
	timeout        time.Duration
	temperature    float64
	effort         string
	outPath        string
	systemPromptAt string
	noInstructions bool
	inputPrice     float64
	outputPrice    float64
	priced         bool
}

// benchInput is what the flags name, read and checked before any connection is made.
type benchInput struct {
	key          secret.Value
	tasks        []bench.Task
	modes        []bench.Mode
	modesNamed   bool
	systemPrompt string
}

// benchCommand implements `pneumatube bench`.
func benchCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code, done := parseBenchFlags(args, stderr)
	if done {
		return code
	}
	input, err := opts.read()
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: bench: %v\n", err)
		return exitUsage
	}
	s, err := openSessionProfile(ctx, opts.configPath, opts.profile, warnLogger(stderr))
	if err != nil {
		return reportSessionError(stderr, "bench failed", err)
	}
	defer closeSession(s, stderr)

	plain := bench.NewPlainBackend(s.catalogue, s.client, opts.plainMaxTools)
	if slices.Contains(input.modes, bench.ModePlain) {
		if err := plain.CheckTasks(input.tasks); err != nil {
			fmt.Fprintf(stderr, "pneumatube: bench: the task file does not fit the upstream:\n%v\n", err)
			return exitUsage
		}
		_, offer := plain.Tools(input.tasks[0])
		if offer.Offered < offer.Visible {
			fmt.Fprintf(stderr, "pneumatube: bench: plain offers %d of %d visible tools (--plain-max-tools=%d, %d incompatible names)\n",
				offer.Offered, offer.Visible, opts.plainMaxTools, offer.SkippedName)
		}
	}
	backends, cleanup, code := opts.buildBackends(ctx, s, plain, input, stderr)
	defer cleanup()
	if code != exitOK {
		return code
	}
	return opts.runBench(ctx, s, backends, input, stdout, stderr)
}

// runBench runs the benchmark over the backends and reports it.
func (opts benchOptions) runBench(ctx context.Context, s *session, backends []bench.Backend, input benchInput, stdout, stderr io.Writer) int {
	prompts := map[bench.Mode]string{}
	for _, b := range backends {
		prompt := input.systemPrompt
		if prompt == "" {
			prompt = bench.DefaultSystemPrompt(b.Mode())
		}
		if code, ok := b.(*bench.CodeBackend); ok {
			_, offer := code.Tools(bench.Task{})
			if offer.Offered > 3 && input.systemPrompt == "" {
				prompt = strings.Replace(prompt, "You have three tools: ", "For scripts, ", 1)
			}
			if !opts.noInstructions && code.Instructions() != "" {
				prompt += "\n\n" + code.Instructions()
			}
		}
		prompts[b.Mode()] = prompt
	}
	chat := bench.NewChatClient(opts.endpoint, input.key, nil)
	chat.ReasoningEffort = opts.effort
	var prices *bench.Prices
	if opts.priced {
		prices = &bench.Prices{Input: opts.inputPrice, Output: opts.outputPrice}
	}
	report, runErr := bench.Execute(ctx, chat, bench.Config{
		Version: version.Version, Upstream: s.cfg.UpstreamLabel(), VisibleTools: s.catalogue.Len(), PlainMaxTools: opts.plainMaxTools,
		Models: opts.models, Backends: backends, Tasks: input.tasks, Repeat: opts.repeat, MaxRounds: opts.maxRounds,
		Timeout: opts.timeout, Temperature: opts.temperature, ReasoningEffort: opts.effort, SystemPrompts: prompts, Prices: prices,
	}, stderr)
	report.WriteTable(stdout)
	code := exitOK
	if runErr != nil {
		fmt.Fprintf(stderr, "pneumatube: bench failed: %v\n", runErr)
		code = exitCheckFailed
	}
	if opts.outPath != "" {
		if err := writeBenchResults(opts.outPath, report); err != nil {
			fmt.Fprintf(stderr, "pneumatube: bench: %v\n", err)
			code = exitCheckFailed
		}
	}
	return code
}

// validPrice reports whether a price per million tokens can be used.
func validPrice(price float64) bool {
	return price >= 0 && !math.IsNaN(price) && !math.IsInf(price, 0)
}

// buildBackends starts what each requested mode needs: nothing for plain, an in-process server
// and its runner for a code mode. cleanup must always be called. A code mode that was named and
// cannot run is exitCannotRun; one that was only a default is left out with a note.
func (opts benchOptions) buildBackends(ctx context.Context, s *session, plain *bench.PlainBackend, input benchInput, stderr io.Writer) (backends []bench.Backend, cleanup func(), code int) {
	var closers []func()
	cleanup = func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	engines := enginesFor(input.modes)
	var runners *runnerSet
	if len(engines) > 0 {
		runners = resolveRunners(ctx, s.cfg, warnLogger(stderr), engines, s.cfg.Limits.ConnectTimeout)
		closers = append(closers, func() {
			if err := runners.Close(); err != nil {
				fmt.Fprintf(stderr, "pneumatube: %v\n", err)
			}
		})
	}
	for _, mode := range input.modes {
		lang, isCode := mode.Language()
		if !isCode {
			backends = append(backends, plain)
			continue
		}
		if err := runners.requireLanguage(lang); err != nil {
			if input.modesNamed {
				fmt.Fprintf(stderr, "pneumatube: bench: mode %s cannot run: %v\n", mode, err)
				return nil, cleanup, exitCannotRun
			}
			fmt.Fprintf(stderr, "pneumatube: bench: leaving out mode %s: %v\n", mode, err)
			continue
		}
		backend, closeBackend, err := opts.newCodeBackend(ctx, s, runners, mode, lang)
		if err != nil {
			fmt.Fprintf(stderr, "pneumatube: bench failed: %v\n", err)
			return nil, cleanup, exitCheckFailed
		}
		closers = append(closers, closeBackend)
		backends = append(backends, backend)
	}
	if len(backends) == 0 {
		fmt.Fprintln(stderr, "pneumatube: bench: no mode can run on this machine; run make tools or name --modes plain")
		return nil, cleanup, exitCannotRun
	}
	return backends, cleanup, exitOK
}

// newCodeBackend builds a server for the session's profile whose default language is lang, over
// the session's upstream, and connects a client to it in process. The server shows what a model
// connected to that profile would see: its policy, hints and stub format.
func (opts benchOptions) newCodeBackend(ctx context.Context, s *session, runners *runnerSet, mode bench.Mode, lang catalogue.Language) (*bench.CodeBackend, func(), error) {
	serverOpts := s.serverOptions(runners)
	serverOpts.DefaultLanguage = lang
	serverOpts.ResultHandles = s.profile.ResultHandles
	srv, err := server.New(serverOpts, s.tools)
	if err != nil {
		return nil, nil, fmt.Errorf("building the %s server: %w", mode, err)
	}
	backend, err := bench.NewCodeBackend(ctx, mode, srv.MCP(), s.catalogue.Len())
	if err != nil {
		srv.Kill()
		return nil, nil, err
	}
	return backend, func() {
		// Best effort: the in-process session ends with the command either way.
		_ = backend.Close()
		srv.Kill()
	}, nil
}

// enginesFor lists the script engines the code modes among modes need.
func enginesFor(modes []bench.Mode) []runner.Engine {
	var engines []runner.Engine
	for _, mode := range modes {
		lang, isCode := mode.Language()
		if !isCode {
			continue
		}
		if engine, ok := runner.EngineFor(runner.Language(lang)); ok && !slices.Contains(engines, engine) {
			engines = append(engines, engine)
		}
	}
	return engines
}

// writeBenchResults writes the results as JSON to path, readable by its owner only.
func writeBenchResults(path string, report *bench.Report) error {
	var buf bytes.Buffer
	if err := report.WriteJSON(&buf); err != nil {
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("writing the results: %w", err)
	}
	return nil
}

// parseBenchFlags reads the flags and checks the values that need no file. When done is true the
// command is over and code is its exit code.
func parseBenchFlags(args []string, stderr io.Writer) (opts benchOptions, code int, done bool) {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, benchUsage); fs.PrintDefaults() }
	fs.StringVar(&opts.configPath, "config", "", "path of the YAML configuration file (required)")
	fs.StringVar(&opts.profile, "profile", "", "profile whose view of the upstream is measured (default: the default profile)")
	fs.StringVar(&opts.endpoint, "endpoint", "", "base URL of the chat endpoint, such as http://host:port/v1 (required)")
	fs.Var(&opts.models, "model", "model name; repeat the flag or separate names with commas (required)")
	fs.StringVar(&opts.apiKeyEnv, "api-key-env", "", "name of the environment variable that holds the API key")
	fs.StringVar(&opts.apiKeyFile, "api-key-file", "", "path of a file that holds the API key")
	fs.StringVar(&opts.tasksPath, "tasks", "", "path of the YAML task file (required)")
	fs.StringVar(&opts.modes, "modes", "", "comma-separated modes (default: every mode whose runner is available)")
	fs.IntVar(&opts.repeat, "repeat", 1, "runs of each task in each mode")
	fs.IntVar(&opts.maxRounds, "max-rounds", defaultBenchMaxRounds, "most model replies in one run, unless the task sets max_rounds")
	fs.IntVar(&opts.plainMaxTools, "plain-max-tools", defaultPlainMaxTools, "most tools offered to a plain run")
	fs.DurationVar(&opts.timeout, "timeout", defaultBenchTimeout, "time allowed for one run")
	fs.Float64Var(&opts.temperature, "temperature", 0, "sampling temperature")
	fs.StringVar(&opts.effort, "reasoning-effort", "", "reasoning_effort to send, of "+strings.Join(bench.ReasoningEfforts(), ", ")+" (default: not sent)")
	fs.StringVar(&opts.outPath, "out", "", "write the full results as JSON to this file")
	fs.StringVar(&opts.systemPromptAt, "system-prompt-file", "", "use this file as the base prompt for every mode")
	fs.BoolVar(&opts.noInstructions, "no-server-instructions", false, "omit MCP initialize instructions from code-mode prompts")
	fs.Float64Var(&opts.inputPrice, "input-price", 0, "price of a million prompt tokens; with --output-price, adds costs to the report")
	fs.Float64Var(&opts.outputPrice, "output-price", 0, "price of a million completion tokens; with --input-price, adds costs to the report")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitOK, true
		}
		return opts, exitUsage, true
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["input-price"] != given["output-price"] {
		fmt.Fprintf(stderr, "pneumatube: bench: --input-price and --output-price are given together or not at all\n\n%s", benchUsage)
		return opts, exitUsage, true
	}
	opts.priced = given["input-price"]
	if err := opts.check(fs.NArg()); err != nil {
		fmt.Fprintf(stderr, "pneumatube: bench: %v\n\n%s", err, benchUsage)
		return opts, exitUsage, true
	}
	return opts, exitOK, false
}

// check validates the flag values that can be judged without reading a file.
func (opts benchOptions) check(extraArgs int) error {
	switch {
	case extraArgs != 0:
		return errors.New("no arguments are expected after the flags")
	case opts.configPath == "" || opts.endpoint == "" || len(opts.models) == 0 || opts.tasksPath == "":
		return errors.New("--config, --endpoint, --model and --tasks are required")
	case opts.apiKeyEnv != "" && opts.apiKeyFile != "":
		return errors.New("--api-key-env and --api-key-file cannot be used together")
	case opts.repeat < 1 || opts.repeat > maxBenchRepeat:
		return fmt.Errorf("--repeat must be between 1 and %d", maxBenchRepeat)
	case opts.maxRounds < 1 || opts.maxRounds > maxBenchRounds:
		return fmt.Errorf("--max-rounds must be between 1 and %d", maxBenchRounds)
	case opts.plainMaxTools < 1 || opts.plainMaxTools > maxBenchPlainTools:
		return fmt.Errorf("--plain-max-tools must be between 1 and %d", maxBenchPlainTools)
	case opts.timeout <= 0:
		return errors.New("--timeout must be greater than zero")
	case opts.temperature < 0 || opts.temperature > maxTemperature:
		return fmt.Errorf("--temperature must be between 0 and %v", maxTemperature)
	case opts.effort != "" && !slices.Contains(bench.ReasoningEfforts(), opts.effort):
		return fmt.Errorf("--reasoning-effort must be one of %s", strings.Join(bench.ReasoningEfforts(), ", "))
	case !validPrice(opts.inputPrice) || !validPrice(opts.outputPrice):
		return errors.New("--input-price and --output-price must be finite and not negative")
	}
	if err := checkEndpoint(opts.endpoint); err != nil {
		return err
	}
	if opts.outPath != "" {
		if info, err := os.Stat(filepath.Dir(opts.outPath)); err != nil || !info.IsDir() {
			return fmt.Errorf("--out: the directory of %s does not exist", opts.outPath)
		}
	}
	return nil
}

// checkEndpoint accepts an http or https base URL that carries no credential, since a key in a
// URL would reach logs and error messages.
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return errors.New("--endpoint must be an http or https URL such as http://host:port/v1")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return errors.New("--endpoint must not carry a user, a query or a fragment; pass the API key with --api-key-env or --api-key-file")
	}
	return nil
}

// read loads the task file, the key, the modes and the system prompt.
func (opts benchOptions) read() (benchInput, error) {
	var in benchInput
	modes, named, err := parseBenchModes(opts.modes)
	if err != nil {
		return in, err
	}
	in.modes, in.modesNamed = modes, named
	if in.tasks, err = bench.LoadTasks(opts.tasksPath); err != nil {
		return in, fmt.Errorf("--tasks %s: %w", opts.tasksPath, err)
	}
	if in.key, err = opts.readKey(); err != nil {
		return in, err
	}
	if opts.systemPromptAt != "" {
		data, err := bench.ReadLimited(opts.systemPromptAt, maxSystemPromptFileBytes)
		if err != nil {
			return in, fmt.Errorf("--system-prompt-file: %w", err)
		}
		if in.systemPrompt = strings.TrimSpace(string(data)); in.systemPrompt == "" {
			return in, fmt.Errorf("--system-prompt-file: %s is empty", opts.systemPromptAt)
		}
	}
	return in, nil
}

// parseBenchModes reads --modes. named is false when the flag was empty and every mode is wanted.
func parseBenchModes(list string) (modes []bench.Mode, named bool, err error) {
	if strings.TrimSpace(list) == "" {
		return bench.AllModes(), false, nil
	}
	for _, name := range splitNames(list) {
		mode, err := bench.ParseMode(name)
		if err != nil {
			return nil, true, fmt.Errorf("--modes: %w", err)
		}
		if !slices.Contains(modes, mode) {
			modes = append(modes, mode)
		}
	}
	if len(modes) == 0 {
		return nil, true, errors.New("--modes names no mode")
	}
	return modes, true, nil
}

// readKey returns the API key from the environment variable or the file the flags name, or an
// empty key when neither flag was given. An error names the source and never the value.
func (opts benchOptions) readKey() (secret.Value, error) {
	var text, source string
	switch {
	case opts.apiKeyEnv != "":
		text, source = os.Getenv(opts.apiKeyEnv), "the environment variable "+opts.apiKeyEnv
	case opts.apiKeyFile != "":
		data, err := bench.ReadLimited(opts.apiKeyFile, maxKeyFileBytes)
		if err != nil {
			return secret.Value{}, fmt.Errorf("--api-key-file: reading the key: %w", err)
		}
		text, source = string(data), "the file "+opts.apiKeyFile
	default:
		return secret.Value{}, nil
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return secret.Value{}, fmt.Errorf("%s is empty or not set; it must hold the API key", source)
	}
	if strings.IndexFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return secret.Value{}, fmt.Errorf("%s holds a key with a space or control character in it", source)
	}
	return secret.New(text), nil
}
