# Errors written for repair

A model that writes a script gets one more attempt only if the error tells it what to change. When
a script fails, `error` can include the repair fields below alongside `type`, `message` and
`line`. Each field is omitted when it does not apply. An unrecognized error can still carry
`source`.

| Field | What it holds | Cap |
|---|---|---|
| `function` | The function the failure came from or through: a tool error, a refused call, a call that timed out, a call made with the wrong kind of arguments, or the call whose result the script misused | a valid function name |
| `stub` | That function's full stub in the script's language, as `describe` writes it. Absent when the script may not call the function, and for a failure outside the script (see below) | 2,000 UTF-8 bytes, including the `... [stub cut; call describe for the rest]` marker when clipped |
| `source` | The text of the failing script line, trimmed. Present when `line` is, except for a failure outside the script | 200 runes, ending in `...` when cut |
| `hint` | A short repair hint using fixed wording. It holds no upstream error text | 240 runes |

Before a script receives an upstream failure, Pneumatube limits a tool-reported error message to
2,000 UTF-8 bytes. For a JSON-RPC rejection, it replaces ASCII control characters with spaces
and limits the upstream detail to 120 UTF-8 bytes before adding the tool name and rejection kind.
If either limit is exceeded, the text is cut at a character boundary and ends in `...[cut]`
within the limit. When a script throws, the runner can clip its exception text before sending
it to the server. Deno keeps up to 4,096 UTF-16 code units, Monty keeps up to 4,096 Unicode code
points, and the CPython guest keeps up to 4,096 UTF-8 bytes. These runner limits include
`...[cut]` when the text is clipped, and the cut keeps whole code points. The server's final
`error.message` can include upstream wording. If the server has to clip the message, it keeps
up to 4,096 UTF-8 bytes of text followed by one `...[cut]` marker.

In all, the repair fields add at most 2,000 bytes of stub, 200 runes of source and 240 runes of
hint, or about 2.5 KB of ASCII text, almost all of it the stub. For other failures involving a
call, the reply can still include `function` and `stub`.

**No repair material for a failure outside the script.** The stub and the failing line help a model
that wrote a wrong argument. They do nothing for an upstream that is down, so a reply whose `kind` is
`unavailable`, `timeout` or `unauthorized`, or whose `type` is `busy`, `shutting_down`,
`unavailable` or `runner_died`, leaves out `stub` and `source`. `function` stays, so the model still
sees which call failed. The same set of failures carries the `status` block described under
"Whether to try again". A script that ran past its own wall limit (`type: timeout`) is not in the set,
because a leaner script can meet the limit.

```json
{"ok":false,"result":null,"logs":[],"calls":[{"name":"list_items","duration_ms":1.2,"bytes":0,"outcome":"error","origin":"demo/list_items#1"}],
 "result_truncated":false,"logs_truncated":false,
 "error":{
  "type":"Error",
  "message":"invalid arguments: json: cannot unmarshal number into Go struct field .status of type string",
  "line":2,
  "function":"list_items",
  "stub":"interface ListItemsArgs {\n  labels?: string[];\n  /** Most items to return. */\n  limit?: number;\n  /** Only items with this status. */\n  status?: \"open\" | \"closed\";\n}\n\ninterface ListItemsResult {\n  items: { id: number; title: string; owner_id?: number; status?: string }[];\n  total: number;\n}\n\n/** List items, optionally filtered by status. */\ndeclare function list_items(args: ListItemsArgs): Promise<ListItemsResult>;",
  "source":"return await list_items({status: 5});",
  "hint":"The upstream rejected the arguments of list_items; match the names, types and required fields in its stub."}}
```

(The real reply is one line; this one is wrapped to read.) The first case that matches wins:

