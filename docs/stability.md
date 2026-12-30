# What 1.x keeps stable

These commitments apply from the first public release.

If you build on a part marked **stable**, a 1.x upgrade should not break you. A part marked
**experimental** can change or disappear in any release.

## How a stable item changes

A stable item is first deprecated: a minor release keeps it working, records the deprecation in the
changelog and warns at startup. The next major release may remove it.

A minor release may add settings, reply fields and values, error codes, metrics and metric label
values. Clients must ignore the ones they do not know.

## Commands and flags

| Command | Flags and arguments | Status |
|---|---|---|
| `run` | `--language` (required unless `--config` or `--replay` supplies it), `--timeout`, `--config`, `--profile`, `--runner`, `--fixture`. One script file | stable |
| `run` | `--record`, `--replay` | experimental: the recording format has no promise yet |
| `check` | `--config`, `--profile` | stable |
| `inspect` | `--config`, `--profile`, `--language`, `--search`, `--limit`, `--describe`, `--format` | stable |
| `serve` | `--config`, `--listen`, `--stdio`, `--log-format`, `--profile` | stable |
| `runner` | `--listen`, `--engines`, `--probe`, `--max-concurrent`, `--max-connections`, `--max-frame-bytes`, `--allow-unauthenticated` | stable |
| `runner` | `--max-wall-time`, `--max-call-timeout`, `--max-calls`, `--max-parallel-calls`, `--max-code-bytes`, `--max-result-bytes`, `--max-log-bytes`, `--max-heap-mib` | stable |
| `runner` | `--cpython-image` | experimental: full CPython runner |
| `status` | `--config`, `--address`, `--json`, `--timeout` | stable |
| `version` | none | stable |
| `preview` | `--fixture`, `--snapshot-facts`, `--snapshot-name`, `--session`, `--expect` | experimental: plan preview |
| `bench` | `--config`, `--profile`, `--endpoint`, `--model`, `--api-key-env`, `--api-key-file`, `--tasks`, `--modes`, `--repeat`, `--max-rounds`, `--plain-max-tools`, `--timeout`, `--temperature`, `--reasoning-effort`, `--out`, `--system-prompt-file`, `--no-server-instructions`, `--input-price`, `--output-price` | experimental |
| `bench` output (table and `--out` JSON) | | experimental |
| `audit` | `--replay`, `--samples`, `--timeout` | experimental: depends on the recording and sample formats |
| `hints` | recording files | experimental: depends on the recording format |
| `savings` | `--bytes-per-token`, `--price-per-million-tokens`, `--output-price-per-million-tokens`; one log file | experimental: reports estimates derived from log fields |

For every command, the wording of human-readable output, help text and log messages is not part of
the promise.

