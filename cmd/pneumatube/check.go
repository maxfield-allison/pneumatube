package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const checkUsage = `Usage: pneumatube check --config <file> [--profile <name>]

Validates the configuration, connects to the upstream, lists its tools and prints how many
there are and which function names had to be adjusted, and when the configuration names a hints
file, how many hints it holds and a warning for each that matches no function. With profiles it
then lists each one with its visible and hidden counts, default language, stub format and hint
warnings; --profile checks that one profile alone. It then reports each configured runner:
whether it is reachable and which languages are available during this check. For each profile
with a script library it lists every saved script as available or unavailable, with the first
reason it is unavailable.
Exit status: 0 when everything works, 1 when the upstream cannot be used, a runner service does
not answer or the default language cannot run, 2 when the configuration or the command line is
wrong.

`

// checkCommand implements `pneumatube check`.
func checkCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, checkUsage); fs.PrintDefaults() }
	configPath := fs.String("config", "", "path of the YAML configuration file (required)")
	profileName := fs.String("profile", "", "check this profile alone (default: the default profile, and a list of every profile)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if *configPath == "" || fs.NArg() != 0 {
		fmt.Fprintf(stderr, "pneumatube: check needs --config <file> and no other arguments\n\n%s", checkUsage)
		return exitUsage
	}

	s, err := openSessionProfile(ctx, *configPath, *profileName, warnLogger(stderr))
	if err != nil {
		return reportSessionError(stderr, "check failed", err)
	}
	defer closeSession(s, stderr)

	fmt.Fprintf(stdout, "configuration: ok\n")
	for _, source := range s.client.Names() {
		serverName, serverVersion := s.client.ServerInfo(source)
		fmt.Fprintf(stdout, "upstream %q: connected to %s %s\n", source, orUnknown(serverName), serverVersion)
	}
	fmt.Fprintf(stdout, "tools: %d functions from %d listed\n", s.full.Len(), s.full.Len()+len(s.skipped))
	if *profileName != "" {
		fmt.Fprintf(stdout, "profile: %s\n", s.profile.Name)
	}
	printVisibility(stdout, s.report)
	printReadDeclarations(stdout, s.profile.Policy.Reads, s.report.Reads, "")
	printAdjustments(stdout, s.full.Adjustments())
	printHints(stdout, s)
	printSkips(stdout, s)
	profiles := []*config.Profile{s.profile}
	if *profileName == "" {
		profiles = s.cfg.Profiles()
		printProfiles(stdout, s)
	}

	runners := resolveRunners(ctx, s.cfg, warnLogger(stderr), nil, 0)
	defer func() {
		if cerr := runners.Close(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()
	runners.printRunners(stdout)
	printScriptLibraries(stdout, s, profiles, slices.Contains(runners.Languages(), catalogue.TypeScript))
	if err := requireProfilesServing(runners, profiles); err != nil {
		fmt.Fprintf(stderr, "pneumatube: check failed: %v\n", err)
		return exitCheckFailed
	}
	return exitOK
}

// maxHiddenNamesShown bounds the names printed under each rule.
const maxHiddenNamesShown = 10

// ruleLabels describe each rule in the words an operator wrote the configuration in.
var ruleLabels = map[policy.Rule]string{
	policy.RuleDeny:       "deny list",
	policy.RuleNotAllowed: "not in the allow list",
	policy.RuleReadOnly:   "read-only default (not in allow_writes)",
}

// printVisibility says how many functions a model can see and which rule hid each of the rest.
func printVisibility(w io.Writer, report policy.Report) {
	fmt.Fprintf(w, "visible to a model: %d\n", report.Visible)
	fmt.Fprintf(w, "hidden by policy: %d\n", report.HiddenCount())
	for _, rule := range policy.Rules {
		names := report.Hidden[rule]
		if len(names) == 0 {
			continue
		}
		shown := names
		if len(shown) > maxHiddenNamesShown {
			shown = shown[:maxHiddenNamesShown]
		}
		more := ""
		if len(names) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(names)-len(shown))
		}
		fmt.Fprintf(w, "  %s: %d (%s%s)\n", ruleLabels[rule], len(names), strings.Join(shown, ", "), more)
	}
}

// printReadDeclarations says what policy.reads did, when the profile has any reads patterns: how
// many functions are reads by declaration, and a warning for each pattern that matched nothing,
// each function a pattern matched that stayed a write, and each declared function that
// allow_writes also names. indent prefixes every line.
func printReadDeclarations(w io.Writer, patterns []string, reads policy.ReadDeclarations, indent string) {
	if len(patterns) == 0 {
		return
	}
	fmt.Fprintf(w, "%sreads by declaration (policy.reads): %d\n", indent, len(reads.Declared))
	for _, pattern := range reads.Unmatched {
		fmt.Fprintf(w, "%s  warning: reads pattern %q matches no function\n", indent, pattern)
	}
	for i, refusal := range reads.Refused {
		if i == maxHiddenNamesShown {
			fmt.Fprintf(w, "%s  warning: and %d more functions a reads pattern matched stay writes\n", indent, len(reads.Refused)-i)
			break
		}
		fmt.Fprintf(w, "%s  warning: %s matched a reads pattern and was left as a write: %s\n", indent, refusal.Function, refusal.Reason)
	}
	for i, name := range reads.AlsoAllowWrites {
		if i == maxHiddenNamesShown {
			fmt.Fprintf(w, "%s  warning: and %d more declared reads are also named in allow_writes\n", indent, len(reads.AlsoAllowWrites)-i)
			break
		}
		fmt.Fprintf(w, "%s  warning: %s is in reads and allow_writes; reads decides its class\n", indent, name)
	}
}

