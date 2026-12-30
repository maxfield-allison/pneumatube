# Record and replay a script

The Pneumatube project maintains the recording format. The operator starts a
recording explicitly with `pneumatube run`. The replay command and other
developers who use the file as a test input consume the same versioned format.

```sh
pneumatube run --config read-profile.yaml --profile readonly --record inventory.json inventory.ts
pneumatube run --replay inventory.json inventory.ts
```

Use `--record` with an upstream configuration whose effective profile contains
only declared read tools, or with a synthetic `--fixture`. The command retains
its normal result on standard output. It publishes a new, private file only
after the runner returns a usable call trace. An existing path is refused.
Recordings contain tool arguments and results. Handle them as private test
inputs from the selected source.

Replay runs the supplied script in the local sandbox. It takes the language and
callable names from the recording and uses the usual local limits, with enough
call slots to replay the trace. A language override must agree with the file.
The script can be edited for regression checks if it still makes the same calls.
Replays require no upstream configuration, credentials, or runner service.

## Version 1 JSON

- `version` is the number `1`. Other versions are refused.
- `language` is `typescript`, `javascript`, or `python`.
- `source_sha256` is the lowercase SHA-256 of the recorded script's exact bytes.
- `functions` is an array of distinct sandbox function names, possibly empty.
- `calls` is an array ordered by call start. Each row has `function`, an
  `arguments` JSON object, and exactly one outcome. `result` is the JSON
  value the tool returned, including `null`, or `error` is the bounded error
  message the runner gave the script, stored as a JSON string whose decoded
  text is at most 2,000 UTF-8 bytes. An empty array represents no calls.

For each invocation, replay matches the next sequence number, function name
and JSON arguments. Object key order is immaterial, array order is significant,
and numbers retain their JSON spelling. Argument strings must represent valid
Unicode scalar values. Calls that differ, appear out of
sequence, or remain unused make the replay fail even if its script catches an
error. Parallel calls are matched by their runner-assigned start sequence.
Recorded tool errors are delivered to the script as ordinary tool exceptions.
Scripts can catch the exception and read the same message in both modes.
Version 1 stores error text only, so replay provides no recorded `kind`,
`retry`, or `retry_after_ms` values.
To test a script branch that uses those fields, run it against a test upstream
that produces the corresponding failure and check the fields the script sees.
In a Go runner test, a call handler can return an error with the required
guidance. The capture reports tool outcomes and call order. Timing comes from
the replay run.

A call rejected by the runner, timed out, or interrupted makes the recording
unusable. Version 1 accepts at most 1,000 calls and a file up to 8 MiB.
Use `--fixture` to supply one canned value per function without a recording.
