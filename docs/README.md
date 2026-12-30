# Pneumatube documentation

Start with the [quick start](../README.md#quick-start) to run the local demo.

## Use it

- [Function discovery and stubs](discovery.md) covers search, names, and result shapes.
- [Writing and running scripts](scripts.md) covers the languages and the fixture CLI.
- [Hints and compact stubs](hints.md) shows how to describe return values.
- [Direct tools](direct-tools.md) covers calls made without a script.
- [Reviewed script library](script-library.md) covers saving scripts and running them by name.
- [Errors and retries](errors.md) explains failures, repair hints, and partial results.
- [Result handles](result-handles.md) shows how to pass a value between scripts.
- [Record and replay](record-replay.md) shows how to capture a read and replay it offline.
- [Audit a result](audit.md) checks which values match recorded tool results.

## Run it

- [Configuration and policy](configuration.md) covers YAML, limits, and which functions a script can call.
- [Serving and operator commands](serving.md) covers client setup, authentication, and status.
- [MCP upstreams](upstreams.md) covers HTTP, stdio, credentials, and connection recovery.
- [Profiles](profiles.md) gives different clients different views.
- [Containers and Kubernetes](containers.md) covers both examples and runner placement.
- [Observability](observability.md) covers logs, metrics, traces, and health.
- [Threat model](threat-model.md) explains where to put trust and what the runners can reach.
- [Full CPython runner](cpython.md) covers the experimental gVisor-based runner.

## Contribute

- [Development and CI](development.md) covers builds, checks, fuzzing, and load tests.
- [Release artifacts](release.md) covers build outputs, notices, and verification.
- [Stability](stability.md) lists the interfaces covered in 1.x.
- [Runner protocol](runner-protocol.md) describes messages between dispatcher and runner.
- [Measured results](results.md) shows direct tool use and Pneumatube on the same questions.
- [Benchmarking](benchmarking.md) compares tool use on the same tasks.
- [Context payload measurements](context-savings.md) explains what to count from logs.
- [Return-hint proposals](return-hint-proposals.md) shows how to turn observed shapes into candidate hints.
- [Contributing](../CONTRIBUTING.md) explains how to submit changes.
