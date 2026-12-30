# Configuration

Pneumatube reads one YAML file. Each upstream header names the environment variable or file
that holds its value. Settings with an environment override, such as
`PNEUMATUBE_UPSTREAM_URL` and `PNEUMATUBE_LIMITS_MAX_CALLS`, also accept a `_FILE` form.
Setting both forms is an error. See [Settings](stability.md#settings) for the override names.
Policy lists have no override. `server.token` is a reference to a value, as shown below. A missing
required value stops the program at startup and names the value. `limits.max_result_bytes` and
`limits.max_log_bytes` are capped at 16 MiB (16777216), in the file, in a profile and in the
environment; a larger value is refused at startup with the key and the ceiling named.

```yaml
# pneumatube.yaml
upstream:
  name: tools                          # required: start with a lowercase ASCII letter; up to 32 letters, digits, "_" or "-"
  url: https://mcp.example.com/mcp     # required: the streamable HTTP endpoint
  headers:                             # optional
    Authorization:
      env: PNEUMATUBE_UPSTREAM_TOKEN   # the value comes from this variable ...
      prefix: "Bearer "                # ... after this literal, non-secret text
    X-Api-Key:
      file: /run/secrets/upstream_key  # or from a file
default_language: typescript           # typescript, javascript or python; it must be one that can run
search_routes: true                    # include missing connecting calls in search
next_step_hints: true                   # suggest lookups for IDs that execute returns
runners:                               # where each script engine runs; both default to local
  deno: local                          # TypeScript and JavaScript: "local" or the host:port of a runner service
  python: runner-python:7600           # Python: here, a runner service in another container
  python_secret: {env: PNEUMATUBE_RUNNER_SECRET}
  require_at_start: false              # true makes `serve` exit when a runner service does not answer at start; PNEUMATUBE_RUNNERS_REQUIRE_AT_START
limits:                                # every limit is optional; these are the defaults
  wall_time: 10s                       # one script's running time
  call_timeout: 5s                     # one upstream call
  connect_timeout: 15s                 # connecting, and listing the tools
  max_calls: 50                        # upstream calls per script
  max_parallel_calls: 8                # upstream calls one script has in flight at once; the rest wait their turn
  max_code_bytes: 65536                # script size
  max_result_bytes: 32768              # size of the value a script returns (at most 16777216)
  max_log_bytes: 16384                 # captured console output (at most 16777216)
  max_response_bytes: 4194304          # one upstream response, and one call result
  max_concurrent_scripts: 4            # scripts running at once
  queue_wait: 2s                       # how long a script waits for a free slot before it is answered "busy"; 0 turns waiting off (at most 5m)
  max_queued_scripts: 16               # scripts that may wait at once; one more is answered "busy" (at most 10000; 0 turns waiting off)
policy:                                # see "Choosing functions a model can use"
  allow_writes: []
  reads: []                            # tools that only read but carry no read-only annotation
server:                                # for `serve`; every key is optional
  listen: 127.0.0.1:8787               # HTTP address; --listen overrides it
  token:                               # inbound bearer token; required for a non-loopback address
    env: PNEUMATUBE_SERVER_TOKEN       # or: file: /run/secrets/pneumatube_token
  refresh_interval: 5m                 # how often the upstream's tool list is read again
  shutdown_grace: 15s                  # how long running scripts may finish after SIGINT or SIGTERM
  # handle_peers: peers.example.test:8787 # host:port resolving to every copy; lets several copies share result handles (see the serving guide)
  status_tool: false                   # true offers a fourth MCP tool, "status", that reports upstream health and slot use (off: it costs tool-list bytes)
  # instructions: |                    # text sent to a connecting client, which puts it in the model's system prompt;
  #   ...                              #   unset sends the built-in text, "" sends none, a {saved_scripts} line lists scripts available at connection time
log:
  format: json                         # json or text; --log-format overrides it
  debug_payloads: false                # true adds code, call arguments and results to the log
resilience:                            # read retries, catalogue refresh and hints about when to retry
  read_retries: 1                      # times a read is sent again after its connection fails; 0 turns it off (at most 5)
  retry_backoff: 200ms                 # pause before the first repeat, doubling each time (at most 30s)
  degraded_window: 1m                  # how long a timeout or a lost connection keeps an upstream "degraded" in the health record (1s to 1h)
  status_on_errors: true               # a compact status block on eligible errors
  unknown_tool_refresh_interval: 30s   # least time between catalogue refreshes that a call to a tool the upstream no longer has sets off; 0 turns them off (at most 1h)
  retry_after: 5s                      # suggested wait when an upstream is down or slow; 0 omits it (at most 5m)
observability:                         # off unless set
  metrics_listen:                      # host:port that serves /metrics, /healthz, /readyz and /status; a numeric loopback address unless metrics_allow_remote is true
  metrics_allow_remote: false          # true lets metrics_listen be any address, for probes and scrapes from outside the host; needs metrics_listen; PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE
  trace_endpoint:                      # an OTLP HTTP URL that receives traces
  function_labels: true                # false drops the function name from pneumatube_function_calls_total; PNEUMATUBE_OBSERVABILITY_FUNCTION_LABELS
  function_label_limit: 200            # distinct function names that get a series of their own, 1 to 1000; later names count as "other"; PNEUMATUBE_OBSERVABILITY_FUNCTION_LABEL_LIMIT
  bytes_per_token: 4                   # ratio the token estimates of the value metrics divide by; PNEUMATUBE_OBSERVABILITY_BYTES_PER_TOKEN
  input_price_per_million_tokens:      # price of a million input tokens, for cost estimates; unset by default; PNEUMATUBE_OBSERVABILITY_INPUT_PRICE_PER_MILLION_TOKENS
  output_price_per_million_tokens:     # price of a million output tokens, which prices the script code the model writes; none by default; PNEUMATUBE_OBSERVABILITY_OUTPUT_PRICE_PER_MILLION_TOKENS
# samples:                             # keep recordings of some successful read-only scripts
#   dir: /var/lib/pneumatube/samples
#   every: 20                          # the first eligible script, then one in this many
#   keep: 50                           # the newest samples kept
profiles: {}                           # optional named views of the configured upstreams
```

For an `env` header, `PNEUMATUBE_UPSTREAM_TOKEN_FILE` may name a file instead of setting the
variable. Redirects from the upstream are refused, so a header can never be sent to a host the
file does not name.

Set the same independent `PNEUMATUBE_RUNNER_SECRET` on the dispatcher and the Python runner service in this example.

[Configure several named upstreams or a stdio command](upstreams.md).
For related settings, see [Hints](hints.md), [Profiles](profiles.md),
[Direct tools](direct-tools.md), [Reviewed scripts](script-library.md),
[Result handles](result-handles.md), [Observability](observability.md), and [Audit sampling](audit.md).
See [Upstream retries](upstreams.md#repeating-a-read) and [error guidance](errors.md#whether-to-try-again)
for the resilience settings.

## Search routes and follow-up lookups

Both settings default to `true`. Set `PNEUMATUBE_SEARCH_ROUTES` or
`PNEUMATUBE_NEXT_STEP_HINTS` to override the corresponding top-level value.
Named profiles inherit that value and can override it in their own settings.

- `search_routes` can add compact signatures for missing read functions and show
  the order to call them when a search hit supplies a typed ID, possibly through
  intermediate calls, that another hit needs. It uses fields declared by the
  upstream output schema or a typed `returns` hint and matches them to required
  arguments. It prefers shorter routes and then exact field names. A route covers
  up to five transitions and can add up to four functions within the signature cap.
- `next_step_hints` can add up to two suggestions to a successful execute reply.
  Each suggestion names a visible read function the script has yet to call. Its
  required argument matches the field name and JSON type of an ID returned by a
  call in the script and still present in the script's result. The reply omits
  these hints for stored or truncated results, omitted call summaries, and scripts
  that read a result handle or use bound private arguments.

## Choosing the runners

Each script engine runs where `runners` says: `local` (the default)
starts it as a process of this program, using the Deno or Monty the machine has; a `host:port`
sends the scripts to a runner service (`pneumatube runner`), usually a container with no route
out. `serve`, `run --config`, `check` and `inspect` all read the section; `PNEUMATUBE_RUNNERS_DENO`
and `PNEUMATUBE_RUNNERS_PYTHON` override it. `execute` lists the languages that `serve` offers.
Missing local engines are left out. By default, a configured remote engine's languages are
offered even if its service is unreachable.

`serve` probes runner services in parallel. It allows at most one second for that startup probe
or less if `limits.connect_timeout` is shorter. It logs each unreachable runner and starts
serving. Before execution, it probes an initially unreachable runner until the first compatible
answer. Until then, `execute` returns `unavailable`. See [Whether to try again](errors.md#whether-to-try-again)
for the wait and the response to a refused shared secret.
`search` and `describe` keep answering. `/healthz` and `/readyz` cover upstreams and script slots.
A runner that lists only languages outside its engine stops `serve` at startup with exit
status 3. When the list is absent or empty, the dispatcher assumes the runner supports its engine's languages. A missing
local engine that a profile uses as its default also stops `serve` with status 3. An invalid
runner address is a configuration error.

With `runners.require_at_start: true` (or `PNEUMATUBE_RUNNERS_REQUIRE_AT_START=true`), `serve`
retries the probes for each runner service in turn within `limits.connect_timeout`. A probe in
progress has its own timeout. `serve` exits with status 3 if a runner remains unreachable.
`check` reports an unreachable runner and exits non-zero. `inspect` requires a reachable runner
for the selected language.
See [engine discovery](runner-protocol.md#local-engine-discovery) for executable lookup and local setup.
The optional [full CPython runner](cpython.md) uses a separate gVisor
container per script.

## Choosing functions a model can use

A model sees only the functions the `policy` section leaves visible. A hidden function is not
returned by `search`, not described, not defined in the script, and a call forged to it is refused
and logged. `check`, `inspect`, `run --config` and `serve` all apply the same filter.

```yaml
policy:
  allow: ["list_*", "get_*"]   # optional: only functions matching one of these (glob over function names)
  deny: ["get_secret*"]        # hidden whatever else says
  allow_writes: [create_issue] # functions that are not read-only stay hidden unless named here
  reads: ["list_*"]            # tools that only read but declare no read-only annotation: make them reads
```

- The default is read-only: a function whose class is not `read` is hidden unless a pattern in
  `allow_writes` names it or a pattern in `reads` makes it a read. A pattern in `allow_writes` also
  counts as an `allow` entry; a pattern in `reads` does not (see below).
- `deny` wins over `allow`, `allow_writes` and `reads`.
- A pattern is a glob: `*` matches any run of characters, `?` one character, `[a-c]` a class.
  Patterns match function names as `inspect` shows them, not the upstream's original tool names.
- `check` prints how many functions are visible and how many each rule hid, with the first names.

### Declaring a read

Many MCP servers annotate nothing, so a tool that only lists or gets still arrives as a write and
is hidden. `allow_writes` shows it, but it files a read under writes, and the function is still not
a read: a failed call is not sent again, a saved script cannot depend on it, and a profile that shows
such a function is not sampled for audit. `reads` is the setting for this case. It names
functions that only read, and says so for them.

```yaml
policy:
  reads: [list_projects, "get_*"]
```

- A function that `reads` names is a read when its tool carries no read-only annotation and the
  upstream has not marked it destructive. It is then visible under the read-only default, sent again
  when its connection drops, acceptable as a saved script's dependency, and counted by `check`
  as a read by declaration. The pattern syntax is the one `allow_writes` uses, and in a named-upstream
  configuration it takes exact qualified function names, as `allow_writes` does (see
  [MCP upstreams](upstreams.md)).
- **An explicit upstream statement wins.** A tool the upstream marks `destructiveHint: true` stays a
  write, whatever `reads` says, and so does a tool whose function name was adjusted from its tool
  name in a named-upstream configuration. `check` and the start-up log name each such function and
  the reason. A tool that already declares itself read-only is unaffected.
- **`reads` changes the class and nothing else.** `deny` still hides a function. A non-empty `allow`
  list still limits what is visible, and unlike `allow_writes`, `reads` does not add a function to it:
  list a declared read in `allow` as well when `allow` is set. A function that matches both `reads`
  and `allow_writes` is a read, and `check` warns about it; an exact name written in both lists is a
  configuration error.
- **You are vouching for it.** Pneumatube cannot tell a tool that only reads from one that does not
  say. A tool declared a read that does write is sent again after a lost connection, so it may run
  twice, and it appears in profiles that are meant to show reads only. An upstream's
  `readOnlyHint: false` cannot be told from no annotation, so `reads` applies to it as well.
- `check` prints how many functions are reads by declaration and warns about each pattern that
  matches nothing. `describe` and `inspect` show a declared read as they show any function and do not
  say the upstream called it read-only; the `class` is the operator's, the annotations are the
  upstream's.
- A profile's `policy` carries its own `reads` list, like its other lists.
