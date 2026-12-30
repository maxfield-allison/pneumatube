package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Config configures a Supervisor.
type Config struct {
	// Engines lists the engines to prepare. Each must be found, or New fails. When it is empty,
	// New prepares every engine it can find and fails only if it finds none; an engine whose
	// path is set below is required either way.
	Engines []Engine
	// DenoPath is the Deno binary. Empty means LocateDeno.
	DenoPath string
	// PythonPath is a Python interpreter with pydantic-monty installed. Empty means LocatePython.
	PythonPath string
	// CPythonImage selects only Python through a pinned, locally present image under runsc.
	// It is mutually exclusive with Engines, DenoPath and PythonPath.
	CPythonImage string
	// Logger receives debug events. Nil discards them. Scripts, arguments and results are never logged.
	Logger *slog.Logger
}

// Supervisor runs scripts, one fresh runner process each. It is safe for concurrent use.
type Supervisor struct {
	dir       string
	launchers map[Engine]*launcher
	log       *slog.Logger
	// startupTimeout bounds the wait for the runner to become ready; tests shorten it.
	startupTimeout time.Duration
}

// New prepares the engines named in cfg: it finds each interpreter and writes the embedded runner
// programs to a private temporary directory. Close removes that directory.
func New(cfg Config) (*Supervisor, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	dir, err := os.MkdirTemp("", "pneumatube-runner-")
	if err != nil {
		return nil, fmt.Errorf("creating the runner directory: %w", err)
	}
	s := &Supervisor{dir: dir, launchers: map[Engine]*launcher{}, log: logger, startupTimeout: startupTimeout}
	if err := s.prepareEngines(cfg); err != nil {
		_ = os.RemoveAll(dir) // best effort: the preparation error is the one worth reporting
		return nil, err
	}
	return s, nil
}

// prepareEngines fills s.launchers as Config.Engines describes.
func (s *Supervisor) prepareEngines(cfg Config) error {
	if cfg.CPythonImage != "" {
		if len(cfg.Engines) > 0 || cfg.DenoPath != "" || cfg.PythonPath != "" {
			return errors.New("CPythonImage is mutually exclusive with other engine selection")
		}
		l, err := prepareCPython(cfg.CPythonImage, s.dir)
		if err != nil {
			return err
		}
		s.launchers[EnginePython] = l
		s.startupTimeout = cpythonStartupTimeout
		return nil
	}
	wanted := cfg.Engines
	if len(wanted) == 0 {
		wanted = allEngines
	}
	var skipped []error
	for _, engine := range allEngines {
		if !slices.Contains(wanted, engine) {
			continue
		}
		required := slices.Contains(cfg.Engines, engine) ||
			(engine == EngineDeno && cfg.DenoPath != "") || (engine == EnginePython && cfg.PythonPath != "")
		l, err := s.prepare(engine, cfg)
		switch {
		case err == nil:
			s.launchers[engine] = l
		case required:
			return err
		default:
			s.log.Info("engine not available", "engine", string(engine), "reason", err.Error())
			skipped = append(skipped, err)
		}
	}
	for _, engine := range cfg.Engines {
		if !slices.Contains(allEngines, engine) {
			return fmt.Errorf("unknown engine %q", engine)
		}
	}
	if len(s.launchers) == 0 {
		return errors.Join(skipped...)
	}
	return nil
}

func (s *Supervisor) prepare(engine Engine, cfg Config) (*launcher, error) {
	switch engine {
	case EngineDeno:
		return prepareDeno(cfg.DenoPath, s.dir, s.log)
	case EnginePython:
		return preparePython(cfg.PythonPath, s.dir, s.log)
	case EngineCPython:
		return prepareCPython(cfg.CPythonImage, s.dir)
	}
	return nil, fmt.Errorf("unknown engine %q", engine)
}

