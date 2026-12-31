# Changelog

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
The project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

<!-- towncrier release notes start -->

## [1.0.1]

### Fixed

- Command output now escapes text-direction controls, line and paragraph
  separators, and invalid UTF-8.
- Loading a tool list stays fast when many long tool names collide.
- An error is no longer matched to a listed call when the run made more calls than
  the reply lists, because the failing call may be one of those left out.
- An `execute` reply warns when an inline Python result contains an integer
  outside JavaScript's safe range. The reply is exact, but a JavaScript client may round it.
- The `mcpcall` development client stops at 100 pages or 5,000 tools.
- The Kubernetes runner network policy leaves out an empty rule list that made
  `kubectl apply` report a change each time. It still blocks all egress.

## [1.0.0]

### Tool discovery and scripts

- Connect one or more MCP servers and let clients search for tools, read their
  schemas, and call them from one TypeScript, JavaScript, or Python script.
- Publish selected upstream tools directly or offer reviewed scripts by name.
  Use profiles to give clients different upstreams, tool policies, and limits.

### Running Pneumatube

- Inspect tools, check configuration, run scripts from the CLI, or serve MCP
  over stdio or HTTP.
- Run scripts with Deno or Monty, locally or through separate runner services.
  The container examples include a dispatcher, runners, and a sample upstream.
- Configure tool access, read retries, authentication, resource limits, and
  health endpoints. Inspect status, logs, and Prometheus metrics.

### Experimental

- Record and replay runs, audit recordings, generate tool hints, benchmark MCP
  clients, estimate usage savings, and preview plans.
- Try the full CPython guest, result handles and peer sharing, search routes,
  next-step hints, repair suggestions, configurable core tool visibility,
  sampling, tracing, and usage estimates. See the
  [1.x stability commitments](docs/stability.md) for each interface's status.
