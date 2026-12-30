package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/remote"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const runnerUsage = `Usage: pneumatube runner --listen host:port [--engines deno,python] [--max-concurrent N] [--max-frame-bytes N]
       pneumatube runner --listen 127.0.0.1:7600 --cpython-image sha256:<64 lowercase hex digits>
       pneumatube runner --probe host:port

Serves the script sandbox over TCP so a dispatcher in another container can run scripts in it.
Each connection carries one script; the service runs it in a fresh process, relays the
script's function calls to the dispatcher and returns the result. The service holds no upstream
credentials and makes no outbound connection. Set PNEUMATUBE_RUNNER_SECRET or its _FILE form on
the service and configure the same secret on the dispatcher. This authenticates the start of the
connection. The stream is plaintext, so expose the runner only to the dispatcher.

--engines says what the service serves: deno runs typescript and javascript, python runs
python. Each engine named must be installed, or the service does not start. Without the flag the
service serves every engine it finds. A request for a language the service does not serve is
refused with an error that names what it does serve.

--cpython-image instead serves only python using full CPython in an isolated workload. It
requires a locally present image ID, the system Docker CLI, and a registered runsc runtime.
It never falls back to another runtime or local Python. This mode requires a numeric loopback
listen address and is mutually exclusive with --engines. It uses the local Docker socket;
neither that socket nor the supervisor nonce is passed into the guest.

With --probe the command asks the service at the address whether it is up and exits 0 if it
answers, which is what a container health check needs.

Exit status: 0 after a clean shutdown or a successful probe, 1 when the probe gets no answer,
2 on a usage error, 3 when the service cannot start (an engine is missing or the address is taken).

