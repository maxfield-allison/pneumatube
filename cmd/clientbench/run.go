package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/bench"
	"github.com/maxfield-allison/pneumatube/internal/clientbench"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

// claudeSystemPrompt is the same for both arms, so a difference comes from the tools.
const claudeSystemPrompt = "Answer the user's question. Use the tools you are given whenever you need data " +
	"you do not have. When you have what you need, reply in plain text with the facts the question asks for."

const (
	singleTaskFile = "examples/bench/fake-tasks.yaml"
	chainTaskFile  = "examples/bench/chain-tasks.yaml"
	benchMaxRounds = "30"
	// pneumatubeTools is how many tools Pneumatube offers a client.
	pneumatubeTools = 3

	clientClaude = "claude"
	clientLocal  = "local"
	clientCodex  = "codex"
	clientAgy    = "agy"
)

type options struct {
	client     string
	models     []string
	pneumatube string
	out        string
	singleTask string
	pads       []int
	extraTools []int
	repeat     int
	extraRuns  int
	timeout    time.Duration
	endpoint   string
	apiKeyEnv  string
	effort     string
	arms       []string
	only       []string
	skip       []string
	maxCost    float64
	// codexLauncher runs Codex isolated from the user's files; without one the client is only printed.
	codexLauncher     string
	codexNativeShell  bool
	agyLauncher       string
	agyStandIn        bool
	taskFile          string
	modes             []bench.Mode
	plainMaxTools     int
	noInstructions    bool
	profileFile       string
	scriptLibraryFile string
	armLabel          string
	profileOnly       bool
}

