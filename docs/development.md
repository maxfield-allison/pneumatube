# Development

Install Go 1.26 or newer, GNU Make, Python 3.11 or newer with `venv`, a C compiler
with C library headers, `curl`, and `unzip`. On Debian or Ubuntu, install
`make python3 python3-venv gcc libc6-dev curl unzip` with your package manager.
The C compiler and headers are required by the race detector.

Make uses the `toolchain` version in [go.mod](../go.mod), even if a newer Go is
installed. Go downloads that version if needed. `make lint` and `make security`
look for the tools installed by `make tools` in `GOBIN` or the first `GOPATH`
entry's `bin` directory.

```bash
make tools  # install the linter, vulnerability scanner, the pinned Deno and the pinned Monty (into .tools/)
make        # lint, test and build
make test   # unit tests with the race detector
make fuzz   # run every fuzz target for 10 seconds each (FUZZTIME=2m changes it)
make soak DURATION=10m SESSIONS=16  # long load test of serve; SLOTS=n sets max_concurrent_scripts (default: SESSIONS)
make deno   # download only the pinned Deno, checking its SHA-256
make monty  # create only .tools/monty-venv with the pinned pydantic-monty, checking every file's hash
make lint-python # check the Python runner program with the pinned ruff (needs uvx or pipx)
make docker # build the dispatcher, runner (Deno), runner-python, runner-cpython and fake-upstream images
make help   # list targets
```

`make soak` starts the fake upstream and a real `serve` on a loopback port with the real Deno
runner, and drives them with up to 64 concurrent MCP client sessions sending a random mix of
`search`, `describe` and `execute` (scripts that call upstream functions one after another and in
parallel, throw, outlive `wall_time` or return too much). It prints the requests, errors by class,
execute latency percentiles, the log volume, and the process's goroutines, descriptors, heap and
runner processes at intervals. It fails on any unexpected reply and when goroutines, descriptors or
the live heap in the last quarter of the run have grown past a stated tolerance over the first. It
is Linux only and not part of `make test`, which runs the same checks on 8 sessions for a few
seconds (`cmd/pneumatube/load_linux_test.go`).

The code that reads input from a peer process, a model or an operator has native Go fuzz tests
(`FuzzFrameReader`, `FuzzParseTrace`, `FuzzLoad` and others, next to the code they test). Plain
`make test` only replays their seed inputs. `make fuzz` searches for new failing inputs, running
each target for `FUZZTIME` (default `10s`); an input that fails is saved under the package's
`testdata/fuzz` directory, where `make test` then keeps running it as a regression test.

### Continuous integration

The [GitHub workflow](../.github/workflows/ci.yml) checks the Go module graph,
runs Go and Python lint, runs the Go suite with the race detector, builds the CLI
and checks the release scripts and notices. It scans the source and dependencies.
On amd64 and arm64, the container job runs the Compose demo and verifies that the
dispatcher can execute a TypeScript and a Python script against the sample upstream.
It scans the demo images and, on amd64, the experimental CPython guest image.

The optional `PNEUMATUBE_DOCKER_TESTS=1 go test ./internal/remote/` suite also checks runner
isolation. Run it on a Docker host that can access the test checkout when changing the runner
protocol or Dockerfiles.

### Instrumenting the dispatcher

The dispatcher creates one [observer](../internal/observability/observer.go) for the process.
The observer owns its metrics and OpenTelemetry provider. The dispatcher owns the metrics
listener and shuts down the observer when serving ends.

```go
observer, err := observability.New(ctx, observability.Config{
    Profiles: []string{"default", "small"},
    TraceEndpoint: "http://127.0.0.1:4318/v1/traces",
})
// Handle err before serving.
scriptCtx, script := observer.StartScript(ctx, "small", "typescript")
callCtx, call := observer.StartCall(scriptCtx, "small", "typescript")
// Pass callCtx to the upstream operation.
call.End("ok")
script.End("ok")
// Mount observer.Handler() on the metrics listener.
// Call observer.Shutdown(ctx) with a bounded context when the server stops.
```

Call `End` once for each operation, including errors and refusals. Repeated calls are ignored.
Use `ObserveQueueWait` and `CountBusy` for queue waits and busy refusals.
