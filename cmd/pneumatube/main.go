// Command pneumatube is the Pneumatube server and its operator tools.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/maxfield-allison/pneumatube/cmd/internal/terminal"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

// Exit codes. A script that ran and failed is exitScriptFailed; a problem with how the command
// was invoked or with its input files is exitUsage; a machine that cannot run scripts at all
// (for example no Deno, or no Python runner) is exitCannotRun.
const (
	exitOK           = 0
	exitScriptFailed = 1
	exitUsage        = 2
	exitCannotRun    = 3
	exitInterrupted  = 130
	// exitCheckFailed: the upstream could not be reached or used. A bad configuration is exitUsage.
	exitCheckFailed = 1
	// exitServeFailed: the server could not start serving or stopped on an error.
	exitServeFailed = 1
)

const usage = `Usage: pneumatube <command>

Commands:
  run       run a script file in the sandbox and print the result as JSON
  preview   check a snapshot proposal or a fixture script without writing
  check     validate the configuration and reach the upstream
  inspect   preview a profile's catalogue and function stubs
  hints     propose return types from recorded tool results
  savings   report context payload savings from execution logs
  runner    serve the sandbox to a dispatcher over TCP, for a network-less container
  serve     serve the search, describe and execute tools to MCP clients
  status    ask a running server how its upstreams and script slots are doing
  bench     compare plain tool calls with code mode for a model at a chat endpoint
  audit     replay a script and check its result values against recorded tool results
  version   print the build version

Run "pneumatube <command> -h" for its options.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes one command and returns the process exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	diagnostics := &terminal.Writer{Destination: stderr}
	defer diagnostics.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
	stderr = diagnostics
	if len(args) > 0 {
		if args[0] != "serve" {
			out := &terminal.Writer{Destination: stdout}
			defer out.Flush() //nolint:errcheck // the command is ending; nothing can act on a write error
			stdout = out
		}
		switch args[0] {
		case "version":
			if len(args) == 1 {
				fmt.Fprintln(stdout, version.Version)
				return exitOK
			}
		case "run":
			return runScript(ctx, args[1:], stdout, stderr)
		case "preview":
			return previewCommand(ctx, args[1:], stdout, stderr)
		case "check":
			return checkCommand(ctx, args[1:], stdout, stderr)
		case "inspect":
			return inspectCommand(ctx, args[1:], stdout, stderr)
		case "hints":
			return hintsCommand(args[1:], stdout, stderr)
		case "savings":
			return savingsCommand(ctx, args[1:], stdout, stderr)
		case "runner":
			return runRunnerService(ctx, args[1:], stdout, stderr)
		case "serve":
			return serveCommand(ctx, args[1:], stdout, stderr)
		case "status":
			return statusCommand(ctx, args[1:], stdout, stderr)
		case "bench":
			return benchCommand(ctx, args[1:], stdout, stderr)
		case "audit":
			return auditCommand(ctx, args[1:], stdout, stderr)
		}
	}
	fmt.Fprint(stderr, usage)
	return exitUsage
}
