// Command clientbench compares model clients with and without Pneumatube in front of the
// bundled fake MCP server, on its invented data only. It is a development aid, not part of the
// product.
//
//	clientbench run --client claude --models sonnet,haiku --pneumatube ./pneumatube --out <dir>
//	clientbench run --client local --models a,b --endpoint http://host:port/v1 --api-key-env NAME ...
//	clientbench run --client codex --models <model> ...   # prints the command lines, runs nothing
//	clientbench run --client codex --codex-launcher cmd/clientbench/codex-isolated.sh ...
//	clientbench run --client agy --agy-launcher cmd/clientbench/agy-isolated.sh --agy-stand-in ...
//	clientbench table <results.json>...
//	clientbench cache <claude.json>   # what each run read from a cache another run filled
//
// The task files are read from examples/bench, so run it from the repository root. Every
// listener is on loopback and every process it starts ends with it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/maxfield-allison/pneumatube/cmd/internal/terminal"
	"github.com/maxfield-allison/pneumatube/internal/clientbench"
)

const (
	exitFailed = 1
	exitUsage  = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	out := &terminal.Writer{Destination: stdout}
	defer out.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
	stdout = out
	diagnostics := &terminal.Writer{Destination: stderr}
	defer diagnostics.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
	stderr = diagnostics
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: clientbench run|table|cache ...")
		return exitUsage
	}
	var err error
	switch args[0] {
	case "run":
		err = runCommand(ctx, args[1:], stdout, stderr)
	case "cache":
		err = cacheCommand(args[1:], stdout)
	case "table":
		err = tableCommand(args[1:], stdout)
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "clientbench: %v\n", err)
		return exitFailed
	}
	return 0
}

func tableCommand(paths []string, stdout io.Writer) error {
	if len(paths) == 0 {
		return errors.New("table needs at least one results file")
	}
	for _, path := range paths {
		f, err := clientbench.Load(path)
		if err != nil {
			return err
		}
		f.WriteTable(stdout)
		fmt.Fprintln(stdout)
	}
	return nil
}