`

// probeTimeout bounds the probe command.
const probeTimeout = 5 * time.Second

// runnerOptions holds the parsed flags of the runner command.
type runnerOptions struct {
	// engines is the parsed --engines value; empty means every engine found.
	engines              []runner.Engine
	listen               string
	probe                string
	maxConcurrent        int
	maxConnections       int
	allowUnauthenticated bool
	maxFrameBytes        int
	cpythonImage         string
	ceilings             runner.Limits
}

// runRunnerService implements `pneumatube runner`.
func runRunnerService(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code, done := parseRunnerFlags(args, stderr)
	if done {
		return code
	}
	key, err := config.ResolveRunnerSecret(nil)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitUsage
	}
	if opts.probe != "" {
		return probeRunner(ctx, remote.ClientConfig{Addr: opts.probe, Secret: key}, stdout, stderr)
	}
	if key.IsEmpty() && !opts.allowUnauthenticated {
		// Pin localhost to a numeric address so a name lookup cannot expose an open listener.
		host, port, splitErr := net.SplitHostPort(opts.listen)
		if splitErr == nil && strings.EqualFold(host, "localhost") {
			opts.listen = net.JoinHostPort("127.0.0.1", port)
		}
		if !numericLoopback(opts.listen) {
			fmt.Fprintln(stderr, "pneumatube: refusing to listen beyond loopback without a runner secret; set PNEUMATUBE_RUNNER_SECRET or PNEUMATUBE_RUNNER_SECRET_FILE, or opt out with --allow-unauthenticated or PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true")
			return exitUsage
		}
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	sup, err := runner.New(runner.Config{Engines: opts.engines, CPythonImage: opts.cpythonImage, Logger: logger})
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: cannot start the sandbox: %v\n", err)
		return exitCannotRun
	}
	defer func() {
		if cerr := sup.Close(); cerr != nil {
			fmt.Fprintf(stderr, "pneumatube: %v\n", cerr)
		}
	}()
	svc, err := remote.NewService(sup, remote.ServiceConfig{
		MaxConcurrent: opts.maxConcurrent, MaxConnections: opts.maxConnections, MaxFrameBytes: opts.maxFrameBytes,
		Ceilings: opts.ceilings, Secret: key, Logger: logger,
	})
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitUsage
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", opts.listen)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: listening on %s: %v\n", opts.listen, err)
		return exitCannotRun
	}
	if key.IsEmpty() && !isLoopbackAddr(ln.Addr()) {
		logger.Warn("runner service is listening beyond loopback without authentication; set "+config.RunnerSecretEnv+" or its _FILE form",
			"addr", ln.Addr().String())
	}
	logger.Info("runner service listening", "addr", ln.Addr().String(), "max_concurrent", opts.maxConcurrent, "languages", languageNames(sup.Languages()))
	if err := svc.Serve(ctx, ln); err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitCannotRun
	}
	logger.Info("runner service stopped")
	return exitOK
}

// probeRunner asks the service at addr whether it answers.
func probeRunner(ctx context.Context, cfg remote.ClientConfig, stdout, stderr io.Writer) int {
	client, err := remote.NewClient(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: --probe: %v\n", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		fmt.Fprintf(stderr, "pneumatube: %v\n", err)
		return exitScriptFailed
	}
	fmt.Fprintln(stdout, "ok")
	return exitOK
}

// parseRunnerFlags reads the flags of the runner command. When done is true the command is over
// and code is its exit code.
func parseRunnerFlags(args []string, stderr io.Writer) (opts runnerOptions, code int, done bool) {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, runnerUsage)
		fs.PrintDefaults()
	}
	fs.StringVar(&opts.listen, "listen", "", "address to serve on, as host:port (required unless --probe)")
	engines := fs.String("engines", "", "engines to serve, comma separated: deno (typescript, javascript) and python (default: every engine found)")
	fs.StringVar(&opts.cpythonImage, "cpython-image", "", "serve only Python through this local sha256 image ID under mandatory runsc (exclusive with --engines)")
	fs.StringVar(&opts.probe, "probe", "", "ask the service at this host:port whether it is up, then exit")
	fs.IntVar(&opts.maxConcurrent, "max-concurrent", remote.DefaultMaxConcurrent, "scripts to run at once; more are refused as busy")
	fs.BoolVar(&opts.allowUnauthenticated, "allow-unauthenticated", os.Getenv("PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED") == "true", "allow listening beyond loopback without a secret")
	fs.IntVar(&opts.maxConnections, "max-connections", remote.DefaultMaxConnections, "largest number of open connections, including probes and executions")
	fs.IntVar(&opts.maxFrameBytes, "max-frame-bytes", remote.DefaultMaxFrameBytes, "largest frame accepted or sent, in bytes")
	ceilings := remote.DefaultCeilings()
	fs.DurationVar(&opts.ceilings.WallTime, "max-wall-time", ceilings.WallTime, "maximum requested script wall time")
	fs.DurationVar(&opts.ceilings.CallTimeout, "max-call-timeout", ceilings.CallTimeout, "maximum requested time for one tool call")
	fs.IntVar(&opts.ceilings.MaxCalls, "max-calls", ceilings.MaxCalls, "maximum requested number of tool calls")
	fs.IntVar(&opts.ceilings.MaxParallelCalls, "max-parallel-calls", ceilings.MaxParallelCalls, "maximum requested parallel tool calls")
	fs.IntVar(&opts.ceilings.MaxCodeBytes, "max-code-bytes", ceilings.MaxCodeBytes, "maximum requested script source bytes")
	fs.IntVar(&opts.ceilings.MaxResultBytes, "max-result-bytes", ceilings.MaxResultBytes, "maximum requested script result bytes")
	fs.IntVar(&opts.ceilings.MaxLogBytes, "max-log-bytes", ceilings.MaxLogBytes, "maximum requested script log bytes")
	fs.IntVar(&opts.ceilings.MaxHeapMiB, "max-heap-mib", ceilings.MaxHeapMiB, "maximum requested interpreter heap in MiB")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitOK, true
		}
		return opts, exitUsage, true
	}
	parsed, enginesErr := parseEngines(*engines)
	enginesSet := false
	cpythonSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "engines" {
			enginesSet = true
		}
		if f.Name == "cpython-image" {
			cpythonSet = true
		}
	})
	opts.engines = parsed
	switch {
	case cpythonSet && opts.cpythonImage == "":
		fmt.Fprintln(stderr, "pneumatube: --cpython-image requires a nonempty pinned image ID")
	case opts.cpythonImage != "" && (enginesSet || opts.probe != ""):
		fmt.Fprintln(stderr, "pneumatube: --cpython-image is mutually exclusive with --engines and --probe")
	case opts.cpythonImage != "" && !validCPythonImage(opts.cpythonImage):
		fmt.Fprintln(stderr, "pneumatube: --cpython-image requires sha256: followed by 64 lowercase hex digits")
	case opts.cpythonImage != "" && !numericLoopback(opts.listen):
		fmt.Fprintln(stderr, "pneumatube: --cpython-image requires a numeric loopback --listen address (for example 127.0.0.1:7600)")
	case enginesErr != nil:
		fmt.Fprintf(stderr, "pneumatube: --engines: %v\n\n%s", enginesErr, runnerUsage)
	case fs.NArg() != 0:
		fmt.Fprintf(stderr, "pneumatube: unexpected argument %q\n\n%s", fs.Arg(0), runnerUsage)
	case (opts.listen == "") == (opts.probe == ""):
		fmt.Fprintf(stderr, "pneumatube: give exactly one of --listen and --probe\n\n%s", runnerUsage)
	case opts.maxConnections < 1:
		fmt.Fprintln(stderr, "pneumatube: --max-connections must be at least 1")
	case opts.maxConcurrent < 1:
		fmt.Fprintf(stderr, "pneumatube: --max-concurrent must be at least 1\n\n%s", runnerUsage)
	default:
		return opts, exitOK, false
	}
	return opts, exitUsage, true
}

func numericLoopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func validCPythonImage(image string) bool {
	if !strings.HasPrefix(image, "sha256:") || len(image) != 71 {
		return false
	}
	for _, c := range image[7:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// parseEngines reads a comma-separated engine list. An empty string means no restriction.
func parseEngines(list string) ([]runner.Engine, error) {
	if strings.TrimSpace(list) == "" {
		return nil, nil
	}
	var engines []runner.Engine
	for _, name := range strings.Split(list, ",") {
		engine, err := runner.ParseEngine(name)
		if err != nil {
			return nil, err
		}
		engines = append(engines, engine)
	}
	return engines, nil
}

// languageNames lists languages as strings, for a log line.
func languageNames(languages []runner.Language) []string {
	names := make([]string, len(languages))
	for i, l := range languages {
		names[i] = string(l)
	}
	return names
}