// suite is the tasks of one record size.
type suite struct {
	pad   int
	tasks []bench.Task
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	opts := options{pads: []int{0, 4000}}
	var models, arms, only, skip, extraTools, modes string
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.client, "client", "", "claude, local, codex or agy (codex and agy only print commands without a launcher)")
	fs.StringVar(&models, "models", "", "comma-separated model names")
	fs.StringVar(&opts.codexLauncher, "codex-launcher", "", "codex: program that runs codex isolated from your own files, such as cmd/clientbench/codex-isolated.sh")
	fs.StringVar(&opts.agyLauncher, "agy-launcher", "", "agy: program that runs Antigravity isolated, such as cmd/clientbench/agy-isolated.sh")
	fs.BoolVar(&opts.agyStandIn, "agy-stand-in", false, "agy: pass --stand-in to the launcher for an offline run")
	fs.StringVar(&opts.pneumatube, "pneumatube", "", "path of the pneumatube binary")
	fs.StringVar(&opts.out, "out", "", "directory for the results and raw outputs")
	fs.BoolVar(&opts.codexNativeShell, "codex-native-shell", false, "codex: use the native prompt and read-only shell with the isolated launcher")
	fs.StringVar(&opts.taskFile, "task-file", "", "YAML suite to run instead of the bundled tasks")
	fs.StringVar(&modes, "modes", "", "local: comma-separated modes (default plain,code-typescript)")
	fs.IntVar(&opts.plainMaxTools, "plain-max-tools", 64, "local: most function tools to offer in a plain run")
	fs.BoolVar(&opts.noInstructions, "no-server-instructions", false, "local: omit MCP initialize instructions from code-mode prompts")
	fs.StringVar(&opts.profileFile, "pneumatube-profile-file", "", "local: YAML server settings for an additional code arm")
	fs.StringVar(&opts.scriptLibraryFile, "script-library-file", "", "local: reviewed library manifest for an additional code arm")
	fs.StringVar(&opts.armLabel, "arm-label", "", "local: label for the additional code arm (default: profiled)")
	fs.BoolVar(&opts.profileOnly, "profile-only", false, "local: run the additional code arm without repeating the baseline arms")
	fs.StringVar(&opts.singleTask, "single-task", "count-open", "the single-lookup task of the fake suite")
	fs.IntVar(&opts.repeat, "repeat", 3, "runs of each cell")
	fs.IntVar(&opts.extraRuns, "extra-runs", 5, "client runs allowed beyond the planned cells")
	fs.DurationVar(&opts.timeout, "timeout", 5*time.Minute, "time allowed for one run")
	fs.StringVar(&opts.endpoint, "endpoint", "", "local: base URL of the chat endpoint")
	fs.StringVar(&opts.apiKeyEnv, "api-key-env", "", "local: environment variable bench reads the key from")
	fs.StringVar(&opts.effort, "reasoning-effort", "", "local: reasoning_effort for bench to send, of "+strings.Join(bench.ReasoningEfforts(), ", ")+" (default: not sent)")
	fs.StringVar(&arms, "arms", clientbench.ArmDirect+","+clientbench.ArmPneumatube, "comma-separated arms; agy supports direct and pneumatube")
	fs.StringVar(&extraTools, "extra-tools", "0", "comma-separated numbers of tools added to the 30-tool fake upstream")
	fs.StringVar(&only, "only", "", "comma-separated task ids to run (default all)")
	fs.StringVar(&skip, "skip", "", "claude: comma-separated model:arm pairs to leave out")
	fs.Float64Var(&opts.maxCost, "max-cost", 12, "claude: stop once the reported cost of all attempts passes this many USD")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	comma := func(r rune) bool { return r == ',' }
	opts.models, opts.arms, opts.only = strings.FieldsFunc(models, comma), strings.FieldsFunc(arms, comma), strings.FieldsFunc(only, comma)
	opts.skip = strings.FieldsFunc(skip, comma)
	for _, field := range strings.FieldsFunc(extraTools, comma) {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 || n > fakemcp.MaxExtraTools() {
			return opts, fmt.Errorf("--extra-tools takes numbers from 0 to %d, not %q", fakemcp.MaxExtraTools(), field)
		}
		opts.extraTools = append(opts.extraTools, n)
	}
	if err := opts.setLocalModes(modes); err != nil {
		return opts, err
	}
	unknownArm := slices.ContainsFunc(opts.arms, func(arm string) bool { return !slices.Contains(clientbench.Arms(), arm) })
	switch {
	case !slices.Contains([]string{clientClaude, clientLocal, clientCodex, clientAgy}, opts.client):
		return opts, errors.New("--client must be claude, local, codex or agy")
	case len(opts.models) == 0 || opts.out == "" || opts.pneumatube == "":
		return opts, errors.New("--models, --out and --pneumatube are required")
	case opts.effort != "" && (opts.client != clientLocal || !slices.Contains(bench.ReasoningEfforts(), opts.effort)):
		return opts, fmt.Errorf("--reasoning-effort goes with --client local and is one of %s", strings.Join(bench.ReasoningEfforts(), ", "))
	case opts.client == clientLocal && opts.endpoint == "":
		return opts, errors.New("--client local needs --endpoint")
	case opts.codexNativeShell && opts.client != clientCodex:
		return opts, errors.New("--codex-native-shell goes with --client codex")
	case (opts.agyLauncher != "" || opts.agyStandIn) && opts.client != clientAgy:
		return opts, errors.New("--agy-launcher and --agy-stand-in go with --client agy")
	case opts.client == clientAgy && slices.ContainsFunc(opts.arms, clientbench.UsesToolSearch):
		return opts, errors.New("--client agy supports the direct and pneumatube arms")
	case len(opts.arms) == 0 || unknownArm:
		return opts, errors.New("--arms names no arm or an unknown one")
	case opts.repeat < 1 || opts.extraRuns < 0 || opts.timeout <= 0 || opts.maxCost <= 0:
		return opts, errors.New("--repeat, --timeout and --max-cost must be positive and --extra-runs not negative")
	}
	return opts, nil
}

// loadSuites puts the single lookup, whose result no padding changes, in the first size only.
func loadSuites(singlePath, chainPath, single string, pads []int) ([]suite, error) {
	singles, err := bench.LoadTasks(singlePath)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(singles, func(t bench.Task) bool { return t.ID == single })
	if i < 0 {
		return nil, fmt.Errorf("%s has no task %q", singlePath, single)
	}
	chains, err := bench.LoadTasks(chainPath)
	if err != nil {
		return nil, err
	}
	suites := make([]suite, 0, len(pads))
	for n, pad := range pads {
		tasks := slices.Clone(chains)
		if n == 0 {
			tasks = append([]bench.Task{singles[i]}, tasks...)
		}
		suites = append(suites, suite{pad: pad, tasks: tasks})
	}
	return suites, nil
}

