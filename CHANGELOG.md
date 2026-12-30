# Changelog

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
The project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

<!-- towncrier release notes start -->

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
