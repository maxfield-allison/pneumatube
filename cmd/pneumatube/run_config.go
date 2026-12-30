package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// runWithConfig runs the script with the upstream's tools as its functions. It runs it through
// the server's own script path and prints the reply the execute tool would send, so an operator
// sees exactly what a model sees: the error's function, stub, source and hint included.
func runWithConfig(ctx context.Context, opts scriptOptions, script string, stdout, stderr io.Writer) int {
	logger := warnLogger(stderr)
	s, err := openSessionProfile(ctx, opts.config, opts.profile, logger)
	if err != nil {
		return reportSessionError(stderr, "run failed", err)
	}
	defer closeSession(s, stderr)

	if opts.capture != nil {
		for _, function := range s.catalogue.Functions() {
			if function.Class != catalogue.ClassRead || (function.Annotations.Destructive != nil && *function.Annotations.Destructive) {
				fmt.Fprintf(stderr, "pneumatube: --record requires a read-only profile, which excludes %s\n", function.Name)
				return exitUsage
			}
		}
	}

	language := opts.language
	if language == "" {
		language = runner.Language(s.profile.DefaultLanguage)
	}
	engine, ok := runner.EngineFor(language)
	if !ok {
		fmt.Fprintf(stderr, "pneumatube: scripts can run in typescript, javascript or python; pass --language (default_language is %q)\n", s.profile.DefaultLanguage)
		return exitUsage
	}
	runners := resolveRunners(ctx, s.cfg, logger, []runner.Engine{engine}, s.cfg.Limits.ConnectTimeout)
	defer func() {
		if cerr := runners.Close(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()
	if err = runners.requireLanguage(catalogue.Language(language)); err != nil {
		fmt.Fprintf(stderr, "pneumatube: cannot start the sandbox: %v\n", err)
		return exitCannotRun
	}

	serverOpts := s.serverOptions(runners)
	serverOpts.Logger = logger
	if opts.capture != nil {
		serverOpts.Executor = opts.capture.Wrap(serverOpts.Executor)
	}
	serverOpts.DefaultLanguage = catalogue.Language(language)
	if opts.timeoutSet {
		serverOpts.Limits.WallTime = opts.timeout
	}
	srv, err := server.New(serverOpts, s.tools)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: run failed: %v\n", err)
		return exitUsage
	}
	defer srv.Kill()
	reply := srv.RunScript(ctx, string(language), script)

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // as the execute tool writes it: a model is not sent ">" for ">"
	if err := enc.Encode(reply); err != nil {
		fmt.Fprintf(stderr, "pneumatube: writing the result: %v\n", err)
		return exitCannotRun
	}
	if !publishRecording(opts.capture, stderr) {
		return exitCannotRun
	}
	switch {
	case reply.OK:
		return exitOK
	case reply.Error != nil && reply.Error.Type == server.ErrTypeUnavailable:
		return exitCannotRun
	}
	return exitScriptFailed
}