// loadSuites uses a custom suite at each record size when one is given.
func (o options) loadSuites() ([]suite, error) {
	if o.taskFile == "" {
		return loadSuites(singleTaskFile, chainTaskFile, o.singleTask, o.pads)
	}
	tasks, err := bench.LoadTasks(o.taskFile)
	if err != nil {
		return nil, fmt.Errorf("--task-file: %w", err)
	}
	suites := make([]suite, 0, len(o.pads))
	for _, pad := range o.pads {
		suites = append(suites, suite{pad: pad, tasks: tasks})
	}
	return suites, nil
}

func runCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	opts, err := parseOptions(args, stderr)
	if err != nil {
		return err
	}
	// Child processes get other working directories, so every path must be absolute.
	if opts.out, err = filepath.Abs(opts.out); err != nil {
		return fmt.Errorf("resolving --out: %w", err)
	}
	if opts.pneumatube, err = filepath.Abs(opts.pneumatube); err != nil {
		return fmt.Errorf("resolving --pneumatube: %w", err)
	}
	if opts.codexLauncher != "" {
		if opts.codexLauncher, err = filepath.Abs(opts.codexLauncher); err != nil {
			return fmt.Errorf("resolving --codex-launcher: %w", err)
		}
	}
	if opts.agyLauncher != "" {
		if opts.agyLauncher, err = filepath.Abs(opts.agyLauncher); err != nil {
			return fmt.Errorf("resolving --agy-launcher: %w", err)
		}
	}
	suites, err := opts.loadSuites()
	if err != nil {
		return err
	}
	if opts.client == clientCodex && opts.codexLauncher == "" {
		return printCodex(opts, suites, stdout)
	}
	if opts.client == clientAgy {
		if opts.agyLauncher == "" {
			return printAgy(opts, suites, stdout)
		}
		return runAgy(ctx, opts, suites, stderr)
	}
	for _, dir := range []string{"raw", "work"} {
		if err := os.MkdirAll(filepath.Join(opts.out, dir), 0o700); err != nil {
			return fmt.Errorf("making the output directory: %w", err)
		}
	}
	switch opts.client {
	case clientLocal:
		return runLocal(ctx, opts, suites, stderr)
	case clientCodex:
		return runCodex(ctx, opts, suites, stderr)
	}
	return runClaude(ctx, opts, suites, stderr)
}

// printCodex prints what a Codex arm would run, for a reader to check before giving a launcher.
func printCodex(opts options, suites []suite, stdout io.Writer) error {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	for _, s := range selected(suites, opts.only) {
		for _, model := range opts.models {
			for _, task := range s.tasks {
				for _, arm := range []string{clientbench.ArmDirect, clientbench.ArmPneumatube} {
					program := "codex"
					if opts.codexNativeShell {
						program = "cmd/clientbench/codex-isolated.sh"
					}
					argv := append([]string{program}, opts.codexArgs(model, task.Prompt,
						"http://127.0.0.1:<"+arm+"-port>/mcp")...)
					if err := enc.Encode(argv); err != nil {
						return fmt.Errorf("printing a command line: %w", err)
					}
				}
			}
		}
	}
	return nil
}

