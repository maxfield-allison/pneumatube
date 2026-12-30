# Serving Pneumatube to a model

```bash
pneumatube serve --config pneumatube.yaml                       # HTTP on 127.0.0.1:8787, endpoint /mcp
pneumatube serve --config pneumatube.yaml --listen 0.0.0.0:8787 # requires a token on every endpoint
pneumatube serve --config pneumatube.yaml --stdio               # one client over stdin and stdout
pneumatube serve --config pneumatube.yaml --stdio --profile small # the same, for one named profile
```

By default the server offers `search`, `describe` and `execute`. Profiles can add
[direct tools](direct-tools.md) or [saved scripts as tools](script-library.md), and can
hide the core tools. Tests cap the three core descriptions at 1,550 bytes and the default
tool list at 2,880 bytes with all three languages available. The Python contract and example
appear when the server offers Python, including when a configured Python runner service is
[still starting](configuration.md#choosing-the-runners).

- **search(query, limit?, language?)** returns one-line signatures of the best matches, up to 25.
- **describe(names, language?, format?)** returns the full stub of each named function, or one
  line each with `format: compact` (see [Hints and compact stubs](hints.md)).
- **execute(code, language?)** runs one script in a language the server offers
  (`typescript`, `javascript` or `python`) or runs a reviewed script by name. It returns one object, as structured content and as
  one line of JSON text. The tool description tells the model that Python functions take keyword arguments and the last expression is the result.
- **status()** (off unless `server.status_tool: true` or `PNEUMATUBE_SERVER_STATUS_TOOL=true`) takes no
  arguments and returns the same snapshot as `GET /status`, narrowed to what the profile may use:
  its own upstreams (state, how long, last good call, catalogue) and its own slots in use and
  waiting. A server that is not ready still answers it as a report, not as an error. It exists for a
  client that can reach no HTTP endpoint and wants to ask why calls fail. It is off by default
  to keep the tool list small for clients that send the whole list to the model. Tests enforce a 240-byte budget for
  `status` and a separate budget for the three core tool descriptions.
  The status block on an error (see [Whether to try again](errors.md#whether-to-try-again)) answers the same question at the moment
  a call fails and spends no tool-description bytes, so turn the tool on only when a client needs to
  ask without a failure.

```json
{"ok":true,"result":{"title":"Fix login redirect","owner":"Ann"},"logs":["joined"],"error":null,
 "calls":[{"name":"list_items","duration_ms":3.5,"bytes":153,"outcome":"ok","origin":"demo/list_items#1"}],
 "result_truncated":false,"logs_truncated":false,"read_at":"2000-01-01T00:30:12Z"}
```

`error` is `{"type", "message", "line", ...}` when `ok` is false; the fields after `line` are
described in [Errors written for repair](errors.md). `calls` lists summarized function calls in
start order. A call that reached the upstream can include its `origin`. A call's `duration_ms`
runs from when the script started it until the answer came back, including any wait for a free slot
under `max_parallel_calls`; the same figure is in the `call` log line. A call row has `attempts` only
after a [connection-failure retry](upstreams.md#repeating-a-read). `result_truncated` and
`logs_truncated` say the script's value or console output was cut at its limit, and
`calls_omitted` appears when the call list itself was cut. `read_at` records when the dispatcher
handed the script to its runner, in UTC, after the queue wait. This is a lower bound for the
script's upstream calls. Check the source's own timestamp to judge how fresh its data is. A known
refusal before execution omits `read_at`. It says nothing about data read from a result handle,
which is older: `oldest_handle_stored_at` appears when the script read one or more handles, and
is the earliest time at which the data of any of them was stored, or `"unknown"` (see
[result handles](result-handles.md#how-old-the-data-is)).
`warnings` can appear when a successful result returned directly to the client contains
[placeholder text](audit.md#placeholder-text), such as `undefined` or `None`. Use `null`
for a missing value. Tool replies stay with the script. The model gets what the script returns,
its logs, call summaries and any error. Logs and errors can carry tool data.

## Connect an MCP client

Use a client with streamable HTTP or stdio support. The HTTP examples use port `8787` for
`pneumatube serve`. If you are using the Compose demo, use its host port `18787` instead.
Give the client the URL and, when the server has a token, an `Authorization: Bearer <token>` header.

```json
{ "mcpServers": { "pneumatube": {
    "type": "http", "url": "http://127.0.0.1:8787/mcp",
    "headers": { "Authorization": "Bearer <token>" } } } }
```

```bash
claude mcp add --transport http pneumatube http://127.0.0.1:8787/mcp --header "Authorization: Bearer <token>"
```

For stdio, the client starts the server itself:

```json
{ "mcpServers": { "pneumatube": {
    "command": "pneumatube", "args": ["serve", "--config", "/path/to/pneumatube.yaml", "--stdio"] } } }
```

**Inbound authentication.** An HTTP endpoint with a configured token requires
`Authorization: Bearer <token>`. The token comes from an environment variable or a file and is
compared in constant time. A missing or wrong token gets a bare `401`. The log records the
refusal and the remote host. It omits the token. Every endpoint needs a token to listen beyond
loopback. See [Profiles](profiles.md#endpoints-and-tokens). Stdio needs no token because the
client that started the process owns it. The MCP SDK also refuses a
request that arrives on a loopback address with a Host header that is not a loopback name, which
stops DNS-rebinding attacks. A reverse proxy that connects over loopback and forwards another Host
header gets a 403.

**Limits.** A script runs under the [configured limits](configuration.md) or its [profile’s limits](profiles.md). At most `max_concurrent_scripts` run at once.
The limit counts scripts, not CPU: each running script is a runner process, and above the number of
cores the machine has, `wall_time` starts to measure scheduling delay as well as the script's own
work. Choose the count for the machine, not for the clients.

**Queue.** A script that finds every slot taken waits for one, up to `limits.queue_wait` (2 seconds
by default, at most 5 minutes), so a short burst of calls runs instead of failing. A free slot goes
to the oldest waiting script whose profile can use it. The wait does not count against the
script's `wall_time`, which starts when the script does. At most `limits.max_queued_scripts` (16 by default, at most
10000) scripts of a profile wait at once; one more is answered at once. A script that is refused
gets `ok: false` and error type `busy`, with a message that says why and what to do: that all the
slots stayed busy for the wait, or that the queue was full, and to retry in a few seconds. A waiting
script leaves the queue, and never runs, when its client cancels the call or disconnects, and when
the server begins to stop (it is answered `shutting_down`). Set `queue_wait: 0`, or
`max_queued_scripts: 0`, to turn the queue off and answer `busy` at once.
The environment overrides are `PNEUMATUBE_LIMITS_QUEUE_WAIT` and
`PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS`. A profile can set its own values under `limits`. A queue
smooths bursts, but it only helps when slots free up within the wait, so set `queue_wait` a little
above the length of a typical script, and keep it below the time your client waits for a reply. A
long queue in front of long scripts only makes clients wait to be told `busy`; raise
`max_concurrent_scripts` (within the machine's cores) or lower `max_queued_scripts` instead. The
queue serves `execute`; a direct tool call is never queued and is answered busy at once.

**Refused calls.** A call past `max_calls`, or to a function the profile hides, is refused and the
script gets an error for it. A script that goes on after 1,000 refused calls is stopped with
`limit_exceeded`. A call refused because a refresh withdrew its function counts toward `max_calls`
and not toward the 1,000.

**Parallel calls.** A script may start many calls at once, for example with `Promise.all`, but at
most `max_parallel_calls` of one script are with the upstream at the same moment (8 by default,
at most 1000). The others wait inside Pneumatube and are sent in the order the script started
them, as earlier calls finish. The wait does not count against `call_timeout`: that clock starts
when a call is sent, so a script can start 30 calls of a tool that answers in a second without
the last ones timing out, as long as the script's own `wall_time` allows the whole queue. A call
that times out frees its slot at once, though the upstream may take a moment to stop working on
it. A call that is waiting when the script ends is interrupted like any call still in flight.
Raise the limit for an upstream that serves many calls at once, and lower it for one that slows
down under load.

**Refresh.** The tool list is read at startup, every `server.refresh_interval`, and again half a
second after the upstream announces that its tools changed. A refresh that fails keeps the last
good catalogue and logs one warning. Function names are deterministic for a given tool list.
Adding or removing a colliding tool name can change an adjusted function name. The announcement
arrives on a second, listen-only connection to the upstream, so the size limit on ordinary responses is unchanged; it limits each
announcement to 64 KiB and reconnects, and refreshes once, when the connection drops. Set
`upstream.watch_changes: false` (or `PNEUMATUBE_UPSTREAM_WATCH_CHANGES=false`) to rely on the
interval alone, for an upstream that does not announce changes or should see one connection.

**Stopping.** On SIGINT or SIGTERM the server stops accepting connections and new scripts, lets
running scripts finish for `server.shutdown_grace`, kills any that remain and exits. A script that
is killed still gets its reply, `ok: false` with type `canceled`, before the stdio stream closes.
A client that drops its HTTP connection while its script runs ends the script the same way: the
runner process is killed and the script's slot is free again, rather than held until `wall_time`.
A script still waiting for a slot when the server stops is not started: it is answered `shutting_down`.

## Run several copies

The HTTP endpoint is stateless. You can put copies behind a load balancer and roll them one
at a time. Each copy keeps its own script slots, so `max_concurrent_scripts` applies per copy.

[Result handles](result-handles.md) remain in memory on the copy that stored them. Set
`server.handle_peers` to a `host:port` that resolves to every copy, such as a Kubernetes
headless Service. A copy that does not hold a handle can ask the others for it with the
same bearer token over plain HTTP, within two seconds. Use a private, trusted network.
The handle stays on the original copy and is lost when that copy stops. Repeat the original
read if a fresh result is acceptable.

Give the orchestrator a pause before the stop signal, such as a short `preStop` sleep,
to let the load balancer stop sending new requests. Set the termination grace above that
pause plus `server.shutdown_grace`.

### Trying it by hand

With [`make fake` running](#trying-it-without-a-real-upstream) and [Deno configured](scripts.md#local-engines), run these commands from the checkout.

```bash
printf 'upstream:\n  name: demo\n  url: http://127.0.0.1:8099/mcp\n' > demo.yaml
./pneumatube serve --config demo.yaml &
go run ./cmd/mcpcall -url http://127.0.0.1:8787/mcp search '{"query":"items owner"}'
go run ./cmd/mcpcall -url http://127.0.0.1:8787/mcp execute '{"code":"const r = await list_items({status: \"open\"}); return r.items.length;"}'
```

`cmd/mcpcall` is a small development client (`tools` lists the tools; any other word calls that
tool with a JSON object of arguments). It is not part of the product.

## Operator commands

```bash
pneumatube check   --config pneumatube.yaml
pneumatube inspect --config pneumatube.yaml                              # count and first page
pneumatube inspect --config pneumatube.yaml --search "items" --language python
pneumatube inspect --config pneumatube.yaml --describe list_items,get_user
pneumatube inspect --config pneumatube.yaml --profile small              # what the "small" profile shows
pneumatube run     --config pneumatube.yaml script.ts                    # real calls, real upstream
pneumatube serve   --config pneumatube.yaml                              # serve MCP over HTTP
pneumatube status  --config pneumatube.yaml                              # ask the running server how it is doing
```

`check` validates the file, connects, and prints how many functions the upstream's tools became,
how many a model can see, how many each policy rule hid, and which names had to be adjusted. It
then lists each configured runner (`deno: local, serves typescript, javascript`,
`python: runner-python:7600, reachable, serves python`) and the languages available during this check.
It exits 1 when a runner service does not answer or `default_language` cannot run. By default,
`serve` also advertises configured remote engines that did not answer the startup probe.
`inspect` previews the profile's catalogue and stubs. Live search can add connecting functions and exclude saved
scripts published as tools. `inspect` exits 3 when the selected language cannot run.
`run --config` is `run` with the upstream's tools as the
script's functions; `--language` then defaults to `default_language`. Its output is the reply the
`execute` tool would send a model, made by the same code, so a failed script shows the error's
`function`, `stub`, `source` and `hint` exactly as a model would read them (see [Errors written for repair](errors.md)); the exit status is still 0 for a script that succeeded, 1 for one that failed and 3 when
the sandbox cannot start. `run --fixture` has no catalogue behind its function names, so it keeps
printing the runner's own result.

`status` asks a server that is already running how it is doing, and prints the state of each
upstream and the script slots in use and waiting, as a table or with `--json`. It reads
`GET /status` from the metrics listener, which `--config` finds in `observability.metrics_listen`
(`--address 127.0.0.1:PORT` names a numeric loopback listener directly, for a machine without the configuration's
secrets). When the configuration lets the listener bind every interface (`0.0.0.0:9464` or
`[::]:9464`), `--config` asks `127.0.0.1` on that port. It exits 0 when the server is ready, 1 when
it is not ready or does not answer, and 2 when the configuration has no metrics listener. In that
case it reports that the listener is missing. See [Observability](observability.md) for endpoints,
states and fields. The status does not include the server's version. MCP clients receive it as
`serverInfo.version` in the `initialize` reply.

<a id="trying-it-without-a-real-upstream"></a>

## Run without containers

From a checkout, install the [development prerequisites](development.md), then run:

```bash
make deno monty build && make fake
```

The fake MCP server listens on `127.0.0.1:8099`. Leave it running. In another
terminal in the repository root, run:

```bash
export PNEUMATUBE_DENO="$PWD/.tools/deno"
export PNEUMATUBE_PYTHON="$PWD/.tools/monty-venv/bin/python"
printf 'upstream:\n  name: demo\n  url: http://127.0.0.1:8099/mcp\n' > demo.yaml
./pneumatube check --config demo.yaml
```

`check` reports the visible functions and available engines. Try one call:

```bash
cat > demo.ts <<'EOF'
const r = await list_items({status: "open"});
return r.items.length;
EOF
./pneumatube run --config demo.yaml --language typescript demo.ts
```

The reply includes `"result": 2`. To serve MCP over HTTP, run
`./pneumatube serve --config demo.yaml` and connect your client to
`http://127.0.0.1:8787/mcp`. For stdio, see [Connect an MCP client](#connect-an-mcp-client).
Set `upstream.url` in `demo.yaml` to use your own [upstream](upstreams.md).

For Python only, run `make monty build && make fake` in place of the first command. In the
second terminal, run the `PNEUMATUBE_PYTHON` export and the `printf` command above. Skip `check` until
you have set Python as the default. Then try the same call:

```bash
echo 'default_language: python' >> demo.yaml
cat > demo.py <<'EOF'
r = await list_items(status="open")
return len(r["items"])
EOF
./pneumatube run --config demo.yaml --language python demo.py
```
