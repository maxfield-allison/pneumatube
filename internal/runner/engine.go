package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Engine names a runtime that runs scripts. Each engine has its own trusted runner program that
// the Supervisor starts once per script; the engines differ only in how that process is started.
type Engine string

// The engines.
const (
	// EngineDeno runs TypeScript and JavaScript in a Deno Worker with no permissions.
	EngineDeno Engine = "deno"
	// EnginePython runs Python in Monty, from a small Python program.
	EnginePython Engine = "python"
	// EngineCPython is selected only through Config.CPythonImage, never auto-discovered.
	EngineCPython Engine = "cpython"
)

var allEngines = []Engine{EngineDeno, EnginePython}

// AllEngines lists every engine, in the order a Supervisor prepares them.
func AllEngines() []Engine { return slices.Clone(allEngines) }

// ParseEngine reads an engine name.
func ParseEngine(name string) (Engine, error) {
	engine := Engine(strings.ToLower(strings.TrimSpace(name)))
	if slices.Contains(allEngines, engine) {
		return engine, nil
	}
	return "", fmt.Errorf("unknown engine %q: use deno or python", name)
}

// Languages lists the languages the engine runs.
func (e Engine) Languages() []Language {
	switch e {
	case EngineDeno:
		return []Language{TypeScript, JavaScript}
	case EnginePython, EngineCPython:
		return []Language{Python}
	}
	return nil
}

// EngineFor returns the engine that runs a language.
func EngineFor(lang Language) (Engine, bool) {
	for _, engine := range allEngines {
		if slices.Contains(engine.Languages(), lang) {
			return engine, true
		}
	}
	return "", false
}

// launcher is everything needed to start the runner program of one engine. It is the only part
// of a script run that differs between engines.
type launcher struct {
	engine Engine
	// program is the interpreter binary and script the runner program written for it.
	program string
	script  string
	// env is the whole environment of the runner process.
	env []string
	// args returns the command line for one run.
	args      func(lim Limits) []string
	container *cpythonLauncher
}

// findBesideExecutable checks the installation directory for a companion engine.
func findBesideExecutable(name string) (string, bool) {
	executable, err := os.Executable()
	if err != nil {
		return "", false
	}
	path := filepath.Join(filepath.Dir(executable), name)
	return path, isExecutableFile(path)
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// writeRunnerProgram writes an embedded runner program into dir and returns its path.
func writeRunnerProgram(dir, name string, source []byte) (string, error) {
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, source, 0o600); err != nil {
		return "", fmt.Errorf("writing the runner program: %w", err)
	}
	return path, nil
}

// outputOf runs a version probe and returns its trimmed standard output.
func outputOf(cmd *exec.Cmd) (string, error) {
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