The protocol between the dispatcher (`serve`) and a runner service is **internal**.
Both 1.0 endpoints support mutual authentication. Configure the same shared secret on both ends
together. If either peer is an older version without authentication support, upgrade it before
enabling authentication. By default, the runner requires a shared secret of at least 32 bytes
to listen beyond loopback. See [connection authentication](runner-protocol.md#connection-authentication).

## Exit codes

| Code | Meaning | Status |
|---|---|---|
| 0 | success | stable |
| 1 | a script, check or server run failed | stable |
| 2 | wrong usage or configuration | stable |
| 3 | the command cannot run, for example a needed runner is missing | stable |

Commands give these codes their own detail. `status` returns 1 when the server is not ready or
does not answer, and 2 when no metrics listener is configured. `audit` returns 1 when it finds
placeholder text such as `undefined`. Exit codes of experimental commands are experimental.

## Settings

Settings are keys of one YAML file. Unknown keys are refused. Environment overrides are named
`PNEUMATUBE_` plus the suffix in the third column, and each also accepts a `_FILE` form. A dash
means the setting has no override.

| Setting | Status | Override suffix |
|---|---|---|
| `upstream.name`, `.url`, `.watch_changes` | stable | `UPSTREAM_NAME`, `UPSTREAM_URL`, `UPSTREAM_WATCH_CHANGES` |
| `upstream.headers.<name>.env`, `.file`, `.prefix` | stable | - |
| `upstream.command` (a local program spoken to over stdio; it runs with the dispatcher's operating system rights) | stable | - |
| `upstreams[]` (several named upstreams, same fields) | stable | - |
| `default_language` | stable | `DEFAULT_LANGUAGE` |
| `stubs` | stable | `STUBS` |
| `search_routes`, `profiles.<name>.search_routes` | experimental | `SEARCH_ROUTES` (top-level) |
| `next_step_hints`, `profiles.<name>.next_step_hints` | experimental | `NEXT_STEP_HINTS` (top-level) |
| `runners.deno`, `.python`, `.require_at_start` | stable | `RUNNERS_DENO`, `RUNNERS_PYTHON`, `RUNNERS_REQUIRE_AT_START` |
| `runners.deno_secret.env`, `.file`; `runners.python_secret.env`, `.file` | stable | via the named environment variable or its `_FILE` form |
| `limits.wall_time`, `.call_timeout`, `.connect_timeout` | stable | `LIMITS_` plus the key in capitals |
| `limits.max_calls`, `.max_parallel_calls`, `.max_code_bytes`, `.max_result_bytes`, `.max_log_bytes`, `.max_response_bytes` | stable | `LIMITS_` plus the key in capitals |
| `limits.max_concurrent_scripts`, `.queue_wait`, `.max_queued_scripts` | stable | `LIMITS_` plus the key in capitals |
| `policy.allow`, `.deny`, `.allow_writes`, `.reads` | stable | - |
| `server.listen`, `.refresh_interval`, `.shutdown_grace`, `.status_tool` | stable | `SERVER_` plus the key in capitals |
| `server.token.env`, `.file`; `server.instructions` | stable | - |
| `server.handle_peers` | experimental: copies exchange results and tokens over plain HTTP | - |
| `log.format`, `.debug_payloads` | stable | `LOG_FORMAT`, `LOG_DEBUG_PAYLOADS` |
| `resilience.read_retries`, `.retry_backoff`, `.degraded_window`, `.status_on_errors`, `.unknown_tool_refresh_interval`, `.retry_after` | stable | `RESILIENCE_` plus the key in capitals |
| `samples.dir`, `.every`, `.keep` | experimental: keeps real script data in an unpromised format | `SAMPLES_DIR`, `SAMPLES_EVERY`, `SAMPLES_KEEP` |
| `observability.metrics_listen` | stable | - |
| `observability.metrics_allow_remote`, `.function_labels`, `.function_label_limit` | stable | `OBSERVABILITY_` plus the key in capitals |
| `observability.trace_endpoint` | experimental: trace names and attributes have no contract yet | - |
| `observability.bytes_per_token`, `.input_price_per_million_tokens`, `.output_price_per_million_tokens` | experimental: they tune estimates | `OBSERVABILITY_` plus the key in capitals |
| `profiles.<name>`: `upstreams`, `policy`, `default_language`, `stubs`, `hints_file`, `script_library_file`, `limits`, `token` | stable | - |
| `direct_tools`, `profiles.<name>.direct_tools` (publishes upstream tools without a script) | stable | - |
| `hints_file` and its format (`functions:` with `returns`, `kind`, `example`, `note`) | stable | - |
| `script_library_file`; `script_tools`, `profiles.<name>.script_tools` (offers saved scripts as MCP tools) | stable | - |
| `hide_core_tools`, `profiles.<name>.hide_core_tools` | experimental: which tools stay visible may still change | - |
| `result_handles`, `profiles.<name>.result_handles` | experimental: held in memory, lost on restart | - |

Other environment variables:

| Variable | Purpose | Status |
|---|---|---|
| `PNEUMATUBE_DENO` | path to Deno | stable |
| `PNEUMATUBE_PYTHON` | Python interpreter that hosts Monty, the Python engine | stable |
| `PNEUMATUBE_RUNNER_SECRET`, `PNEUMATUBE_RUNNER_SECRET_FILE` | shared secret for `runner`, `runner --probe` and `run --runner` | stable |
| `PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true` | allow a runner to listen beyond loopback without a shared secret | stable |
| `MONTY_BIN` | passed through to the Python runner | experimental: it belongs to a third-party library |

## MCP tools

MCP (Model Context Protocol) is how a model's client calls these tools. Tool names, input fields
and reply field names are covered. Descriptions, built-in instructions, stub text and message
wording are not.

| Tool | Input fields | Reply | Status |
|---|---|---|---|
| `search` | `query` (required), `limit`, `language` | text | stable |
| `describe` | `names` (required), `language`, `format` (`full` or `compact`) | text | stable |
| `execute` | `code`, `language`, `script`, `arguments` | object, below | stable |
| `execute` | `store_result` (offered when result handles are on) | adds `handle` | experimental: follows result handles |
| `status` (when `server.status_tool` is on) | none | object, below | stable |
| one tool per `direct_tools` entry | the upstream tool's own input | the upstream value | stable |
| one tool per `script_tools` entry | the saved script's declared arguments | the value the script returns | stable |
| `pneumatube_read_handle` (a function inside scripts) | `id` | the stored value | experimental: follows result handles |

### `execute` reply

| Field | Status |
|---|---|
| `ok`, `result`, `logs`, `error` | stable |
| `script.name`, `script.sha256` | stable |
| `calls[].name`, `.duration_ms`, `.bytes`, `.outcome`, `.origin`, `.attempts`; `calls_omitted` | stable |
| `result_truncated`, `logs_truncated`, `read_at`, `warnings` (presence; not the text) | stable |
| `handle.id`, `.type`, `.bytes`; `oldest_handle_stored_at` | experimental: follows result handles |
| `error.type`, `.message`, `.line`, `.retry`, `.retry_after_ms`, `.kind`, `.function` | stable |
| `error.status`: `upstream`, `state`, `for_s`, `catalogue_stale`, `slots_in_use`, `slots`, `waiting`, `draining` | stable |
| `next_step_hints` | experimental: optional lookups for returned IDs |
| `error.stub`, `.source`, `.hint` | experimental: repair aids that are still being tuned |

| Value set | Values | Status |
|---|---|---|
| `error.type`, set by the server or runner | `busy`, `shutting_down`, `unsupported_language`, `unavailable`, `limit_exceeded`, `invalid_execute`, `script_unavailable`, `invalid_script_arguments`, `invalid_script_result`, `handle_unavailable`, `handle_storage`, `timeout`, `runner_died`, `code_too_large`, `invalid_code`, `invalid_result`, `canceled`, `unsupported_feature` | stable, except the two `handle_` values (experimental, as above) |
| `error.type`, raised by the script | the script language's own error names | not a fixed set |
| `error.retry` | `now`, `later`, `no` | stable |
| `error.kind` | `unavailable`, `timeout`, `too_large`, `rejected`, `unauthorized`, `tool_error` | stable |
| `calls[].outcome` | `ok`, `error`, `timeout`, `refused`, `interrupted` | stable |

The script languages are `typescript`, `javascript` and `python`. The first two run on Deno and
`python` on Monty. Running `python` on full CPython instead is experimental. Which parts of each
language an engine supports depends on the engine's pinned version.

### `status` reply

| Field | Status |
|---|---|
| `ready`, `reason` | stable |
| `upstreams[]`: `name`, `state`, `since`, `for_seconds`, `last_success`, `credential_refusals`, `session_replacements`, `read_retries` | stable |
| `upstreams[].catalogue`: `tools`, `stale`, `age_seconds`, `last_refresh.at`, `.result`, `.failure` | stable |
| `server.draining`; `server.slots`: `in_use`, `limit`, `waiting` | stable |
| `server.profiles[]`: `name`, `in_use`, `limit`, `waiting`, `queue_limit` | stable |

`state` is one of `ok`, `degraded`, `unreachable` or `credential_refused`.

## Saved-script file format

A saved script is a reviewed script that a model runs by name. The format is **stable**.

| Item | Rule |
|---|---|
| Manifest | JSON, `version: 1`, 1 to 32 entries in `scripts`, at most 256 KiB |
| `name` | matches `^script_[a-z0-9_]{1,48}$` |
| Fields per script | `name`, `description`, `owner`, `source`, `sha256`, `functions`, `input_schema`, `output_schema` |
| `source` | a `.ts` file beside the manifest, at most 64 KiB |
| `functions` | names, or objects with `function` and `tool` to pin a renamed tool |
| Arguments | the script reads `args`; at most 16 KiB |
| Unknown or repeated fields | refused |

A script is offered only while each function it lists is visible, is a read and is not
destructive.

## Metric names

For stable metrics, the metric name and the label names below are covered. Label values, histogram
buckets and help text are not. Histograms also carry `le` on their bucket series.

| Metric | Labels | Status |
|---|---|---|
| `pneumatube_operations_total`, `pneumatube_operation_duration_seconds` | `profile`, `language`, `operation`, `outcome` | stable |
| `pneumatube_script_runs_total` | `source`, `result` | stable |
| `pneumatube_script_errors_total`, `pneumatube_warnings_total` | `kind` | stable |
| `pneumatube_saved_script_runs_total` | `script`, `result` | stable |
| `pneumatube_search_total`, `pneumatube_describe_total` | `result` | stable |
| `pneumatube_function_calls_total` | `function` (absent when `function_labels` is off), `outcome` | stable |
| `pneumatube_calls_per_script` | none | stable |
| `pneumatube_reply_bytes`, `pneumatube_script_code_bytes_total` | `outcome` | stable |
| `pneumatube_script_busy_total` | `profile`, `reason` | stable |
| `pneumatube_script_queue_wait_seconds` | `profile`, `result` | stable |
| `pneumatube_script_slots_limit` | none | stable |
| `pneumatube_script_slots_in_use`, `pneumatube_script_slots_waiting` | `profile` | stable |
| `pneumatube_upstream_state` | `upstream`, `state` | stable |
| `pneumatube_upstream_catalogue_age_seconds`, `pneumatube_upstream_tools` | `upstream` | stable |
| `pneumatube_upstream_credential_refusals_total`, `pneumatube_upstream_session_replacements_total`, `pneumatube_upstream_read_retries_total` | `upstream` | stable |
| `pneumatube_unknown_tool_refresh_total` | `result` | stable |
| `pneumatube_handle_peer_lookups_total` | | experimental: follows result handles |
| `pneumatube_discovery_bytes_total`, `pneumatube_tool_list_bytes`, `pneumatube_upstream_value_bytes_total`, `pneumatube_returned_bytes_total`, `pneumatube_withheld_bytes_total`, `pneumatube_compounded_withheld_bytes_total`, `pneumatube_model_turns_avoided_total`, `pneumatube_model_turns_spent_total`, `pneumatube_value_bytes_per_token`, `pneumatube_value_price_per_million_tokens` | | experimental: they model savings, and the model may change |

## HTTP paths, images and what carries no promise

The HTTP paths are **stable**: `/mcp` and `/profiles/<name>/mcp` for MCP, and `/metrics`,
`/healthz`, `/readyz` and `/status` on the metrics listener.

The image names `pneumatube-dispatcher`, `pneumatube-runner` and `pneumatube-runner-python`, and
the settings those images read, are **stable**.

The compose and Kubernetes files are examples. They may change in a minor release, and the
changelog notes it.

These carry no promise: the other programs under `cmd/`, trace spans, log text, and the peer route
`GET <profile path>/handles/<id>` that copies use to share results.
