# Pneumatube

Pneumatube is a self-hosted Model Context Protocol (MCP) server that lets a model run one short script over many tools.
Tool replies stay with the script. The model gets what the script returns, its logs, call summaries, and any error.

## When to use it

Use Pneumatube when your MCP client needs to make a chain of calls, join results, or pick a few fields from large replies.
This can help when the model has little room for tool results in its context.
A single small lookup needs no script. Use a direct tool for that, or when you want to approve each call before it runs.
If your model struggles to write or repair scripts, compare it with direct calls using the [benchmark](docs/benchmarking.md).
The 9B model tested got about half the questions right at best, with or without Pneumatube. Try a small model on your own questions first.
For a chain you run often, you can give the model a [reviewed script](docs/script-library.md) to run by name.

## Measured results

All measurements used a pre-release build of Pneumatube v1. Each question ran once per setup. Pneumatube changed how it handles concurrent calls and failures before 1.0.0. The effect on these results is unknown.

With 370 tools, the two larger local models read far fewer input tokens and finished sooner with Pneumatube. Codex and the 9B model took longer.
**With 30 tools, direct calls used fewer input tokens and took less time for the three local models and Codex.**

In Antigravity CLI, Pneumatube took longer at both tool counts with all four selections. The Helium High times at 30 tools both round to 23 seconds. Pneumatube generated more output tokens in all seven comparisons with complete counts. At both counts it used fewer input tokens with Gemini 4 Neon High and more with Helium High and Hydrogen High. It also used more with Carbon High at 30 tools. At 370 tools with Carbon High, the CLI omitted token counts for one Pneumatube question.

In Claude Code with native tool search off, Pneumatube took longer at both tool counts for all three models. For each model, the client estimated higher costs at 30 tools and lower costs at 370. At 370 tools, Opus went from 30 to 29 right. The comparison applies to that configuration. Actual charges were unmeasured.

The measurements for the local models and Codex are from December 27, 2026. The table shows averages per question with 370 tools for the two larger local models, which wrote Python scripts. Times are rounded to the nearest second.

| Model | Way of asking | Right | Input tokens | Seconds |
|---|---|---|---|---|
| Gemma 4 31B | direct | 27 of 30 | 166,210 | 62 |
| | Pneumatube | 29 of 30 | 10,991 | 25 |
| Muse Glimmer 1.5 30B | direct | 30 of 30 | 190,916 | 52 |
| | Pneumatube | 30 of 30 | 16,748 | 32 |

The questions were about made-up test records on a fake MCP server. With one run per question, the test cannot tell a small difference in scores from chance.
[Measured results](docs/results.md) has the 30-tool runs, a smaller local model, Codex, Claude Code, the Antigravity CLI runs, and the limits of these tests.

## Quick start

