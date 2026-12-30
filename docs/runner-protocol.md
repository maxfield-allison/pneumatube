# Runner service protocol

The runner service lets a dispatcher execute a script in a separate sandbox
while retaining the tool credentials and tool policy in the dispatcher. A
compatible service implements the version 1 TCP exchange described here. The
source definitions live in [remote/protocol.go](../internal/remote/protocol.go),
with lifecycle behavior in [remote/service.go](../internal/remote/service.go)
and [remote/client.go](../internal/remote/client.go).

## Connection and framing

Open one TCP connection for one execution or one health probe. Send each frame
as one JSON object followed by a newline. JSON strings escape embedded line
breaks. The reader also accepts CRLF. The service closes the connection after
its final answer. Keep the caller's write side open until that answer arrives.

The default frame bound is 8 MiB. It covers the JSON line excluding its final
newline. Configure the client and service to agree on a sufficient bound. The
smallest permitted bound is 4,259,840 bytes, which reserves 64 KiB around the
largest 4 MiB tool result. Every write has a 10-second deadline. A partial final
line is an incomplete frame.

The service receives script code and tool results. It opens no upstream tool
connections and holds no upstream credentials. The dispatcher checks the
allowed functions, total calls and parallel calls even when the service is
compromised.

## Connection authentication

Configure a shared secret on both ends to authenticate the start of each TCP
connection, including probes. Use a randomly generated key with at least 32
bytes of entropy. Both commands reject configured secrets shorter than 32
bytes. The secret stays on each endpoint. Keep the port private because the
stream is plaintext and carries no per-frame integrity protection.

Listening beyond loopback requires a secret by default. Set
`--allow-unauthenticated` or `PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true` to
opt out. The runner warns when it starts with that exposure.

Before sending a ping or execution, the dispatcher and service exchange these
newline-delimited JSON frames. All challenges and proofs use standard padded
base64 for 32 bytes. Generate fresh challenges independently on every connection.

| Sender | Frame | Additional field |
| --- | --- | --- |
| Dispatcher | `auth_hello` | `challenge`, the dispatcher challenge |
| Service | `auth_challenge` | `challenge`, the service challenge |
| Dispatcher | `auth_proof` | `proof`, the dispatcher HMAC |
| Service | `auth_verified` | `proof`, the service HMAC |

Use HMAC-SHA256 with the shared secret as the key. The message is the ASCII
string `pneumatube/runner-auth/v1/dispatcher` or
`pneumatube/runner-auth/v1/service` for the sender's role, then one NUL byte,
then the raw dispatcher challenge and raw service challenge in that order.
Each endpoint checks its peer's proof with a constant-time comparison. The
service only sends its proof after accepting the dispatcher's. The dispatcher
only sends the ping or execute frame after accepting the service's. Each side
allows at most two seconds and bounds each handshake frame to 1024 bytes.

A refusal closes the connection. A `failed` frame may carry `auth_required`
(dispatcher has no secret), `auth_missing` (service has no secret),
`auth_mismatch` (wrong proof) or `auth_incomplete` (handshake did not complete).
The dispatcher never falls back when configured with a secret. With no secret
on either side, peers use version 1 without an authentication exchange.

By default, the runner accepts up to 128 open connections, including probes,
handshakes and executions. Change this with `--max-connections`. A connection
above the cap closes immediately, without a reply or a frame reader.

## Health probe

Send this frame after the handshake, or first on a connection without a shared secret.

```json
{"t":"ping"}
```

A service running Deno answers with this frame and closes the connection.

```json
{"t":"pong","languages":["typescript","javascript"]}
```

A service running both built-in engines adds `"python"` to that array. The
array advertises available script languages. When the array is absent or empty,
the dispatcher assumes the service supports its engine's languages. A caller must still handle
a later execution refusal. The Go client bounds a probe at 3 seconds,
and its default connection dial timeout is 5 seconds.