// Close removes the supervisor's temporary directory.
func (s *Supervisor) Close() error {
	if err := os.RemoveAll(s.dir); err != nil {
		return fmt.Errorf("removing the runner directory: %w", err)
	}
	return nil
}

// Languages lists the languages this supervisor runs, TypeScript and JavaScript before Python.
func (s *Supervisor) Languages() []Language {
	var langs []Language
	for _, engine := range allEngines {
		if _, ok := s.launchers[engine]; ok {
			langs = append(langs, engine.Languages()...)
		}
	}
	return langs
}

// launcherFor returns the launcher for a language, or an invalid-request error naming what this
// supervisor does serve.
func (s *Supervisor) launcherFor(lang Language) (*launcher, error) {
	if engine, ok := EngineFor(lang); ok {
		if l, ok := s.launchers[engine]; ok {
			return l, nil
		}
	}
	served := make([]string, 0, len(s.launchers))
	for _, l := range s.Languages() {
		served = append(served, string(l))
	}
	return nil, fmt.Errorf("%w: this runner does not serve %q; it serves %s", ErrInvalidRequest, lang, strings.Join(served, ", "))
}

// Execute runs one script and returns its outcome. A script that fails, times out or kills its
// runner is an ordinary Result with OK false; the returned error is non-nil only when nothing
// could be attempted (an invalid request, a language this supervisor does not serve, or the
// runner could not be started).
func (s *Supervisor) Execute(ctx context.Context, req Request) (Result, error) {
	if failed, rejected, err := Precheck(req); err != nil {
		return Result{}, err
	} else if rejected {
		return failed, nil
	}
	l, err := s.launcherFor(req.Language)
	if err != nil {
		return Result{}, err
	}
	lim := req.Limits.WithDefaults()
	e, err := newExecution(ctx, s, l, req, lim)
	if err != nil {
		return Result{}, err
	}
	return e.run(ctx)
}

func validateRequest(req Request) error {
	if _, ok := EngineFor(req.Language); !ok {
		return fmt.Errorf("%w: language %q is not typescript, javascript or python", ErrInvalidRequest, req.Language)
	}
	seen := make(map[string]bool, len(req.Functions))
	for _, name := range req.Functions {
		if err := ValidateFunctionName(name); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
		}
		if seen[name] {
			return fmt.Errorf("%w: function %q is listed twice", ErrInvalidRequest, name)
		}
		seen[name] = true
	}
	lim := req.Limits.WithDefaults()
	if lim.MaxResultBytes > MaxOutputLimitBytes || lim.MaxLogBytes > MaxOutputLimitBytes {
		return fmt.Errorf("%w: the result and log limits must not exceed %d bytes", ErrInvalidRequest, MaxOutputLimitBytes)
	}
	if len(req.Functions) > 0 && req.Handler == nil {
		return fmt.Errorf("%w: functions are listed but there is no handler", ErrInvalidRequest)
	}
	if req.RetryAfter < 0 || req.RetryAfter > MaxRetryAfter {
		return fmt.Errorf("%w: the retry wait must be between 0 and %s", ErrInvalidRequest, MaxRetryAfter)
	}
	return nil
}

// checkCode rejects code that cannot be run and returns the failed Result to hand back.
func checkCode(code string, lim Limits) (Result, bool) {
	switch {
	case len(code) > lim.MaxCodeBytes:
		return failedBeforeRun(ErrTypeCodeTooLarge,
			fmt.Sprintf("the script is %d bytes; the limit is %d bytes", len(code), lim.MaxCodeBytes)), true
	case !utf8.ValidString(code):
		return failedBeforeRun(ErrTypeInvalidCode, "the script is not valid UTF-8 text"), true
	}
	return Result{}, false
}

func failedBeforeRun(errType, message string) Result {
	return Result{Logs: []string{}, Calls: []CallSummary{}, Error: &ErrorInfo{Type: errType, Message: message}}
}

// truncateUTF8 cuts s to at most n bytes without splitting a character.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