// claudeEnv is the whole environment of a run: nothing of the calling session reaches it, and
// no instruction file or memory of the machine's user is loaded.
func claudeEnv() []string {
	env := []string{
		"CLAUDE_CODE_DISABLE_CLAUDE_MDS=1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_AUTOUPDATER=1",
	}
	for _, name := range []string{"HOME", "PATH", "LANG", "USER"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// plan lists the cells still to run. The arms take turns at going first, and repeats are
// spread over the whole run, so that a slow spell or a warm cache does not fall on one arm.
func plan(f *clientbench.File, opts options, suites []suite) (cells []clientbench.Cell, planned int) {
	turn := 0
	for repeat := 1; repeat <= opts.repeat; repeat++ {
		for _, model := range opts.models {
			for _, s := range suites {
				for _, task := range s.tasks {
					if len(opts.only) > 0 && !slices.Contains(opts.only, task.ID) {
						continue
					}
					for _, extra := range opts.catalogSizes() {
						first := (turn + repeat) % len(opts.arms)
						turn++
						for _, arm := range slices.Concat(opts.arms[first:], opts.arms[:first]) {
							if slices.Contains(opts.skip, model+":"+arm) {
								continue
							}
							planned++
							cell := clientbench.Cell{Model: model, Arm: arm, Task: task.ID, ChainPad: s.pad, Repeat: repeat, ExtraTools: extra}
							if done := f.Find(cell); done == nil || done.Outcome == clientbench.OutcomeSetupError ||
								done.Outcome == clientbench.OutcomeRateLimited {
								cells = append(cells, cell)
							}
						}
					}
				}
			}
		}
	}
	return cells, planned
}

// catalogSizes are the numbers of added tools to measure with; none named means none added.
func (o options) catalogSizes() []int {
	if len(o.extraTools) == 0 {
		return []int{0}
	}
	return o.extraTools
}

// ask puts a reference, new for every run, on its own line before the question and says that it
// is not part of it, so that a model does not take it for a filter or an id.
func ask(reference, question string) string {
	return "Conversation reference (not part of the question): " + reference + "\n\n" + question
}

// marker is an invented word, new for every run, for that reference. A prompt cache matches
// from the start, so nothing from the reference onwards can come from another run. It has
// letters only, so it cannot hold a text that a task forbids in the answer, such as a rack
// name.
func marker() (string, error) {
	const letters, length = "BCDFGHJKLMNPQSTVWXZ", 12
	word := make([]byte, length)
	if _, err := rand.Read(word); err != nil {
		return "", fmt.Errorf("drawing a marker: %w", err)
	}
	for i, b := range word {
		word[i] = letters[int(b)%len(letters)]
	}
	return string(word), nil
}

func openResults(path string, fresh clientbench.File) (*clientbench.File, error) {
	f, err := clientbench.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return &fresh, nil
	}
	return f, err
}

func versionOf(ctx context.Context, binary string, args ...string) (string, error) {
	// The binary is the one the operator named, run without a shell.
	out, err := exec.CommandContext(ctx, binary, args...).Output() //nolint:gosec // see above
	if err != nil {
		return "", fmt.Errorf("asking %s for its version: %w", filepath.Base(binary), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// claudeArm is what every run of a Claude Code measurement shares.
type claudeArm struct {
	binary  string
	opts    options
	servers map[upstreamSize]*servers
	tasks   map[int]map[string]bench.Task
}

func (a *claudeArm) stop() {
	for _, s := range a.servers {
		s.stop()
	}
}

func (a *claudeArm) start(ctx context.Context, suites []suite) error {
	a.servers, a.tasks = map[upstreamSize]*servers{}, map[int]map[string]bench.Task{}
	for _, s := range suites {
		for _, extra := range a.opts.catalogSizes() {
			size := upstreamSize{chainPad: s.pad, extraTools: extra}
			started, err := startServers(ctx, a.opts.pneumatube, filepath.Join(a.opts.out, "work"), size, false)
			if err != nil {
				return err
			}
			a.servers[size] = started
		}
		a.tasks[s.pad] = map[string]bench.Task{}
		for _, t := range s.tasks {
			a.tasks[s.pad][t.ID] = t
		}
	}
	return nil
}

func runClaude(ctx context.Context, opts options, suites []suite, stderr io.Writer) error {
	binary, err := exec.LookPath(clientClaude)
	if err != nil {
		return fmt.Errorf("finding claude: %w", err)
	}
	clientVersion, err := versionOf(ctx, binary, "--version")
	if err != nil {
		return err
	}
	serverVersion, err := versionOf(ctx, opts.pneumatube, "version")
	if err != nil {
		return err
	}
	path := filepath.Join(opts.out, "claude.json")
	results, err := openResults(path, clientbench.File{
		Client: "claude-code", ClientVersion: clientVersion, Pneumatube: serverVersion, SystemPrompt: claudeSystemPrompt,
	})
	if err != nil {
		return err
	}
	arm := claudeArm{binary: binary, opts: opts}
	defer arm.stop()
	if err := arm.start(ctx, suites); err != nil {
		return err
	}
	cells, planned := plan(results, opts, suites)
	for n, cell := range cells {
		if results.SpentUSD > opts.maxCost {
			return fmt.Errorf("stopping: the reported cost is %.2f USD, past --max-cost", results.SpentUSD)
		}
		if results.Attempts >= planned+opts.extraRuns {
			return fmt.Errorf("stopping: %d client runs started, the cap for %d cells", results.Attempts, planned)
		}
		results.Attempts++
		run, err := arm.run(ctx, results.Attempts, cell)
		if err != nil {
			return errors.Join(err, results.Save(path))
		}
		if run.CostUSD != nil {
			results.SpentUSD += *run.CostUSD
		}
		results.Put(run)
		if err := results.Save(path); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "%d/%d %s %s pad=%d %s #%d: %s passed=%v %s\n", n+1, len(cells), cell.Model, cell.Arm,
			cell.ChainPad, cell.Task, cell.Repeat, run.Outcome, run.Passed, run.Error)
		if run.Outcome == clientbench.OutcomeSetupError {
			return fmt.Errorf("the run measured nothing: %s", run.Error)
		}
	}
	return nil
}

// run runs one cell. An error means the driver cannot go on; a run that merely failed is
// returned with its outcome.
func (a *claudeArm) run(ctx context.Context, attempt int, cell clientbench.Cell) (clientbench.Run, error) {
	run := clientbench.Run{Cell: cell}
	size := upstreamSize{chainPad: cell.ChainPad, extraTools: cell.ExtraTools}
	url, offered := a.servers[size].direct, fakemcp.ChainCatalogueSize+cell.ExtraTools
	if clientbench.UsesPneumatube(cell.Arm) {
		url, offered = a.servers[size].pneumatube, pneumatubeTools
	}
	task := a.tasks[cell.ChainPad][cell.Task]
	word, err := marker()
	if err != nil {
		return run, err
	}
	run.Marker = word
	work := filepath.Join(a.opts.out, "work")
	mcpConfig := filepath.Join(work, "mcp-"+cell.Arm+"-"+size.String()+".json")
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{clientbench.ServerName: map[string]string{"type": "http", "url": url}}})
	if err != nil {
		return run, fmt.Errorf("encoding the MCP configuration: %w", err)
	}
	if err = os.WriteFile(mcpConfig, config, 0o600); err != nil {
		return run, fmt.Errorf("writing the MCP configuration: %w", err)
	}
	run.Raw = filepath.Join("raw", fmt.Sprintf("%03d-%s-%s-%s-%s-%d.jsonl", attempt, cell.Model, cell.Arm, size, cell.Task, cell.Repeat))
	rawPath := filepath.Join(a.opts.out, run.Raw)
	runCtx, cancel := context.WithTimeout(ctx, a.opts.timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, a.binary, clientbench.ClaudeArgs(cell.Model, ask(word, task.Prompt), mcpConfig, claudeSystemPrompt, clientbench.UsesToolSearch(cell.Arm))...) //nolint:gosec // fixed binary, argv from this repository, no shell
	cmd.Dir, cmd.Env = work, claudeEnv()
	var errText bytes.Buffer
	start := time.Now()
	// The client's exit status is read together with what it printed, below.
	runErr := capture(runCtx, cmd, rawPath, &errText)
	if ctx.Err() != nil {
		return run, ctx.Err()
	}
	out, err := os.Open(rawPath)
	if err != nil {
		return run, fmt.Errorf("reading the raw output: %w", err)
	}
	// Opened for reading, so a close error loses nothing.
	defer func() { _ = out.Close() }()
	parseErr := clientbench.ParseClaude(out, &run)
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		run.Outcome, run.Error, run.DurationSeconds = clientbench.OutcomeTimeout, "the run timed out", time.Since(start).Seconds()
	case parseErr != nil:
		run.Outcome = clientbench.OutcomeSetupError
		run.Error = fmt.Sprintf("%v; %v; %s", parseErr, runErr, strings.TrimSpace(errText.String()))
	case run.Outcome != clientbench.OutcomeSetupError && run.OfferedTools != offered:
		run.Outcome = clientbench.OutcomeSetupError
		run.Error = fmt.Sprintf("the client was offered %d tools, not %d", run.OfferedTools, offered)
	}
	clientbench.Score(&run, task)
	return run, nil
}

// selected keeps the named tasks of each size, and drops a size left with none. No name keeps
// everything.
func selected(suites []suite, only []string) []suite {
	if len(only) == 0 {
		return suites
	}
	var kept []suite
	for _, s := range suites {
		tasks := slices.DeleteFunc(slices.Clone(s.tasks), func(t bench.Task) bool { return !slices.Contains(only, t.ID) })
		if len(tasks) > 0 {
			kept = append(kept, suite{pad: s.pad, tasks: tasks})
		}
	}
	return kept
}
