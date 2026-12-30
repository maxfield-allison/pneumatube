package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/recording"
)

func hintsCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hints", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: pneumatube hints <recording.json> ...")
		fmt.Fprintln(stderr, "Write a proposal of return types from successful recorded calls as hints_file YAML.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return exitUsage
	}

	var observations catalogue.ObservedHints
	for index, path := range fs.Args() {
		if err := observeRecording(path, &observations); err != nil {
			fmt.Fprintf(stderr, "pneumatube: hints: input %d (%.96q): %v\n", index+1, filepath.Base(path), err)
			return exitUsage
		}
	}
	data, err := observations.Proposal()
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: hints: %v\n", err)
		return exitUsage
	}
	if _, err := stdout.Write(data); err != nil {
		fmt.Fprintf(stderr, "pneumatube: writing hints: %v\n", err)
		return exitCannotRun
	}
	return exitOK
}

func observeRecording(path string, observations *catalogue.ObservedHints) error {
	trace, err := recording.Load(path)
	if err != nil {
		// Decoder and schema errors can quote untrusted keys and values.
		switch {
		case errors.Is(err, os.ErrNotExist):
			return errors.New("recording was not found")
		case errors.Is(err, os.ErrPermission):
			return errors.New("recording is not readable")
		default:
			return errors.New("invalid or unsupported recording")
		}
	}
	for _, call := range trace.Calls {
		if call.Result == nil {
			continue
		}
		if err := observations.Observe(call.Function, call.Result); err != nil {
			return fmt.Errorf("%s: %w", call.Function, err)
		}
	}
	return nil
}
