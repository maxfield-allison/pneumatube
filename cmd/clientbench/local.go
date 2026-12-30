package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/bench"
	"github.com/maxfield-allison/pneumatube/internal/clientbench"
	"github.com/maxfield-allison/pneumatube/internal/config"
)

var armLabelPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)

func (o *options) setLocalModes(names string) error {
	hasProfile := o.profileFile != "" || o.scriptLibraryFile != ""
	if o.client != clientLocal {
		if names != "" || hasProfile || o.profileOnly || o.armLabel != "" || o.noInstructions || o.plainMaxTools != 64 {
			return errors.New("--modes, --plain-max-tools, --no-server-instructions and profile options go with --client local")
		}
		return nil
	}
	if o.plainMaxTools < 1 || o.plainMaxTools > 1000 {
		return errors.New("--plain-max-tools must be between 1 and 1000")
	}
	if names == "" {
		names = "plain,code-typescript"
	}
	for name := range strings.SplitSeq(names, ",") {
		mode, err := bench.ParseMode(strings.TrimSpace(name))
		if err != nil {
			return fmt.Errorf("--modes: %w", err)
		}
		if !slices.Contains(o.modes, mode) {
			o.modes = append(o.modes, mode)
		}
	}
	switch {
	case o.profileOnly && !hasProfile:
		return errors.New("--profile-only requires --pneumatube-profile-file or --script-library-file")
	case o.armLabel != "" && !hasProfile:
		return errors.New("--arm-label requires --pneumatube-profile-file or --script-library-file")
	case hasProfile && slices.Equal(o.modes, []bench.Mode{bench.ModePlain}):
		return errors.New("a profile needs at least one code mode")
	case o.armLabel != "" && !armLabelPattern.MatchString(o.armLabel):
		return errors.New("--arm-label takes 1 to 60 letters, digits, underscores or hyphens")
	}
	return nil
}

// localVariant is a group of modes that share one server configuration.
type localVariant struct {
	name   string
	modes  []bench.Mode
	labels map[bench.Mode]string
	config map[string]any
	digest string
}

func (o options) localVariants() ([]localVariant, error) {
	base := localVariant{name: "baseline", modes: o.modes, labels: map[bench.Mode]string{}}
	for _, mode := range base.modes {
		base.labels[mode] = clientbench.BenchArm(mode)
	}
	variants := []localVariant{base}
	if o.profileFile == "" && o.scriptLibraryFile == "" {
		return variants, nil
	}
	config, digest, err := readLocalProfile(o.profileFile, o.scriptLibraryFile)
	if err != nil {
		return nil, err
	}
	modes := slices.DeleteFunc(slices.Clone(o.modes), func(m bench.Mode) bool { return m == bench.ModePlain })
	profile := localVariant{name: "profile", modes: modes, labels: map[bench.Mode]string{}, config: config, digest: digest}
	for _, mode := range modes {
		label := o.armLabel
		if label == "" {
			label = "profiled"
		}
		if len(modes) > 1 {
			label += "-" + string(mode)
		}
		for _, baseLabel := range base.labels {
			if label == baseLabel {
				return nil, fmt.Errorf("--arm-label %q collides with a baseline arm", label)
			}
		}
		profile.labels[mode] = label
	}
	if o.profileOnly {
		return []localVariant{profile}, nil
	}
	return append(variants, profile), nil
}

