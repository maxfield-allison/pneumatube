# Compare model clients on the fake upstream

Run `go run ./cmd/clientbench` from the repository root. Use a Pneumatube binary built
from the same checkout. Every run serves invented records from a loopback MCP endpoint.
Local runs use an OpenAI-compatible `POST /chat/completions` endpoint. The commands below
use a loopback endpoint and an invented model name. A stand-in endpoint can answer these
requests without running a model.

| Flag | Effect |
| --- | --- |
| `--task-file FILE` | Run a YAML task suite with any client. The supplied tasks run at both record sizes (0 and 4,000 bytes of padding). Without this flag, the bundled single lookup runs without padding and the bundled chain tasks run at both sizes. `--only` filters the selected suite by task ID. |
| `--extra-tools 0,340` | Measure each size with both 30 and 370 upstream tools. The numbers are additions to the fixture's 30 tools. In local runs, fixture names fit the chat API and simulated operations carry read-only annotations so the whole catalogue is eligible. |
| `--plain-max-tools N` | Offer at most N tools to the local plain arm. The default is 64. The task's named tools come first when the catalogue is capped. The benchmark warns when it omits visible tools and records the visible and offered counts. Use 370 to offer the entire larger fixture. |
| `--modes LIST` | Local modes are `plain`, `code-typescript`, `code-javascript` and `code-python`. The default is `plain,code-typescript`. Named code modes require their runner. |
| `--pneumatube-profile-file FILE` | Merge a YAML configuration fragment into the generated server configuration for a second copy of each selected code mode. The baseline and plain arm use the generated fixture configuration. The fragment takes ordinary top-level configuration keys, with the upstream supplied by the benchmark. |
| `--script-library-file FILE` | Set `script_library_file` in that additional configuration, overriding the fragment's value when both are supplied. The file is a reviewed JSON manifest. Its scripts require the TypeScript runner. |
| `--arm-label LABEL` | Label the additional code arm. The default label is `profiled`. When several code modes are selected, the mode name is appended to each profile label. |
| `--profile-only` | Run the additional code arm without the baseline and plain arms, for comparing with results already on file. |
| `--no-server-instructions` | Omit MCP initialization instructions from code-mode system prompts. The plain arm receives no Pneumatube instructions. |

## Python and profile examples

Install the engines and build the CLI before running the benchmarks. If you already
have the engines, set the variables to their installed paths. Benchmarks using the fake
upstream clear inherited Pneumatube server settings so the fixture and selected profile
control the comparison.

```sh
make deno monty build
export PNEUMATUBE_DENO="$PWD/.tools/deno"
export PNEUMATUBE_PYTHON="$PWD/.tools/monty-venv/bin/python"
```

```sh
go run ./cmd/clientbench run --client local --pneumatube ./pneumatube \
  --models fixture-model --endpoint http://127.0.0.1:8080/v1 --repeat 1 \
  --task-file examples/bench/chain-tasks.yaml --extra-tools 0,340 \
  --plain-max-tools 370 --modes plain,code-python --out ./bench-python
```

Save this fragment as `profile.yaml` in the repository root to measure the
status tool.

```yaml
server:
  status_tool: true
```

To measure a library too, set `script_library_file` to a manifest that uses
functions from the benchmark fixture. Relative library and hint paths in the YAML
resolve beside the fragment. The separate `--script-library-file` flag takes a
path relative to the invoking directory. See the [script library documentation](../../docs/script-library.md)
for the manifest and source hashes.

```sh
go run ./cmd/clientbench run --client local --pneumatube ./pneumatube \
  --models fixture-model --endpoint http://127.0.0.1:8080/v1 --repeat 1 \
  --task-file examples/bench/chain-tasks.yaml --modes code-typescript \
  --pneumatube-profile-file ./profile.yaml --arm-label status --out ./bench-status

go run ./cmd/clientbench table ./bench-python/local.json ./bench-status/local.json
```

The table uses arm labels for its comparison columns. The local JSON records
each run's label, mode, model, build version, visible and offered tool counts,
instruction setting and SHA-256 settings digest. The digest covers measured
settings and prompts, the tasks, catalogue size and the profile fragment with
its referenced library manifests and hints. The manifests pin script source
hashes. The digest excludes generated loopback addresses and output paths.
Each run links to its raw benchmark report under the output directory.

## Codex with its native prompt and shell

Without `--codex-launcher`, this prints the commands only.

```sh
go run ./cmd/clientbench run --client codex --pneumatube ./pneumatube \
  --models fixture-model --task-file examples/bench/chain-tasks.yaml \
  --only chain-3 --codex-native-shell --out ./bench-codex
```

For a run that starts Codex, `--codex-launcher cmd/clientbench/codex-isolated.sh` uses
Bubblewrap with an empty working directory, a separate PID namespace and a
cleared environment. Set `CODEX_BIN_DIR` to the standalone Codex installation and
`CODEX_BENCH_LOGIN` to a dedicated benchmark sign-in directory. The launcher configures a read-only shell permission profile that excludes
the sign-in directory and disables shell networking. Codex ignores user configuration and
rules, and receives its own base prompt. With `CODEX_BENCH_DRY_RUN=1`, the
launcher prints the Bubblewrap command line without starting Codex. The
clientbench dry run also works without a sign-in or a Codex binary.

## Antigravity with an offline model fixture

Antigravity (`agy`) discovers tools through its own lookup system. In the
`direct` arm it connects to the fake MCP server. In the `pneumatube` arm it
connects to Pneumatube in front of the same fixture. Omit `--agy-launcher` to
print one command per planned run without starting Antigravity or Docker.

The offline run needs Docker with `python:3.13-slim` already available locally,
Linux builds of `agy`, `pneumatube`, and `fakemcp`, and the pinned Linux Deno
binary. Set `AGY_BIN`, `AGY_FAKEMCP`, and `AGY_DENO` to the corresponding
executables. `AGY_BOX_SUFFIX` labels the disposable Docker resources.

```sh
make deno
go build -o ./pneumatube ./cmd/pneumatube
go build -o ./fakemcp ./cmd/fakemcp

AGY_BIN=/path/to/agy AGY_FAKEMCP=./fakemcp AGY_DENO=./.tools/deno AGY_BOX_SUFFIX=offline \
  go run ./cmd/clientbench run --client agy --agy-launcher cmd/clientbench/agy-isolated.sh \
    --agy-stand-in --models gemini-3.8-flash-low --pneumatube ./pneumatube \
    --only count-open --repeat 1 --out ./bench-agy-offline

go run ./cmd/clientbench table ./bench-agy-offline/agy.json
```

`--agy-stand-in` passes `--stand-in` to the launcher. The scripted model makes
one fixture tool call and returns a fixed answer. This checks the connection,
tool permissions, scoring, and result recording without testing model quality.

For a model run, omit `--agy-stand-in`, use a different output directory, and
provide `GEMINI_API_KEY` in the environment. The launcher sends the key into
the box over standard input. The box has no host directory mounts. Its only
route out is a proxy that accepts TLS connections to
`generativelanguage.googleapis.com:443`. The tool hook refuses built-in shell,
file, web search, and subagent actions, allowing only fixture tool calls and
reads of their tool definitions. The launcher removes its Docker containers and
volumes after each turn.

`agy.json` reports input tokens including cache reads, output tokens as reported
by Antigravity, and thinking tokens as a subset of output. An empty answer or
refused tool fails the score. A rate limit records the affected cell and pauses
the benchmark. Run the same command with the same `--out` to retry that cell
and continue, subject to the usual `--extra-runs` budget.
