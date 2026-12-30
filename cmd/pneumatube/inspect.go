package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const inspectUsage = `Usage: pneumatube inspect --config <file> [--profile <name>] [--language typescript|javascript|python]
                          [--search <query>] [--limit n] [--describe name,name]
                          [--format full|compact]

Previews a profile's catalogue and function stubs. --profile selects the profile (default: the
default profile). Use --search for matching signatures or --describe for stubs (--format
overrides the configured stubs setting). With neither, inspect shows the number of functions
and the first page of signatures. Live search can add connecting functions and exclude saved
scripts published as tools.
Exit status: 0 on success, 1 when the upstream cannot be used, 2 on a usage or
configuration error, 3 when the selected language cannot run during inspection.

`

type inspectOptions struct {
	configPath string
	profile    string
	language   string
	search     string
	searchSet  bool
	limit      int
	describe   string
	describeOn bool
	format     string
}

// inspectCommand implements `pneumatube inspect`.
func inspectCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code, done := parseInspectFlags(args, stderr)
	if done {
		return code
	}
	s, err := openSessionProfile(ctx, opts.configPath, opts.profile, warnLogger(stderr))
	if err != nil {
		return reportSessionError(stderr, "inspect failed", err)
	}
	defer closeSession(s, stderr)

	lang, err := s.languageOrDefault(opts.language)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitUsage
	}
	format, err := s.formatOrDefault(opts.format)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: --format: %v\n", err)
		return exitUsage
	}
	engine, _ := runner.EngineFor(runner.Language(lang)) // lang is a language the catalogue knows
	engines := []runner.Engine{engine}
	if len(s.profile.Scripts) > 0 && engine != runner.EngineDeno {
		engines = append(engines, runner.EngineDeno)
	}
	runners := resolveRunners(ctx, s.cfg, warnLogger(stderr), engines, s.cfg.Limits.ConnectTimeout)
	defer func() {
		if cerr := runners.Close(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()
	if err := runners.requireLanguage(lang); err != nil {
		fmt.Fprintf(stderr, "pneumatube: inspect cannot use the selected language: %v\n", err)
		return exitCannotRun
	}
	withLibrary := slices.Contains(runners.Languages(), catalogue.TypeScript)
	discovery := server.ServingDiscovery(s.full, s.profile.Filter(), s.profile.Scripts, withLibrary, s.profile.ResultHandles)
	var sections []string
	switch {
	case opts.searchSet || opts.describeOn:
		if opts.searchSet {
			sections = append(sections, discovery.Search(opts.search, opts.limit, lang).Text())
		}
		if opts.describeOn {
			sections = append(sections, discovery.DescribeIn(splitNames(opts.describe), lang, format).Text())
		}
	default:
		sections = append(sections, fmt.Sprintf("%d functions\n", discovery.Len())+discovery.Search("", opts.limit, lang).Text())
	}
	fmt.Fprint(stdout, strings.Join(sections, "\n"))
	return exitOK
}

// parseInspectFlags reads the flags. When done is true the command is over and code is its exit code.
func parseInspectFlags(args []string, stderr io.Writer) (opts inspectOptions, code int, done bool) {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, inspectUsage); fs.PrintDefaults() }
	fs.StringVar(&opts.configPath, "config", "", "path of the YAML configuration file (required)")
	fs.StringVar(&opts.profile, "profile", "", "profile to show (default: the default profile)")
	fs.StringVar(&opts.language, "language", "", "typescript, javascript or python (default: the profile's default_language)")
	fs.StringVar(&opts.search, "search", "", "show matching signatures for this query")
	fs.IntVar(&opts.limit, "limit", 0, "most signatures to show (default and maximum are the search tool's)")
	fs.StringVar(&opts.describe, "describe", "", "show stubs for these comma-separated names")
	fs.StringVar(&opts.format, "format", "", "full or compact, for --describe (default: the profile's stubs setting)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitOK, true
		}
		return opts, exitUsage, true
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "search":
			opts.searchSet = true
		case "describe":
			opts.describeOn = true
		}
	})
	if opts.configPath == "" || fs.NArg() != 0 {
		fmt.Fprintf(stderr, "pneumatube: inspect needs --config <file> and no other arguments\n\n%s", inspectUsage)
		return opts, exitUsage, true
	}
	return opts, exitOK, false
}

// splitNames splits a comma-separated list, dropping empty entries.
func splitNames(list string) []string {
	var names []string
	for _, name := range strings.Split(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}