The Go dispatcher probes each configured service when `serve` starts. If a service lists
languages and none match its engine, startup fails. See [Choosing the runners](configuration.md#choosing-the-runners)
for how `serve` handles unreachable services.

## Start an execution

Send an `execute` frame after the handshake, or first on a connection without a
shared secret. Version `v` must be `1`.

```json
{"t":"execute","v":1,"language":"typescript","code":"const r = await get_count({}); return r.n;","functions":["get_count"],"limits":{"wall_time_ms":10000,"call_timeout_ms":5000,"max_calls":50,"max_parallel_calls":8,"max_code_bytes":65536,"max_result_bytes":32768,"max_log_bytes":16384,"max_heap_mib":256}}
```

| Field | Meaning |
| --- | --- |
| `language` | `typescript`, `javascript`, or `python` |
| `code` | UTF-8 script body |
| `functions` | Unique callable names available to this execution |
| `limits` | Optional object of limits in the table below |
| `retry_after_ms` | Optional whole milliseconds, 0 to 300,000. The wait the service puts on the error a script catches when a call failed as `unavailable` or `timeout` and the failure carries none of its own. Absent or 0 adds none. The service adds it because it, not the caller, ends a call that outruns `call_timeout_ms` |

Function names use lower-case ASCII letters, digits and underscores, start
with a letter or underscore, and have at most 128 bytes. Names reserved by
the sandbox or beginning with two underscores are refused. An empty function
list permits a script with no tool calls.

TypeScript and JavaScript bodies run inside an async function. They can use
top-level `await` and `return`. A tool is a bare async global taking one
object argument. Python tools take keyword arguments. Python permits
top-level `await`, and its last expression or top-level `return` supplies the
result. Console output and Python `print` become logs.

| Limit | Unit | Default |
| --- | --- | ---: |
| `wall_time_ms` | Milliseconds after the sandbox becomes ready | 10,000 |
| `call_timeout_ms` | Milliseconds for one tool call | 5,000 |
| `max_calls` | Tool calls admitted by the supervisor | 50 |
| `max_parallel_calls` | Tool calls in flight at once; later calls wait in start order | 8 |
| `max_code_bytes` | UTF-8 source bytes | 65,536 |
| `max_result_bytes` | Serialized returned value bytes | 32,768 |
| `max_log_bytes` | Log bytes, including one newline per entry | 16,384 |
| `max_heap_mib` | Interpreter heap MiB | 256 |

Omitted limits and zero values select these defaults. Negative wire limits
are refused. After applying defaults, the service refuses any limit above its
own ceiling and names the flag in a `limit_exceeded` frame. The `runner`
flags set ceilings independently of the dispatcher.

| Service flag | Default ceiling |
| --- | ---: |
| `--max-wall-time`, `--max-call-timeout` | 15 minutes, 5 minutes |
| `--max-calls`, `--max-code-bytes` | 10,000 calls, 1 MiB |
| `--max-parallel-calls` | 1,000 |
| `--max-result-bytes`, `--max-log-bytes` | 16 MiB each |
| `--max-heap-mib` | 256 MiB |
| `--max-frame-bytes` | 8 MiB |

Use the flags to set service ceilings for your resource budget. A
smaller ceiling can also refuse an omitted limit if the wire default exceeds
it. In addition, the service refuses a request when
`8 * (max_result_bytes + max_log_bytes) + 524288` exceeds its configured frame
bound, after applying defaults. This reserves space for escaping and call
summaries.

The supervisor permits at most 1 MiB of JSON arguments and 4 MiB of JSON
result per tool call. Heap enforcement depends on the engine. Deno's V8 heap
cap is best effort, and container memory limits provide the outer bound.
Monty applies its interpreter memory limit. A compatible deployment must
provide the appropriate process and container isolation for its runtime.

## Broker tool calls

For the execution above, the service asks the dispatcher for the tool value.

```json
{"t":"call","id":1,"seq":1,"name":"get_count","args":{}}
```

The dispatcher returns one result with the same `id`.

```json
{"t":"result","id":1,"ok":true,"value":{"n":42}}
```

A tool failure uses a script-visible message.

```json
{"t":"result","id":1,"ok":false,"error":"count is unavailable"}
```

A failed result may also say how the call failed and whether repeating it can
help. The three fields are optional and each is omitted when it has nothing to
say.

```json
{"t":"result","id":1,"ok":false,"error":"get_count: the upstream is unavailable","kind":"unavailable","retry":"later","retry_after_ms":500}
```

`kind` is one of `unavailable`, `timeout`, `too_large`, `rejected`,
`unauthorized` or `tool_error`. `retry` is `now`, `later` or `no`.
`retry_after_ms` is a whole number of milliseconds. The service gives them to
the script beside the message, so that the script can read why a call failed
and not only that it did. A service ignores a value it does not know and never
fails on one.

**Optional fields in version 1.** If the caller omits the guidance fields or
the service ignores them, the script receives the message alone. A caller
treats a `done` summary without `kind`, `retry` or `retry_after_ms` as having
no guidance. Version 1 peers can exchange calls without authentication.
Enabling the authentication prelude requires support on both sides.

If the service ignores or receives no `retry_after_ms` on the `execute`
frame, the script gets a wait only if the caller includes one on the failure.

`value` is a JSON value, including `null`. `args` is a JSON object. Use the
`ok` flag to distinguish success from failure. A failure without a message
is delivered as `the call failed` by the Go service.

`id` pairs a call and response within this connection. The service allocates
positive IDs, and a caller returns each ID unchanged. `seq` numbers admitted
calls from 1 in the order the supervisor started them. The final call summary
uses the same `seq`. Broker IDs and sequence numbers have different owners,
so join a response by `id` and join a call summary by `seq`.

Calls can overlap, and responses can arrive in any order. The service sends at
most `max_parallel_calls` calls at a time and holds the others, in the order
they started, until an earlier call is answered. `call_timeout_ms` starts when
the service sends a call, not while it waits. The dispatcher independently
refuses calls outside `functions` or above `max_calls` without calling the
upstream. It works on at most `max_parallel_calls` calls at a time. A call
holds its slot until its response is written, or, if it was canceled, until
its handler returns. Calls that arrive meanwhile wait for a slot in the order
they arrived. The Go client and service close the connection when a frame
cannot be written within 10 seconds. Duplicate responses and
responses whose call is no longer pending are ignored.

The supervisor and dispatcher each answer up to 1,000 refused calls per
execution. The next refusal stops the run with `limit_exceeded` and the
reason for that refusal. These calls do not use the `max_calls` budget. A
call refused because a catalogue refresh withdrew its function does use that
budget and does not count toward the 1,000.

If the per-call deadline expires or the execution ends while a call is
pending, the service sends a cancellation frame for that call.

```json
{"t":"cancel","id":1}
```

The frame may carry an optional `reason`. The one value is `call_deadline`,
sent when the call's own time limit ran out:

```json
{"t":"cancel","id":1,"reason":"call_deadline"}
```

The dispatcher counts such a call as a timeout of the upstream. A frame with no
`reason`, or with any other value, is a plain stop and says nothing about the
upstream. A service or dispatcher that does not know the field leaves it out or
ignores it, so remote timeouts reach the health record only when both know it.

Cancel the corresponding handler context and stop its work. A late response
is ignored. The handler must honor cancellation. The Go client waits for its
handlers to finish before returning from `Execute`.

## Finish and failures

Successful execution ends with a `done` frame. A script failure also uses
`done`, with `ok` false and an error in its result.

```json
{"t":"done","result":{"ok":true,"result":42,"result_truncated":false,"logs":[],"logs_truncated":false,"error":null,"calls":[{"name":"get_count","seq":1,"duration_ms":1.2,"bytes":8,"outcome":"ok"}],"ignored_output_lines":0,"startup_ms":50,"duration_ms":2}}
```

```json
{"t":"done","result":{"ok":false,"result":null,"result_truncated":false,"logs":[],"logs_truncated":false,"error":{"type":"TypeError","message":"bad shape","line":2},"calls":[],"ignored_output_lines":0,"startup_ms":50,"duration_ms":2}}
```

`result` carries the script's JSON return value. When `result_truncated` is
true, it instead carries a JSON string containing the retained prefix of the
serialized value. `logs_truncated` reports dropped or shortened logs.
`error.line`, when present, is a positive 1-based script line.
`startup_ms`, `duration_ms` and call durations are numeric milliseconds.

Call summaries preserve start order. Their outcomes are `ok`, `error`,
`timeout`, `refused`, or `interrupted`. `seq` is omitted for a call the
supervisor refused before dispatch. `bytes` counts the returned call value's
bytes. A failed call may carry `error` with the message the script received, and
the same optional `kind`, `retry` and `retry_after_ms` that the script was told.
A call the supervisor refused has `kind` `refused` and `retry` `no`.
The summary holds at most 1,000 calls. Optional `omitted_calls` counts later
calls omitted from that summary.

When calls are omitted, the runner sends `omitted_call_errors_complete: true` to
confirm it checked for failures and interruptions beyond the cap. Optional
`omitted_call_error_functions` lists the distinct allowed function names with
at least one such outcome. An empty or absent list with the marker set means
no omitted calls failed or were interrupted. Omitted calls reported without
the marker have unknown outcomes. A known upstream call failure still takes
precedence when the dispatcher classifies a successful
script for metrics.

A request the service cannot execute receives a `failed` frame followed by
connection close.

```json
{"t":"failed","code":"invalid_request","message":"protocol version 2 is not supported; this service speaks version 1"}
```

| Failure code | Meaning |
| --- | --- |
| `busy` | Every service execution slot is occupied |
| `limit_exceeded` | Service ceiling refused a request; the `ceiling` object carries `limit`, `requested` and `maximum` |
| `invalid_request` | Invalid version, limits, request, or unavailable language |
| `frame_too_large` | The initial frame exceeded the configured bound |
| `bad_frame` | The first frame was malformed or had an unexpected type |
| `unavailable` | The executor could not run the script |

The default service concurrency is four executions across connections. It
waits up to 10 seconds for the first frame. When execution has started,
closing the caller connection cancels the script. A malformed, oversized,
incomplete or unexpected caller frame also cancels it. Only `result` frames
are accepted from the caller during execution. Cancellation of the service's
own context closes the listener and stops active executions.

The Go client sets an overall connection deadline of the script wall time
plus 30 seconds for TypeScript and JavaScript, or 60 seconds for Python.
The supervisor allows 15 seconds for a Deno or Monty process to become
ready and 45 seconds for a full CPython container. The script wall clock
starts after the guest is ready. The supervisor tears down the process
group or owned container on completion, cancellation or timeout. A lost
connection during execution is reported to the caller as a failed execution,
because the script may already have called tools. After sending the final
frame the service waits up to two seconds for the caller to close.

## Try the TCP exchange

From the repository root, start the Deno service in one terminal with the
pinned Deno binary installed.

```sh
go run ./cmd/pneumatube runner --listen 127.0.0.1:9222 --engines deno
```

In another terminal, run this Python 3 example. It acts as the dispatcher for
one synthetic tool and prints `42` after receiving the final result.

```python
import json
import socket

request = {
    "t": "execute", "v": 1, "language": "typescript",
    "code": "const r = await get_count({}); return r.n;",
    "functions": ["get_count"],
}
with socket.create_connection(("127.0.0.1", 9222), timeout=30) as conn:
    with conn.makefile("rwb") as stream:
        stream.write(json.dumps(request).encode() + b"\n")
        stream.flush()
        for line in stream:
            frame = json.loads(line)
            if frame["t"] == "call":
                assert frame["name"] == "get_count" and frame["args"] == {}
                reply = {"t": "result", "id": frame["id"], "ok": True,
                         "value": {"n": 42}}
                stream.write(json.dumps(reply).encode() + b"\n")
                stream.flush()
            elif frame["t"] == "done":
                assert frame["result"]["ok"], frame["result"]
                print(frame["result"]["result"])
                break
            else:
                raise RuntimeError(frame)
        else:
            raise EOFError("service closed before its final frame")
```

## Separate engine subprocess protocol

The Go supervisor starts a fresh trusted runner program for each script.
That program uses stdin and stdout with a different JSON-line protocol,
defined in [runner/protocol.go](../internal/runner/protocol.go). A TCP client
uses the service protocol in the preceding sections.

The supervisor first sends `nonce`, `language`, `code`, `functions`, and
`limits`. This example abbreviates the random nonce to 64 zeroes.

```json
{"nonce":"0000000000000000000000000000000000000000000000000000000000000000","language":"typescript","code":"return await get_count({});","functions":["get_count"],"limits":{"wallMs":10000,"maxResultChars":32768,"maxLogChars":16384,"maxArgsChars":1048576,"maxHeapMiB":256,"maxCalls":50}}
```

The runner emits `ready`, then zero or more `call` and `log` frames. Every
stdout frame includes the nonce as `n`.

```json
{"n":"0000000000000000000000000000000000000000000000000000000000000000","t":"ready"}
{"n":"0000000000000000000000000000000000000000000000000000000000000000","t":"call","id":1,"name":"get_count","big":false,"args":"{}"}
{"n":"0000000000000000000000000000000000000000000000000000000000000000","t":"log","x":"looked up count"}
```

Here `args` contains serialized JSON inside a string. `big` reports arguments
above the runner's size cap. The supervisor validates them and decides
whether to dispatch. It assigns the call's summary sequence itself.

The supervisor answers on stdin using `ret`.

```json
{"t":"ret","id":1,"ok":true,"value":{"n":42}}
{"t":"ret","id":2,"ok":false,"error":"count is unavailable"}
{"t":"ret","id":3,"ok":false,"error":"count is unavailable","kind":"unavailable","retry":"later","retryAfterMs":500}
```

A failed `ret` may carry `kind`, `retry` and `retryAfterMs`, which a runner
program puts on the error the script catches. They are optional, and a program
that does not read them leaves the script with the message. The names use
camel case here, as every field of this protocol does, and snake case on the
TCP exchange.

The program ends with one `done` or `error` stdout frame.

```json
{"n":"0000000000000000000000000000000000000000000000000000000000000000","t":"done","cut":false,"result":"{\"n\":42}"}
{"n":"0000000000000000000000000000000000000000000000000000000000000000","t":"error","etype":"TypeError","message":"bad shape","line":2}
```

The supervisor treats stdout as untrusted. It drops and counts malformed,
oversized and wrong-nonce lines. Its maximum authenticated line length is
`6 * max(max_result_bytes, max_log_bytes, 1048576) + 4096`. The nonce remains
in the trusted runner program and must be kept out of the script's
environment. The supervisor owns the final limits and accounting even when
an engine also enforces them.

## Implement another runner

A separate service can implement the TCP exchange while retaining the
existing dispatcher. It must support every language it advertises, enforce
the requested limits, honor connection cancellation, preserve call sequences
and return the result fields above. Place its sandbox and broker behind the
same runtime isolation boundary as the built-in service. Exposing the wire
protocol does not by itself isolate a general-purpose interpreter.

The current dispatcher accepts only `typescript`, `javascript`, and `python`.
An alternate implementation of one of those languages can use the existing
wire version. Adding a new language name also needs changes to the
dispatcher's language validation, catalogue stubs, CLI and configuration.
The built-in engine launchers are Deno and Monty. Replacing or extending a
launcher inside the Go supervisor additionally requires the engine
subprocess protocol and launcher registration.

An implementation can start its compatibility checks with the existing
service tests and local supervisor tests.

```sh
go test ./internal/remote ./internal/runner
```

### Local engine discovery

Deno discovery checks `PNEUMATUBE_DENO`, then `deno` beside the Pneumatube binary
and on `PATH`. Monty discovery checks `PNEUMATUBE_PYTHON`, then `python3`
beside the binary and on `PATH` for an interpreter with `pydantic-monty`
installed. For the Monty worker, `MONTY_BIN` overrides the worker installed
with the Python package. If the package has no worker, discovery checks for
`monty` beside Pneumatube and on `PATH`. The runner images set their engine paths.

For local development, `make tools` installs the pinned runtimes into `.tools/`
and Make recipes pass their paths explicitly when present. For a direct
`pneumatube` or `go test` invocation, export their paths from the checkout first.

```sh
export PNEUMATUBE_DENO="$PWD/.tools/deno"
export PNEUMATUBE_PYTHON="$PWD/.tools/monty-venv/bin/python"
```

The opt-in Docker tests additionally check the container boundary.