| Case | Hint |
|---|---|
| The script outran its wall limit | The script ran past its 10s limit; make fewer calls, narrow their arguments, or start independent calls together with `Promise.all` (`asyncio.gather` in Python). |
| An upstream call failed as `unavailable` or `timeout`, and the error carries `retry_after_ms` | The hint gives the wait and warns you if a write may have reached the upstream. |
| One call outran the call timeout | `slow_tool` did not answer within 5s; narrow its arguments or call it fewer times, and start independent calls together with `Promise.all` (`asyncio.gather`). |
| The upstream timed out on its own clock | `slow_tool` did not answer in time; narrow its arguments or call it fewer times, and start independent calls together with `Promise.all` (`asyncio.gather`). |
| The call-count limit | The script reached its limit of 50 function calls; fetch more per call with the tool's own filters or limits, or split the work across execute calls. |
| A saved script this profile offers, called as a function | Use a separate `execute` call with the script name and arguments, for example `{"script":"script_inventory","arguments":{}}`. |
| A name that is not defined, or a call refused as not available | `list_item` is not defined or not available here; did you mean `list_items`? (or, with no close name: ...; call search to find the function you need.) |
| Positional arguments | TypeScript and JavaScript: `get_user` takes one object, as in `get_user({ key: value })`; the stub lists the keys. Python: `get_user` takes keyword arguments only, as in `get_user(key=value)`; the stub lists the argument names. |
| The upstream did not know the tool, and the catalogue was refreshed | The upstream no longer has the tool behind `echo`, and the catalogue was refreshed; call search or describe for the functions it has now. |
| The upstream rejected the arguments (its message says invalid, missing or required) | The upstream rejected the arguments of `list_items`; match the names, types and required fields in its stub. |
| A Python feature the interpreter lacks | This Python sandbox does not have that feature; rewrite as the message says, using plain loops, lists and dicts. |
| An unavailable Python import | This module is unavailable in the selected Python runner. Use a supported module or a function listed by search. See [Python scripts](scripts.md#python-scripts). |
| A call returned text and the line reads fields from it | `echo` returned text, so reading fields from it fails; return the text as it is, or parse it first if it holds JSON. |
| A call used without `await` | `list_items` returns a Promise (a coroutine in Python); put `await` before the call, as in `const r = await list_items({ ... })`. |

**A hidden function says nothing.** A function that exists upstream but is hidden by the policy is
not defined in the script, so it fails like a name that does not exist, and gets the same
sentence. The hint never says whether a name is hidden, and the suggestions come only from the
visible functions. The same holds for a forged call to a hidden function.

**What is guessed, and from what.** The supervisor records the error text each failed call gave
the script. The server prefers exact matches with the script's error message. When there are
no exact matches, it looks for calls whose full error text appears within the message. This
can match rethrown or wrapped errors. The server uses the latest call if all matches at that
priority agree on the function, full error text, and details that affect repair advice.
When matches disagree or none are found, the server uses the script error type for retry
guidance. It does the same when the run made more calls than the reply lists, because a call left
out may be the one that failed. The rule uses the text that reaches the server, which a script can also reproduce
on its own.
The two cases that read the script, a text result used as an object and a call without `await`,
look at the failing line and at the assignments before it (`const r = await echo(...)`), and they
act only when the error message has the matching shape. They stay silent rather than guess when
the text shows nothing. Not detected:

- A script that ends with an unawaited call, or puts one in a value it returns. TypeScript
  returns `{}` for a Promise, and Python returns the string `<coroutine external_future(0)>`, in a
  reply with `ok: true`. Nothing fails, so there is no error to hint on.
- An upstream that rejects arguments in words the marker list does not know. The error then has
  `function` and `stub` and no hint.
- A TypeScript or JavaScript script that throws something that is not an `Error`, such as
  `throw "text"`. The language gives such a value no stack, so the error has no `line` and no
  `source`. Python errors that Monty ends from outside, a memory or time limit, also have no line.

## Whether to try again

A failed script tells the model whether running the same request again can help, so that it does
not guess. Three fields carry it. `retry` is on every error; `retry_after_ms` and `kind` appear only
where they apply.

| Field | Values | Meaning |
|---|---|---|
| `error.retry` | `now`, `later`, `no` | `no`: the same request fails again, so change it or stop. `later`: waiting can help, because the cause is a state that passes. `now`: the request never ran and can be sent again at once. No failure reports `now` today, because a call that lost its connection may have run, and a refused slot is still busy; the word is part of the contract for a case that is proved safe |
| `error.retry_after_ms` | whole milliseconds | How long to wait before the retry. `busy` uses 2000. Transient failures use the configured wait described below |
| `error.kind` | `unavailable`, `timeout`, `too_large`, `rejected`, `unauthorized`, `tool_error` | How the upstream call that caused the failure failed. Absent unless an upstream call caused it |

| Error `type` | `retry` | Why |
|---|---|---|
| `busy` | `later` | Every slot was in use; one frees soon. `retry_after_ms` is 2000 |
| `unavailable` | `later` or `no` | A runner that could not start or return a result reports `later` with the configured wait. A refused shared secret gives `no` without a wait. Correct the secret before retrying |
| `runner_died` | `later` | The engine ended without an answer; a new one starts for the next script. |
| `timeout` | `no` | The script outran its wall time, and the same script does it again |
| `limit_exceeded` | `no` | The script went on calling after 1,000 of its calls had been refused, for example past `max_calls` or for a function it may not use (a call refused after a refresh does not count toward the 1,000); or the runner service allows less than the profile asks for. The message says which |
| `shutting_down` | `no` | This server is stopping |
| `code_too_large`, `invalid_code`, `invalid_execute`, `unsupported_language`, `unsupported_feature`, `script_unavailable`, `invalid_script_arguments`, `invalid_script_result`, `invalid_result`, `handle_unavailable`, `handle_storage`, `canceled` | `no` | The request or script itself must change |
| any other (a script's own error) | `no` | Inspect the error and fix the script before rerunning |

When an upstream call caused the failure, the call's own answer replaces the type's, and `kind` says
how it failed:

| `kind` | `retry` | Meaning |
|---|---|---|
| `unavailable` | `later` | The upstream could not be reached, or the connection broke |
| `timeout` | `later` | The call did not finish within `limits.call_timeout` |
| `too_large` | `no` | The response is over `limits.max_response_bytes` |
| `rejected` | `no` | The upstream refused the request at the protocol level, for example because the arguments are wrong |
| `unauthorized` | `no` | The upstream refused the credential |
| `tool_error` | `no` | The tool ran and reported an error |

The same words reach the script. A call that fails throws an error that carries them:

| Language | How a script reads them |
|---|---|
| TypeScript, JavaScript | `e.kind`, `e.retry` and `e.retryAfterMs` on the thrown `Error` |
| Python on the full CPython runner | `e.kind`, `e.retry` and `e.retry_after_ms` on the raised `RuntimeError` |
| Python on Monty | `call_error_info(e)`, which returns a dict with the same three keys. Monty cannot put attributes on an exception, and a script cannot subclass one, so a function stands in. `call_error_info` is a reserved function name; a tool called that is renamed `call_error_info_tool` |

**How long to wait.** `later` alone does not say when. A model that retries at once meets the same
outage, so an error carries `retry_after_ms` where a pause is what cures it: a call that failed as
`unavailable` or `timeout`, or the server's own `unavailable` marked `later`. `runner_died` reports `later` without a wait. `resilience.retry_after` sets the value
(default `5s`, from `0` to `5m`; `0` omits the wait; the environment form is
`PNEUMATUBE_RESILIENCE_RETRY_AFTER`). `busy` keeps its own 2000, and a failure no pause cures (`unauthorized`,
`rejected`, `too_large`, `tool_error`, a script's own error) has none. A script that catches the error
reads the same number as `e.retryAfterMs` (`e.retry_after_ms` on the CPython runner, `call_error_info(e)`
on Monty).

Before repeating any call from a script that tried to write, check which changes already took
effect. Retry hints and [stored-result errors](result-handles.md) can remind you to check.
A retry hint for a read can suggest waiting before running the script or making the call again.

| Language | How a script waits `ms` | Holds the wait to the wall time by |
|---|---|---|
| TypeScript, JavaScript | `await new Promise(r => setTimeout(r, ms))` | the supervisor ends the script at `limits.wall_time` |
| Python on Monty | `import asyncio`, then `await asyncio.sleep(ms / 1000)` | Monty refuses a sleep longer than `limits.wall_time` at once, and the supervisor ends the script at it |
| Python on the full CPython runner | the same `asyncio.sleep` | the supervisor ends the script at `limits.wall_time` |

A wait inside the script counts against its wall time (10s by default), together with the call it
repeats. The hint suggests a wait inside the script only when the wait is at most half the wall time.

A call refused before it was sent (an unavailable function, arguments over the limit, the call
limit, or a function that a refresh removed or turned into a write while the script ran) has
`kind` `refused` and `retry` `no` inside the script. `refused` is not an upstream failure and never
appears in the reply's `error.kind`. A value a script threw itself carries none of these. Each
field is absent when the call has nothing to say, so a script reads `e.retry` and checks for
`undefined`, or `call_error_info(e)` and checks for an empty dict. Each `calls` row records
the call's outcome.

A direct tool (see [direct tools](direct-tools.md)) has no JSON error. Its failure text ends
in a word that a client can match: `direct tool call failed or timed out; retry: later`. The word is
`now`, `later` or `no`, with the same meaning.

**The state behind a failure.** When the cause lies outside the script, `error` also carries `status`,
a few fields on the state the server already holds, so that the model can tell a wait from a stop
without another call. It is present for `busy`, `shutting_down`, `runner_died`, the server's own
`unavailable`, and an upstream call that failed as `unavailable`, `timeout` or `unauthorized`. It is
absent on success and on every error the script caused: a script that threw, a tool's own error, a
rejected request, a response over the limit, a call the sandbox refused, a script that ran too long.

| Cause | Fields of `status` |
|---|---|
| `busy` | `slots_in_use`, `slots` and `waiting`: the profile's own numbers when its own cap is full, the pool's otherwise |
| `shutting_down` | `draining: true`, with the fields below for the upstream doing worst |
| an upstream call that failed as `unavailable`, `timeout` or `unauthorized` | `upstream` (as the configuration names it), `state` (`ok`, `degraded`, `unreachable` or `credential_refused`), `for_s` (whole seconds in that state) and, when true, `catalogue_stale` |
| `runner_died`, server `unavailable` | the same upstream fields, for the upstream of the profile that is doing worst |

A busy error reads `"status":{"slots_in_use":4,"slots":4,"waiting":2}`, and an upstream that is down
reads `"status":{"upstream":"demo","state":"unreachable","for_s":95}`. The block holds fixed words and
counts, never a URL, a header or the upstream's own text, and it adds under 200 bytes to a failure and
nothing to a tool description. A direct tool's failure text carries the same object as compact JSON,
before the retry word: `direct tool is busy; status: {"slots_in_use":1,"slots":1,"waiting":0}; retry: later`.
`resilience.status_on_errors: false` (or `PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS=false`) leaves it out.

**A script that keeps what it got.** One failed call need not fail the script. This one catches each
failure, keeps the results it has and lists what is missing, so that the model retries only the part
that can work:

```ts
const results = [];
const failures = [];
for (const id of ids) {
  try {
    results.push(await get_user({ id }));
  } catch (e) {
    failures.push({ id, kind: e.kind, retry: e.retry, message: e.message });
  }
}
return { results, failures, retryable: failures.filter((f) => f.retry === "later").map((f) => f.id) };
```

The Python version on Monty reads the same fields through `call_error_info(e)`:

```python
results, failures = [], []
for uid in ids:
    try:
        results.append(await get_user(id=uid))
    except RuntimeError as e:
        info = call_error_info(e)
        failures.append({"id": uid, "kind": info.get("kind"), "retry": info.get("retry"), "message": str(e)})
{"results": results, "failures": failures}
```
