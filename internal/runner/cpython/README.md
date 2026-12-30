# Full CPython guest

This package embeds `guest.py` as `cpython.Source []byte`. It runs **one** Python script
per process using CPython 3.11 or newer, with the installed standard library. It supplies no
launcher, engine registration, local fallback, network service, or sandbox. The distinct
CPython engine must be explicitly selected; its script language on the existing wire remains
`python`. The existing Monty Python engine stays separate.

The required outer adapter launches this program in a qualified **gVisor** workload. An image
alone does not establish isolation. The guest is allowed to execute arbitrary Python, import
`os`, access its own files and descriptors, and spawn processes. Consequently every guest
frame is untrusted, including `ready`, `done`, and `error`. Script code can inspect or replace
this bridge. Never send the supervisor's nonce, upstream credentials, host environment,
container socket, or host mounts into the guest.

The outer adapter must hold the nonce outside the workload, parse and validate guest frames,
and add `n` only on its own supervisor-facing channel. Never forward raw guest stdout onto
that channel. The existing supervisor must still validate function allowlists, duplicate call
IDs, JSON argument objects, argument/result/log sizes, call counts, cancellation and wall
deadlines. Resource and capability limits belong outside the guest: gVisor runtime identity,
network denial, a read-only root, private ephemeral writable space, a non-root identity,
memory/CPU/PID limits, and whole-workload termination/reaping on every exit path. A failure to
establish that boundary must fail closed, with no ordinary local CPython retry.

## Inner wire protocol

Use dedicated stdin/stdout pipes, UTF-8 newline-delimited JSON objects, one frame per line.
These are the existing subprocess frame fields **without** `nonce` or `n`; this inner channel
is not the remote TCP runner protocol. There is no length-prefixed header, version handshake,
or run ID: each new process is one run. Stderr is diagnostic data and must be bounded/drained
by the adapter. Raw writes by scripts can corrupt either stream; parse failure must fail the
run, rather than turn script output into privileged control.

First write exactly these four init fields. Limit values are positive integers in UTF-8 bytes
despite the inherited `Chars` names; `wallMs` is milliseconds and `maxHeapMiB` is MiB.

```json
{"language":"python","code":"answer = await lookup(value=21)\nprint('complete')\nanswer['value'] * 2","functions":["lookup"],"limits":{"wallMs":10000,"maxResultChars":65536,"maxLogChars":8192,"maxArgsChars":1048576,"maxHeapMiB":128,"maxCalls":50}}
```

The guest refuses unknown init fields, including `nonce`, a language other than `python`,
code over 1 MiB, and malformed limits. Function names must be distinct lowercase ASCII Python
identifiers of at most 128 characters, with no Python keywords; at most 4096 names are accepted.
`functions:null` is accepted as the existing Go init frame's spelling of an empty list.
Each input line, including its newline, must fit in 32 MiB before JSON decoding. A partial
line at EOF is invalid. The adapter must bound guest output independently before decoding it.

The guest emits `ready` after successful compilation and before executing the script body.
Compilation failure emits `error` without `ready`. Tool functions are async, take keyword
arguments, and emit a JSON object serialized into the `args` **string**. IDs begin at 1 and
increase once per attempted call; concurrent calls can complete in any order. These IDs are
not the supervisor's accepted-call sequence numbers.

```json
{"t":"ready"}
{"t":"call","id":1,"name":"lookup","args":"{\"value\":21}","big":false}
```

Reply on stdin using the existing `ret` fields. Successful absent `value` means JSON null.
An unsuccessful reply raises `RuntimeError` in the script, which the script may catch.

```json
{"t":"ret","id":1,"ok":true,"value":{"value":21}}
```

```json
{"t":"ret","id":1,"ok":false,"error":"the tool declined this request"}
```

An unsuccessful reply may also carry `kind`, `retry` and `retryAfterMs`. The guest then
raises a `RuntimeError` subclass with `kind`, `retry` and `retry_after_ms` attributes (each
`None` when absent), and the same values come from `call_error_info(exc)` in the script scope,
which is the spelling the Monty runner offers too. The error `etype` stays `RuntimeError`.
A guest that is sent none of the three fields raises the same error with the three attributes
`None`, so an older supervisor needs no change. The guest's own call-limit refusal carries kind `refused`
and retry `no`.

The matching pending ID is consumed exactly once. An unknown, duplicate or malformed reply
terminates with `error` type `runner_died`. An argument exceeding its byte cap sends
`"big":true,"args":""`, allowing the supervisor to refuse and account for it. The guest has
a cooperative call-count check; only the outer supervisor's count is authoritative.

Ordinary stdout/stderr writes become `log` frames; stderr lines have `[error] ` prefixes.
The guest bounds its partial-line storage and crosses the log byte budget once, by at most
four bytes plus a line separator, so the supervisor can mark log truncation. It then stops
emitting logs. Direct descriptor writes bypass this convenience capture and remain untrusted.

```json
{"t":"log","x":"complete"}
{"t":"done","result":"42","cut":false}
```

The result is serialized JSON in a **string**, matching the existing subprocess protocol.
The final expression is the result unless the body returns explicitly; an empty body or no
result produces `"null"`. The body supports top-level `await` and `return` by compiling an
async function; this is a script body, not an imported Python module. Nested functions,
classes, generators and standard-library imports use CPython semantics. Tuples become JSON
arrays, sets become sorted arrays (using `repr` order when necessary), and date/time values
become ISO strings. Bytes and other unsupported objects, circular values, NaN and infinity
produce `invalid_result`. Oversized results are UTF-8 prefixes with `cut:true`; the outer
supervisor converts those prefixes to a JSON string in its public result.

```json
{"t":"done","result":"\"long res","cut":true}
{"t":"error","etype":"ValueError","message":"fixture failure","line":2}
{"t":"error","etype":"invalid_result","message":"Out of range float values are not JSON compliant: nan","line":0}
```

`done` and `error` are terminal and are followed by immediate process exit. Error messages
are limited to 4096 UTF-8 bytes; `line` is the innermost original script line, or zero when
unknown. Other error types are Python exception names, including `SyntaxError` and
`SystemExit`. Invalid init exits 4 with a bounded stderr diagnostic and no protocol frame.
Normal completion exits 0; a terminal error exits 1. Broken protocol/output can exit 7 or
terminate without a terminal frame and must be reported by the outer adapter as a failed run.

There is no guest `cancel` message. Closing stdin ends a waiting guest with `runner_died`.
The adapter must terminate and reap the entire isolated workload on cancel, deadline,
disconnect, terminal frame, or unexpected exit, including subprocesses. The guest's
`wallMs + 2 seconds` self-destruct timer exits 3 and is only a best-effort failsafe: arbitrary
Python can defeat it. `maxHeapMiB` is validated metadata; the guest applies no memory sandbox.

## Source qualification

`go test ./internal/runner/cpython` executes only handwritten trusted synthetic fixtures in
local subprocesses. It checks full Python features, concurrent call/reply ordering, errors,
UTF-8 caps and malformed input. It does not establish isolation. The tests reuse the project's
Python test locator; missing Python/Monty skips locally and fails in CI.

`deploy/cpython/Dockerfile` uses the existing pinned distroless CPython base and runs a single
non-root guest with `-I -u`; build from the repository root. It contains no listener and no
health probe. Building it does not prove the selected container runtime is gVisor. Qualification
must separately demonstrate runtime identity, denial of network/host access, bounds and cleanup
under the final outer adapter before any model-written script is admitted.