func printAdjustments(w io.Writer, adjustments []catalogue.Adjustment) {
	if len(adjustments) == 0 {
		fmt.Fprintln(w, "adjusted names: none")
		return
	}
	fmt.Fprintf(w, "adjusted names: %d\n", len(adjustments))
	for _, a := range adjustments {
		// Tool names come from the upstream and may hold control characters, so they are quoted.
		fmt.Fprintf(w, "  %q -> %s (%s)\n", a.Tool, a.Function, a.Reason)
	}
}

// printHints reports the hints file, when there is one, and warns about each hint that matches no
// function. A catalogue changes with the upstream, so an unmatched hint is a warning, not a failure.
func printHints(w io.Writer, s *session) {
	hints := s.profile.Hints()
	if hints == nil {
		return
	}
	unmatched := s.full.UnmatchedHints(hints)
	fmt.Fprintf(w, "hints: %d from %s, %d match no function\n", hints.Len(), s.profile.HintsPath(), len(unmatched))
	for _, pattern := range unmatched {
		fmt.Fprintf(w, "  warning: hint %q matches no function\n", pattern)
	}
}

// printProfiles lists each profile of a configuration that has named ones: what it shows, how it
// writes stubs, and its hint warnings. The default profile is the top-level settings alone, so a
// configuration without named profiles has nothing more to say about it.
func printProfiles(w io.Writer, s *session) {
	if len(s.cfg.Profiles()) < 2 {
		return
	}
	base := catalogue.Build(s.cfg.UpstreamLabel(), s.tools)
	fmt.Fprintln(w, "profiles:")
	for _, p := range s.cfg.Profiles() {
		full := base.OnlyUpstreams(p.Upstreams).WithHints(p.Hints())
		_, report := p.Filter().Apply(full)
		fmt.Fprintf(w, "  %s: %d functions visible, %d hidden; default language %s, stubs %s\n",
			p.Name, report.Visible, report.HiddenCount(), p.DefaultLanguage, p.Stubs)
		printReadDeclarations(w, p.Policy.Reads, report.Reads, "    ")
		if p.Hints() == nil {
			continue
		}
		unmatched := full.UnmatchedHints(p.Hints())
		fmt.Fprintf(w, "    hints: %d from %s, %d match no function\n", p.Hints().Len(), p.HintsPath(), len(unmatched))
		for _, pattern := range unmatched {
			fmt.Fprintf(w, "    warning: hint %q matches no function\n", pattern)
		}
	}
}

// printScriptLibraries lists each saved script of each profile that has a library, as available or
// as unavailable with the first reason, which is the text the server logs. Each profile's catalogue
// is built as the server builds it, from the tools the session listed. canRunTypeScript says
// whether a runner serves TypeScript; without one every script is unavailable for that reason.
func printScriptLibraries(w io.Writer, s *session, profiles []*config.Profile, canRunTypeScript bool) {
	base := catalogue.Build(s.cfg.UpstreamLabel(), s.tools)
	for _, p := range profiles {
		if len(p.Scripts) == 0 {
			continue
		}
		verdicts := scriptlibrary.WithoutTypeScript(p.Scripts)
		if canRunTypeScript {
			full := base.OnlyUpstreams(p.Upstreams).WithHints(p.Hints())
			visible, _ := server.VisibleUpstream(full, p.Filter(), p.ResultHandles)
			_, _, verdicts = scriptlibrary.Discover(p.Scripts, full, visible, p.Filter())
		}
		available := 0
		for _, v := range verdicts {
			if v.Available {
				available++
			}
		}
		fmt.Fprintf(w, "script library, profile %s: %d of %d saved scripts available\n", p.Name, available, len(verdicts))
		for _, v := range verdicts {
			if v.Available {
				fmt.Fprintf(w, "  %s: available\n", v.Script)
				continue
			}
			fmt.Fprintf(w, "  %s: unavailable: %s\n", v.Script, v.Reason)
		}
	}
}

func printSkips(w io.Writer, s *session) {
	if len(s.skipped) == 0 {
		return
	}
	fmt.Fprintf(w, "skipped tools: %d\n", len(s.skipped))
	for _, skip := range s.skipped {
		fmt.Fprintf(w, "  %q: %s\n", skip.Tool, skip.Reason)
	}
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "an unnamed server"
	}
	return s
}

// warnLogger logs warnings and errors to w. Debug output stays off so that nothing but
// operational events reach the terminal.
func warnLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// reportSessionError prints a plain failure message and returns the exit code for it.
func reportSessionError(stderr io.Writer, what string, err error) int {
	fmt.Fprintf(stderr, "pneumatube: %s: %v\n", what, err)
	var problem *configProblem
	if errors.As(err, &problem) {
		return exitUsage
	}
	return exitCheckFailed
}

func closeSession(s *session, stderr io.Writer) {
	if err := s.Close(); err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
	}
}