func runLocal(ctx context.Context, opts options, suites []suite, stderr io.Writer) error {
	variants, err := opts.localVariants()
	if err != nil {
		return err
	}
	serverVersion, err := versionOf(ctx, opts.pneumatube, "version")
	if err != nil {
		return err
	}
	results := &clientbench.File{Client: "pneumatube-bench", ClientVersion: serverVersion, Pneumatube: serverVersion}
	path := filepath.Join(opts.out, "local.json")
	for _, s := range selected(suites, opts.only) {
		for _, extra := range opts.catalogSizes() {
			size := upstreamSize{chainPad: s.pad, extraTools: extra}
			if err := runLocalSize(ctx, opts, s.tasks, size, variants, results, stderr); err != nil {
				return err
			}
			results.Attempts = len(results.Runs)
			if err := results.Save(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func runLocalSize(ctx context.Context, opts options, tasks []bench.Task, size upstreamSize, variants []localVariant, results *clientbench.File, stderr io.Writer) error {
	work := filepath.Join(opts.out, "work")
	upstream, err := startServers(ctx, "", work, size, true)
	if err != nil {
		return err
	}
	defer upstream.stop()
	taskData, err := yaml.Marshal(map[string][]bench.Task{"tasks": tasks})
	if err != nil {
		return fmt.Errorf("encoding the tasks: %w", err)
	}
	tasksPath := filepath.Join(work, "tasks-"+size.String()+".yaml")
	if err := os.WriteFile(tasksPath, taskData, 0o600); err != nil {
		return fmt.Errorf("writing the tasks: %w", err)
	}
	for _, variant := range variants {
		report, raw, err := benchSuite(ctx, opts, upstream, size, variant, tasksPath, stderr)
		if err != nil {
			return err
		}
		for _, run := range clientbench.FromBench(report, size.chainPad) {
			run.Arm = variant.labels[run.BenchMode]
			run.ExtraTools = size.extraTools
			run.Raw = raw
			run.BuildVersion = results.Pneumatube
			run.ServerInstructions = new(run.BenchMode != bench.ModePlain && !opts.noInstructions)
			run.SettingsDigest, err = localSettingsDigest(report, variant, run, taskData)
			if err != nil {
				return err
			}
			results.Put(run)
		}
	}
	return nil
}

// localSettingsDigest excludes the ephemeral upstream URL and output paths. Report settings
// capture the sent prompt and runtime flags, and the overlay digest covers configured options
// and the files that supply hints and reviewed scripts.
func localSettingsDigest(report *bench.Report, v localVariant, r clientbench.Run, taskData []byte) (string, error) {
	settings := report.Settings
	settings.Modes = []bench.Mode{r.BenchMode}
	settings.SystemPrompts = map[bench.Mode]string{r.BenchMode: settings.SystemPrompts[r.BenchMode]}
	data, err := json.Marshal(struct {
		Settings             bench.Settings
		Profile              string
		Tasks                string
		ChainPad, ExtraTools int
		Instructions         bool
	}{settings, v.digest, digestBytes(taskData), r.ChainPad, r.ExtraTools, *r.ServerInstructions})
	if err != nil {
		return "", fmt.Errorf("encoding the benchmark settings: %w", err)
	}
	return digestBytes(data), nil
}

func digestBytes(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// benchArgs is the command line of one pneumatube bench invocation.
func benchArgs(opts options, configPath, tasks, report string) []string {
	modes := make([]string, len(opts.modes))
	for i, mode := range opts.modes {
		modes[i] = string(mode)
	}
	args := []string{"bench", "--config", configPath, "--endpoint", opts.endpoint, "--model", strings.Join(opts.models, ","),
		"--tasks", tasks, "--modes", strings.Join(modes, ","), "--repeat", fmt.Sprint(opts.repeat),
		"--max-rounds", benchMaxRounds, "--timeout", opts.timeout.String(), "--out", report,
		"--plain-max-tools", fmt.Sprint(opts.plainMaxTools)}
	if opts.noInstructions {
		args = append(args, "--no-server-instructions")
	}
	if opts.apiKeyEnv != "" {
		args = append(args, "--api-key-env", opts.apiKeyEnv)
	}
	if opts.effort != "" {
		args = append(args, "--reasoning-effort", opts.effort)
	}
	return args
}

func benchSuite(ctx context.Context, opts options, upstream *servers, size upstreamSize, variant localVariant, tasksPath string, stderr io.Writer) (*bench.Report, string, error) {
	name := "bench-" + size.String() + "-" + variant.name
	configPath := upstream.config
	if variant.config != nil {
		configPath = filepath.Join(opts.out, "work", name+".yaml")
		if err := writeLocalConfig(configPath, upstream.direct, variant.config); err != nil {
			return nil, "", err
		}
	}
	raw := filepath.Join("raw", name+".json")
	reportPath := filepath.Join(opts.out, raw)
	opts.modes = variant.modes
	env := benchmarkServerEnv()
	if strings.HasPrefix(opts.apiKeyEnv, config.EnvPrefix) {
		// Pass the named chat credential without reintroducing a server override.
		const chatKey = "CLIENTBENCH_CHAT_API_KEY"
		env = append(env, chatKey+"="+os.Getenv(opts.apiKeyEnv))
		opts.apiKeyEnv = chatKey
	}
	cmd := exec.CommandContext(ctx, opts.pneumatube, benchArgs(opts, configPath, tasksPath, reportPath)...) //nolint:gosec // operator-supplied binary, no shell
	cmd.Env = env
	if err := capture(ctx, cmd, filepath.Join(opts.out, "raw", name+".txt"), stderr); err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, "", fmt.Errorf("reading the bench report: %w", err)
	}
	var report bench.Report
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, "", fmt.Errorf("decoding the bench report: %w", err)
	}
	return &report, raw, nil
}