Run these three commands in Bash with Git, [Docker Engine 25.0 or newer and Compose 2.24.1 or newer](https://docs.docker.com/compose/install/),
[Go](https://go.dev/dl/) 1.26 or newer, and OpenSSL. Your user must be able to run `docker`.
The demo builds a dispatcher, a runner for each engine, and a fake MCP server with sample data.

```bash
git clone https://github.com/maxfield-allison/pneumatube.git && cd pneumatube
(set -eC; umask 077; \
  if [ ! -e deploy/compose/.env ] && [ ! -L deploy/compose/.env ]; then \
    token=$(openssl rand -hex 32) && \
    runner_secret=$(openssl rand -hex 32) && \
    printf 'PNEUMATUBE_SERVER_TOKEN=%s\nPNEUMATUBE_RUNNER_SECRET=%s\n' "$token" "$runner_secret" > deploy/compose/.env; \
  fi) && \
  docker compose -f deploy/compose/docker-compose.yml --profile demo up --build --detach --wait
(set -a; . ./deploy/compose/.env && go run ./cmd/mcpcall -url http://127.0.0.1:18787/mcp -token-env PNEUMATUBE_SERVER_TOKEN \
  execute '{"code":"const r = await list_items({status: \"open\"}); return r.items.length;"}')
```

The last command sends a ready-made script to Pneumatube without a model. It prints a reply with `"result":2`.
The dispatcher listens on `127.0.0.1:18787`. A missing or wrong token gets HTTP 401.
Point your MCP client at `http://127.0.0.1:18787/mcp` and send `Authorization: Bearer <token>` using the value of `PNEUMATUBE_SERVER_TOKEN`.

The start command creates the private `deploy/compose/.env` file if it is missing and reuses it on later runs.
If the start command stops after creating that file, run it again from the repository root.
Keep the file if the demo has already started. If the first attempt left an incomplete file and the demo
never started, fix the write error, delete the incomplete file and run the start command again.
If either required value is missing or empty, Compose reports `required variable ... is missing a value`.
A partly written value can pass this check.

To stop the demo, run this from the repository root.

```bash
docker compose -f deploy/compose/docker-compose.yml --profile demo down
```

The [Compose guide](docs/containers.md#stop-or-restart-the-demo) shows how to restart the demo or
[connect your own MCP server](docs/containers.md#connect-your-own-mcp-server).
To skip Docker, see [Run without containers](docs/serving.md#run-without-containers).

## One chain, before and after

Suppose the model needs the title and owner of one open item.

**Before.** Call `list_items`, read its reply to find the first item's owner ID, then call `get_user` and read the user reply. The model sees both replies.

**After.** Call `execute` with this TypeScript body. It runs both tools and returns the two fields.

```ts
const { items } = await list_items({ status: "open", limit: 1 });
const item = items[0];
if (!item) return null;
const user = await get_user({ id: item.owner_id });
return { title: item.title, owner: user.name };
```

## What the model sees

`search` shows matching function signatures. `describe` shows the arguments and return shape in more detail.
`execute` runs TypeScript, JavaScript, or Python, depending on which runners you configure.
Its reply includes the script's return value, logs, call summaries, and any error.
A profile can also expose [direct tools](docs/direct-tools.md) or [saved scripts](docs/script-library.md).

## How scripts are contained

The dispatcher holds upstream credentials and checks each call against the profile's policy and limits.
By default a profile shows only tools their server marks as read-only, and skips tools also marked destructive.
Pneumatube trusts those marks and cannot verify them. Give it read-only credentials for your tool servers.
A script can call every function its profile exposes, with arguments of its choice.

Keeping replies with the script saves context. It is not a privacy barrier because the script's logs, errors, and return value can carry tool data.

Deno restricts the script in a worker. Monty restricts it in a Python interpreter.
The default local runner is a process under the dispatcher's OS user. An engine escape can reach that user's files and network.
Trusted stdio upstream commands also run with the dispatcher's OS rights.
Use separate runner containers for scripts you do not trust. The Compose example puts runners on a private network with no route out.
Keep runner ports private. A shared secret proves both ends of a runner connection, but the stream is not encrypted.
See the [threat model](docs/threat-model.md) for the limits of each setup.

## Stability

| Stable in 1.x | Preview (experimental) |
|---|---|
| Core MCP tools, direct tools, profiles, hints, and the saved-script manifest | Result handles and peer lookup |
| Main CLI commands, MCP and health endpoints, and service image names | Full CPython runner and plan preview |
| Documented stable settings, reply fields, and metrics | Record and replay, audit, hint proposals, benchmarks, and savings estimates |

The [stability contract](docs/stability.md) lists which parts of each interface are covered.

## Documentation

See the [documentation index](docs/README.md) for guides grouped by reader.

| Use it | Run it | Contribute |
|---|---|---|
| [Function discovery](docs/discovery.md) | [Configuration and policy](docs/configuration.md) | [Development and CI](docs/development.md) |
| [Write and run scripts](docs/scripts.md) | [Serve an MCP client](docs/serving.md) | [Runner protocol](docs/runner-protocol.md) |
| [Direct tools](docs/direct-tools.md) | [Connect upstreams](docs/upstreams.md) | [Release artifacts](docs/release.md) |
| [Reviewed script library](docs/script-library.md) | [Profiles](docs/profiles.md) | [Benchmarking](docs/benchmarking.md) |
| [Hints and compact stubs](docs/hints.md) | [Containers and Kubernetes](docs/containers.md) | [Context payload measurements](docs/context-savings.md) |
| [Errors and retries](docs/errors.md) | [Observability](docs/observability.md) | [Return-hint proposals](docs/return-hint-proposals.md) |
| [Result handles](docs/result-handles.md) | [Threat model](docs/threat-model.md) | [Stability](docs/stability.md) |
| [Record and replay](docs/record-replay.md) | [Full CPython runner](docs/cpython.md) | |
| [Audit a result](docs/audit.md) | | |

## Development

Install Go 1.26 or newer, GNU Make, Python 3.11 or newer with `venv`, a C compiler
with C library headers, `curl`, and `unzip`.
Run `make tools` to install the pinned engines and Go checks.
Run `make` to lint, test, and build.
Run `make fake` to start a local fake MCP server with sample data.
See [Development and CI](docs/development.md) and [Contributing](CONTRIBUTING.md).

## Licence

Pneumatube is licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
