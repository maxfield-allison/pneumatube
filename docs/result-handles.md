# Result handles

Result handles let one script leave a complete JSON result with the server and
another script read it into the sandbox. The first call returns only an opaque
reference, the top-level JSON type, and the retained byte count.

```yaml
result_handles: true
server:
  token:
    env: PNEUMATUBE_TOKEN
profiles:
  analysis:
    result_handles: true
```

The top-level setting enables the default profile. Each named profile opts in
independently. An enabled HTTP endpoint must have its own bearer token or inherit
`server.token`, including when it listens on loopback. Each handle is scoped to
the profile and the verified token. Two clients using the same token on the
same endpoint share that authorization. A local stdio connection has its own
scope and uses no bearer token. `log.debug_payloads` must be disabled when any
profile enables handles.

Call `execute` with `store_result: true`, for example with
`{"code":"return {items:[1,2,3]};","store_result":true}`. A successful response
sets `result` to null and adds a `handle` object such as
`{"id":"OSlXk43Zvs7E_x0dU_JnRs-nVsF6y311","type":"object","bytes":17}`.
The `type` is one of `object`, `array`, `string`, `number`, `boolean`, or
`null`. The response omits console output and per-call details by leaving
`logs` and `calls` empty. A failed, truncated, or unstorable result returns
`ok: false`, null `result`, and a fixed error message without a handle.
If a write may have reached the upstream, `error.hint` tells you to check which changes
already took effect before repeating any call.
Two refusals retain their own message. A saved script refused for its arguments
returns the same `invalid_script_arguments` message as without `store_result`.
A connection without handle scope returns `handle_unavailable` with the message
`result handles are unavailable for this connection`. Both refusals occur before
the script runs.
The server keeps up to 128 handles and 16 MiB of JSON per process. Each value
must fit both 1 MiB and the profile's `limits.max_result_bytes`. Handles
expire after 15 minutes. When full, the server refuses new handles until
space expires. Restarting clears all handles.
With `server.handle_peers` set, a copy can ask its peers for a handle it does not hold, at `GET <profile path>/handles/<id>` with the profile's
bearer token. The peer checks the token and profile scope. It returns the value without
moving or extending the handle. If the copy that stored it stops, the handle is lost.
Without peer lookup, send the later request to the copy that stored the handle.

In a later ad hoc script on the same endpoint and with the same credentials,
call `pneumatube_read_handle` and return only the subset or calculation the
model needs.

```typescript
const prior = await pneumatube_read_handle({id: "OSlXk43Zvs7E_x0dU_JnRs-nVsF6y311"});
return prior.items.length;
```

In Python the same function takes `id` as a keyword argument. Missing,
expired, and out-of-scope handles all produce the same error. The function
is available to ad hoc scripts in enabled profiles unless a `policy.deny`
pattern matches its name. That rule does not turn off storage or the peer
endpoint. Reviewed scripts keep their approved function lists. Result handles use the existing MCP tools
`search`, `describe`, and `execute`.

## How old the data is

A reply's `read_at` is when that script was handed to its runner: every upstream
call it made read state at or after it. Data read from a handle is older. A reply
for a script that read one or more handles also carries
`oldest_handle_stored_at`, in UTC (RFC 3339):

```json
{"ok":true,"result":3,"read_at":"2000-01-01T00:40:00Z",
 "oldest_handle_stored_at":"2000-01-01T00:30:12Z"}
```

(other reply fields omitted). It is the earliest time at which the data of any of
those handles was stored, so the data was read from its source at or before that
time. When the script that stored it read no handle, its reads were also at or
after the `read_at` of its own reply. A script that reads a handle and stores a
new result keeps the older time on the new handle, whatever else it read in the
same run.

The value is `"unknown"` when the time is not known for any one handle the script
read, for example when a peer reply omits the stored time. The field is absent
when the script read no handle. A script that
failed after reading a handle still carries it. With `server.handle_peers`, the
time comes from the clock of the copy that stored the handle.
