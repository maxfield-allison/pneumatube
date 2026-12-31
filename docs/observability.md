# Observability

Enable either destination in the Pneumatube configuration:

```yaml
observability:
  metrics_listen: "127.0.0.1:9090"
  trace_endpoint: "http://127.0.0.1:4318/v1/traces"
```

Both settings are optional and disabled by default. The separate metrics
listener accepts a numeric loopback address, unless `observability.metrics_allow_remote` is set (see
"Serving beyond loopback"), and serves `GET /metrics` and the health endpoints
below. It is available in HTTP and stdio serving modes. Scrapes do not pass through
the MCP endpoint or include MCP credentials. On loopback, the listener answers a request with
a Host header that is not a loopback name with a 403, as the MCP listener does. Call spans represent calls
that reached the broker after admission checks. Direct calls have no script
span and use the `other` language label.

## Metrics and traces

An empty trace endpoint disables span export. A configured endpoint must be
an explicit HTTP or HTTPS URL without credentials, a query, or a fragment.
Its path is used verbatim. The exporter uses verified TLS for HTTPS, no
ambient proxy or authorization headers, a two-second request/export bound,
and no retries. Batching holds at most 128 spans, exports at most 32 per
batch, and flushes every 250 milliseconds. A full queue can drop spans.
Shutdown flushes pending spans within two seconds.

Script and call spans use fixed names. Their only attributes are profile, language,
operation and outcome. Correlation logging can use their trace and span IDs.

The metrics handler serves Prometheus text format 0.0.4. It exposes
`pneumatube_operations_total` and the histogram
`pneumatube_operation_duration_seconds` with labels `profile`, `language`,
`operation` and `outcome`. Durations are seconds. Histogram bounds are
0.005, 0.025, 0.1, 0.5, 1, 5, 10, 30, 60 and positive infinity.

Scripts that wait for a slot add two more series, both with the `profile` label.
`pneumatube_script_queue_wait_seconds` is a histogram, with the same bounds, of how long
each script spent in the queue, labelled `result` as `granted` (it got a slot), `timeout`
(`limits.queue_wait` passed), `canceled` (its caller went away) or `shutdown`. A script that
did not wait is not counted. The duration of a script's operation includes its wait in the
queue; `queued_ms` in the script's log line says how much of it that was.
`pneumatube_script_busy_total` counts scripts refused as `busy`, labelled `reason` as `no_queue` (queueing is off), `queue_full` or `queue_timeout`.

The observer accepts a fixed list of at most 64 profile names. Use lowercase
letters, digits and hyphens in the configuration, up to 32 characters. Start
with a letter or digit for the observer to recognize the name. Unlisted
or unrecognized names become `other`.
Languages are `typescript`, `javascript`, `python` or `other`.
Operations are `script` or `call`. Outcomes normalize to `ok`, `error`,
`timeout`, `refused`, `canceled`, `unavailable`, `too_large`, `rejected`, `unauthorized`,
`tool_error` or `other`. A failed call (`operation="call"`) carries the kind of its failure as its
outcome: `unavailable`, `timeout`, `too_large`, `rejected`, `unauthorized` or `tool_error`, the same
words the error of an `execute` reply calls its `kind`. A call refused because a refresh withdrew its
function has the outcome `refused` and sets no `kind`. `error` is left for a call that failed with no
known kind and for a script that threw. The kinds are a fixed list, so they add at most ten series
for each profile and language.
Metrics omit request and trace IDs. Usage metrics can label by function and saved-script name
(see "Usage metrics").

The contract follows the Prometheus text exposition and OpenTelemetry Go
instrumentation interfaces. [Prometheus exposition](https://prometheus.io/docs/instrumenting/exposition_formats/) · [OpenTelemetry Go](https://opentelemetry.io/docs/languages/go/instrumentation/)

## Health of the upstreams

Pneumatube keeps a small in-memory record of how each upstream is doing and of how busy the
script slots are. It has no loop of its own and makes no extra call to an upstream: the client
reports into it from the places where it already learns something (a call that came back or
failed, a catalogue refresh, a session that was replaced, a read that was sent again). It is on
whatever the configuration, and costs a few counters per upstream.

Each upstream is in one of four states. The first that applies wins:

| State | Meaning |
|---|---|
| `credential_refused` | The last answer was a refusal of the credential (HTTP 401) that the token's source could not renew. Any other answer ends it. |
| `unreachable` | The last attempt, a call or a catalogue refresh, failed because the upstream could not be reached, and nothing has answered since. |
| `degraded` | The upstream answers, but its last catalogue refresh failed, or a call timed out or lost its connection less than `resilience.degraded_window` ago. |
| `ok` | None of the above. |

An answer of any kind ends `credential_refused` and `unreachable`: a result, a tool's own error, a
rejection of a request or a response over the size limit all show that the upstream is there. A
timeout or lost connection within the window keeps `degraded` on. When the window ends the
state returns to `ok` by itself, with `since` set to the end of the window. A failed catalogue
refresh keeps `degraded` until a refresh works.
`resilience.degraded_window` defaults to 1 minute and may be set from 1 second to 1 hour, in the file
or with `PNEUMATUBE_RESILIENCE_DEGRADED_WINDOW`.

Profiles that share an upstream share its record, so a call that outlasts one profile's shorter
`call_timeout` marks that upstream `degraded` for all of them, for the degraded window.

For each upstream the record also holds when the state last changed (`since`), when a call last
returned a result, the time and result of the last catalogue refresh (and, for a failed one, a fixed
word for how it failed), how many tools the last good refresh listed, and three counts since the process
started: credential refusals that a call or a listing met, sessions replaced after a broken
connection, and reads sent again. A catalogue is `stale` when its last refresh failed, because the
catalogue in use is then the last good one.

For the server it holds the script slots in use and their limit, the scripts waiting for a
slot, and whether the server has begun to stop (`draining`), for the whole pool and for each
profile. A profile with no cap of its own has the pool's limit.

The record holds no URL, header, error text or tool name: only fixed words, counts and times.

### The status tool

`server.status_tool: true` (`PNEUMATUBE_SERVER_STATUS_TOOL=true`) offers the MCP tool `status`,
that returns the `/status` snapshot, narrowed to the profile that was asked: its own upstreams and its
own slots. It is for a client that can ask a tool but cannot reach the metrics listener. It is off
by default to keep the tool list small for clients that send it to the model.
The default configuration offers `search`, `describe` and `execute`. Tests enforce a 2,880-byte
budget for the default list and a separate 240-byte budget for the `status` entry.

### Serving beyond loopback

A kubelet's HTTP probe and a Prometheus scrape reach a pod from outside its own loopback, so a
loopback-only listener cannot serve them. `observability.metrics_allow_remote` (default `false`;
`PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE`) lets `metrics_listen` be any `host:port` the
configuration check accepts, such as `0.0.0.0:9464` or `[::]:9464`:

```yaml
observability:
  metrics_listen: "0.0.0.0:9464"
  metrics_allow_remote: true
```

With it `false`, the default, only a numeric loopback address is accepted and the error text is
unchanged. Setting it `true` with no `metrics_listen` is a configuration error that says so.

The listener asks for no credential, loopback or not, so a remote one is open to whoever can reach
the port. The server logs one warning at start, "the metrics listener is not on loopback and its
endpoints need no credential: limit who can reach it with network policy", with the listen address
it already logged; a listener that bound a loopback address logs none. Limit the port with a
network policy or a firewall to the prober and the scraper. The listener serves the same data
on every address. `/metrics` can expose function and saved-script names from multiple profiles.
Set `observability.function_labels: false` to remove function labels. `/status` reports
configured upstream names, states, counts and times.

`pneumatube status --config <file>` follows the setting. When the configured address is a wildcard
(`0.0.0.0:PORT`, `[::]:PORT` or `:PORT`), it asks `127.0.0.1` on that port, so it works when run
on the server's own host or in its container. Any other address a remote configuration names is asked
as written. `--address` still takes only a numeric loopback address.

The bundled Kubernetes example sets `0.0.0.0:9464` and probes it: startup and liveness on
`GET /healthz`, readiness on `GET /readyz`. A readiness probe takes the pod out of its Service while
`/readyz` answers 503, which is while no upstream is usable or the server is shutting down.

### Status on errors

A failed `execute` reply, and the failure text of a direct tool, carries a compact `status` block
when the cause is the server or an upstream and not the script, so that a model can decide between
waiting and giving up without a second call. It is built from the record above, adds under 200 bytes
to a failure and spends no tool-description bytes. [Whether to try again](errors.md#whether-to-try-again) lists which
failures carry it and its fields. `resilience.status_on_errors` (default `true`;
`PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS`) turns it off.

### Health metrics

With the metrics listener on, `/metrics` also reports the health record. The labels are the
configured upstream and profile names, so the number of series follows the configuration and no
request can add one.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `pneumatube_upstream_state` | gauge | `upstream`, `state` | 1 for the state the upstream is in and 0 for each of the other three |
| `pneumatube_upstream_catalogue_age_seconds` | gauge | `upstream` | Seconds since the tool list was last read successfully; absent before the first read |
| `pneumatube_upstream_tools` | gauge | `upstream` | Tools the last good read returned |
| `pneumatube_script_slots_limit` | gauge | none | How many scripts may run at once, across every profile |
| `pneumatube_script_slots_in_use` | gauge | `profile` | Script slots in use |
| `pneumatube_script_slots_waiting` | gauge | `profile` | Scripts queued for a slot |
| `pneumatube_upstream_credential_refusals_total` | counter | `upstream` | Calls and listings the upstream refused for a credential that could not be renewed |
| `pneumatube_upstream_session_replacements_total` | counter | `upstream` | Sessions replaced after the connection broke |
| `pneumatube_upstream_read_retries_total` | counter | `upstream` | Reads sent again after their connection failed |
| `pneumatube_unknown_tool_refresh_total` | counter | `result` | Calls the upstream answered with "unknown tool", by what the server did: `refreshed`, `failed`, `joined` or `limited` (see [A tool the upstream no longer has](upstreams.md#a-tool-the-upstream-no-longer-has)) |

`pneumatube_script_busy_total`, described above, already counts scripts refused as busy. A tools
count that falls, a catalogue age that keeps growing or a state other than `ok` that lasts are the
signs to alert on; the dashboard below shows each.

[`deploy/grafana/pneumatube.json`](../deploy/grafana/pneumatube.json) is a Grafana dashboard for
these metrics. Import it in Grafana (Dashboards, New, Import) and pick the Prometheus data source
that scrapes `observability.metrics_listen`; the data source is a template variable, so the file
names none. It has three rows. **Health** has eight panels. Is it healthy: the state of each
upstream and the age of its catalogue. Is it saturated: slots in use against the limit, scripts
refused as busy and the time the slowest queued scripts waited. What is failing: failed calls by
kind, credential refusals, replaced sessions and repeated reads, and scripts that did not finish.
**Usage** compares saved recipes with ad hoc requests, including errors and replies with
failed calls. Check script latency and mean reply size alongside warnings, discovery misses
and frequently called functions. A table lists each saved script's runs, the runs that returned
a value and the share that did. **Value** shows what it
saves and what that costs: token savings, direct and compounded, model turns avoided and spent, the overhead
tokens, the net, the difference between full tool lists and an estimated net cost. Every panel carries a
one-paragraph description of what it measures and where it stops being reliable. A test keeps every
metric the dashboard queries in step with what the handler exposes.

### Usage metrics

These counters say how models use the tools. They are on whenever the metrics listener or the
trace endpoint is. Labels use fixed words or bounded sets of function and saved-script names.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `pneumatube_script_runs_total` | counter | `source`, `result` | Script requests by source (`script_tool` for named script tools and `saved`, `ad_hoc` or `unknown` for execute) and result (`ok`, `ok_with_call_error`, `ok_incomplete` or `error`). A script can return a value after a failed or interrupted call. |
| `pneumatube_script_errors_total` | counter | `kind` | Scripts that failed, by why. `kind` is one of `reference` (a name that is no function or variable), `type`, `syntax`, `arguments` (a call or request with the wrong arguments), `timeout`, `refused` (busy, shutting down, not allowed), `upstream` (the call failed upstream), `limit`, `canceled`, `server`, `unsupported`, `runtime` or `other`. The server reads the kind from the error's type and from the failing call, so a script's own error name never becomes a label. |
| `pneumatube_warnings_total` | counter | `kind` | Warnings added to execute replies by `no_return`, `placeholder` or `other`. `other` includes whole numbers outside JavaScript's safe range and null-result write warnings when the script contains `return`. |
| `pneumatube_search_total` | counter | `result` | Searches, `hit` when a function matched and `empty` when none did |
| `pneumatube_describe_total` | counter | `result` | Names given to describe, `found` when the name is a function and `unknown` when it is not |
| `pneumatube_calls_per_script` | histogram | none | Function calls made by each script that ran, in buckets of 0, 1, 2, 3, 5, 8, 13, 21, 34 and 50 |
| `pneumatube_reply_bytes` | histogram | `outcome` | Bytes of the script reply text, including any separate warning text, by `ok` or `error` |
| `pneumatube_script_code_bytes_total` | counter | `outcome` | Bytes of script the model wrote, by whether the script returned a value. A saved script counts none, because the model did not write it |
| `pneumatube_function_calls_total` | counter | `function`, `outcome` | Calls to each function of the catalogue, by outcome |
| `pneumatube_handle_peer_lookups_total` | counter | `result` | Searches of the other copies for a result handle this copy did not hold: `found`, `missing` (no copy held it: it expired or its copy restarted), or `failed` (the peers could not be listed or one did not answer). Zero with one copy. |
| `pneumatube_saved_script_runs_total` | counter | `script`, `result` | Execute requests that named a saved script and calls to named script tools, by script and by the `result` words of `pneumatube_script_runs_total`. Every script of a profile's library has a series from the start, zero included; a name no library holds counts as `script="other"`, so a mistyped or invented name cannot add a series. At most 64 names get a series. |

`pneumatube_function_calls_total` creates a series for the first `observability.function_label_limit`
distinct names it sees (default 200, at most 1000) and counts calls to later names under
`function="other"`. There are up to ten series per tracked name and ten more for `other`.
The names are kept until the process restarts. Setting
`observability.function_labels: false` (`PNEUMATUBE_OBSERVABILITY_FUNCTION_LABELS=false`) drops the
label, and calls are counted by outcome alone.

The dashboard computes saved share among classified `execute` attempts. Compare both counts with the
unknown count, which includes ambiguous input. These are request counts, including tests.
They cannot identify individual clients, count unique users or establish ordinary adoption.
A reply can lack evidence even when every upstream call succeeded. Inspect the recipe's
coverage and freshness fields before trusting it.

A reply counts as `ok_incomplete` when a runner exceeds its call summary limit
without reporting the outcomes of omitted calls and there is no known call error. A
known failure or interruption takes precedence. Local refusals and
local handle reads do not count as failed upstream calls. There is one exception: when the call
summary has no room for a call refused after a refresh and for another call, the refusal can
still count as a call error. The success rate includes
all three kinds of returned value. It includes failed attempts in its
denominator. Messages rejected before a script request is recognized are outside
this measurement.

The sixteen script run counters start at zero. Check for missing scrapes before interpreting a
quiet period. Prometheus estimates
changes between scrapes, so the figures can differ from dispatcher event counts, especially
across restarts. Ratios, mean sizes and percentiles require observations.

Whether a script that followed a warning corrected it is not measured. That needs two scripts tied
to one conversation, and the HTTP endpoint is stateless: it keeps no session between requests, so
it cannot tell one model's next script from another's.

### Measuring value

These figures estimate what code mode saves and what it costs. They count bytes
the server already measures, and turn them into tokens only at the end, with a ratio you can change.
None of them reads a result, an argument or a line of script text.

For each script that ran, per call:

| Figure | Definition |
|---|---|
| upstream bytes | The sizes of every upstream result the script received, added up. They stayed in the sandbox. A call that failed adds 0, and so does one that timed out or was interrupted because the script ended first, and a call the sandbox refused. |
| returned bytes | The size of the value the script returned to the model: `result_bytes` in the log. |
| withheld bytes | upstream bytes minus returned bytes, and 0 when the script returned more than it read. |
| calls | Calls in the runner's call summary, including interrupted calls. Exclude refused calls and local handle reads from that summary. Add omitted calls except those refused because a refresh withdrew their function. |
| rounds | The groups of calls the script made. A call that starts while another call is still unfinished joins that call's round, because a model using plain tool calling could have asked for the two together. A call that starts when every earlier call has finished opens the next round. A chain of n dependent calls is n rounds; eight calls started together are one round; eight started together followed by one that uses their results are two. |
| model turns avoided | rounds minus one for a script that returned a value; 0 for a failed script. Plain tool calling spends one model turn on each round of calls; a script spends one in all. This is a gross figure: the turns a failed script and a search or describe call cost are counted apart, in `pneumatube_model_turns_spent_total`, and the dashboard shows the net. |
| compounded bytes | The saving if each result would have been read again in every later round of a plain tool-calling conversation. For R rounds, the sum over calls of bytes x (R - round + 1), where round is the call's own round, minus the returned bytes, and not below 0. |

A worked example: a script makes three calls that return 100, 200 and 300 bytes and returns 50.
Upstream bytes are 600 and withheld bytes are 550. Plain tool calling would have read the first
result in three rounds (two more calls' rounds and the round that writes the answer), the second in
two and the third in one: 100 x 3 + 200 x 2 + 300 x 1 = 1000, so the compounded figure is 1000 - 50 =
950. Three chained calls are three rounds, so the script avoided 3 - 1 = 2 turns. Had the same three
calls been started together, they are one round and each result would be read once: 100 + 200 + 300
- 50 = 550, and no turn avoided. With two started together and a third that needed their results,
there are two rounds: (100 + 200) x 2 + 300 x 1 - 50 = 850, and one turn avoided.

A server reports measured rounds as `rounds` and `call_rounds`. When a log line lacks round counts,
the figures are worked out as if every call were its own
round, the longest chain the calls can make, so they favor the saving. The offline `pneumatube
savings` report marks such a run `rounds_assumed_serial` and counts it in `serial_assumed_runs`. A
call that finishes before the next one is read, as a very fast upstream can, can split a group that
the script started together into two rounds; that also errs toward the saving.

The counters carry an `outcome` label of `ok` for a script that returned a value and `error` for one
that did not, so the savings read from `ok` and the waste from `error`:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `pneumatube_upstream_value_bytes_total` | counter | `outcome` | Upstream bytes |
| `pneumatube_returned_bytes_total` | counter | `outcome` | Returned bytes |
| `pneumatube_withheld_bytes_total` | counter | `outcome` | Withheld bytes: the direct estimate |
| `pneumatube_compounded_withheld_bytes_total` | counter | `outcome` | Compounded bytes: the estimate with re-reads |
| `pneumatube_model_turns_avoided_total` | counter | none | Gross model turns avoided: rounds of calls minus one, for each script that returned a value |
| `pneumatube_model_turns_spent_total` | counter | `reason` | Model turns that returned no value to the model: `failed_script` (one per failed script, a refused one included) and `discovery` (one per search or describe call) |
| `pneumatube_discovery_bytes_total` | counter | `tool` | Bytes of search and describe replies: what finding the functions cost |
| `pneumatube_tool_list_bytes` | gauge | `profile`, `surface` | Size of the tool list available to the client. `surface="pneumatube"` measures the profile's tool list. `surface="upstream_direct"` measures the names, descriptions and input schemas of the profile's visible upstream tools as if offered directly. Both are measured when the catalogue is refreshed. |
| `pneumatube_value_bytes_per_token` | gauge | none | The ratio the estimates divide by, so a dashboard uses the figure you chose |
| `pneumatube_value_price_per_million_tokens` | gauge | `direction` | The input and output prices, when set |

**Overhead.** A saving that ignores its price is not fair, so the dashboard puts these beside it:
the script code the model wrote (`pneumatube_script_code_bytes_total`, output tokens, counting the
code of failed scripts too), the replies to scripts that failed (`pneumatube_reply_bytes_sum` with
`outcome="error"`), the search and describe replies, and the wrapper around a returned value (the
size of an `ok` reply minus the returned bytes: the calls list and the other fields). Net savings
are the saving minus all four, and net turns are the turns avoided minus the turns spent. The cost
panel takes the same four off, pricing the script code at the output price and the other three at
the input price.

Both net estimates subtract the overhead once. The net token estimates count input and output
tokens equally. The net cost estimate uses separate prices for each.

**Estimates.** Tokens are bytes divided by `observability.bytes_per_token` (default 4, the same
meaning as the `savings` command's `--bytes-per-token`; dense JSON takes more tokens per byte than
prose, so calibrate it against your endpoint's own token counts). The ratio is a gauge, not part of
each counter: a dashboard applies the ratio that is configured now to the whole range it shows, so
changing it re-prices history, and a range that spans a change is not exact. `input_price_per_million_tokens` and
`output_price_per_million_tokens` are optional and only add the cost panel: saved tokens are input
tokens the model did not read, and code tokens are output tokens it wrote, so each takes its own
price.

**Why two savings figures.** The direct estimate counts each upstream result once and subtracts
the script's result. The compounded estimate also counts each later round that would read an
upstream result again, through the round that writes the answer. Both assume the same calls and
ignore prompt caching, which makes repeated input much cheaper. The real difference can fall
outside both estimates.

**Truncated results.** Returned bytes are the size of what the model reads after any cut: a value
over `limits.max_result_bytes` counts at the cut size, and the runner does not report how large it
was before. The bytes past the cut then count as withheld, although the script's own filtering did
not keep them out; the cap did. The overstatement is at most the size of the cut part, and a run
with a cut result is marked `result_truncated` in its log line, so check that field when a script's
saving looks too good.

**What they do not capture.** They do not compare against a model that would have written a better
plain-calling chain, and they do not count the quality of the answer. `pneumatube bench` measures
that comparison from the endpoint's own token counts. A script that fetches the same list twice
counts it twice. A reply that is larger than its result (an error with a stub, or a warning) is
overhead and is counted as such. For clients that send the full list on each request, the
tool-list estimate gives the difference per request for each profile.

`pneumatube savings` estimates withheld bytes offline from the structured log. Its net token
estimate subtracts script code. The dashboard also subtracts discovery replies, failed replies
and reply wrappers. See [context payload savings](context-savings.md).

### Endpoints

The metrics listener, when `observability.metrics_listen` is set, also serves three endpoints that
read the health record. They need no credential, like `/metrics`, and answer only `GET`:

| Endpoint | Answers |
|---|---|
| `GET /healthz` | `200 {"alive":true}` while the process can answer at all. It looks at nothing else. |
| `GET /readyz` | `200 {"ready":true}` when at least one upstream is usable (`ok` or `degraded`) and the server is not draining. Otherwise `503 {"ready":false,"reason":"..."}`, where the reason is `no upstream is usable` or `the server is shutting down`. |
| `GET /status` | `200` with the whole record as JSON, ready or not. `/readyz` decides; `/status` reports. |

`/status` has `ready` and, when not ready, `reason`; `upstreams`, one object for each upstream, with
`name`, `state`, `since` (UTC, to the second), `for_seconds`, `last_success`, `catalogue`
(`tools`, `stale`, `age_seconds` since the last good refresh, and `last_refresh` with its `at`,
`result` and, for a failure, a fixed word in `failure`), and the counts `credential_refusals`,
`session_replacements` and `read_retries`; and `server`, with `draining`, `slots` (the pool's
`in_use`, `limit` and `waiting`) and `profiles`, each with its own `in_use`, `limit`, `waiting` and
`queue_limit`. A profile with no cap of its own has the pool's limit. There is no URL, header, error text or tool name in it: an
upstream is named as the configuration names it.

`pneumatube status --config <file>` fetches `/status` from the running server and prints it as a
table, or as JSON with `--json`. It exits 0 when the server is ready, 1 when it is not ready or
does not answer, and 2 when the command line or the configuration is wrong; a configuration with no
`observability.metrics_listen` gets that reason in so many words, because a server without a
listener has no status endpoint to ask. `--address <host:port>` names a numeric loopback listener
directly and needs no configuration, which helps where the secrets the configuration reads are not at
hand. `--timeout` (default 5s) bounds the wait.

## Logs

One line per script and one per function call a script made, to standard error through
`log/slog`:

```text
level=INFO msg=script profile=default request_id=b359d13fd4ff5a93 language=typescript code_sha256=38e1...5066 duration_ms=132.9 queued_ms=0 outcome=ok calls=2 result_bytes=44 result_truncated=false logs_truncated=false result_placeholders=0
level=INFO msg=call profile=default request_id=b359d13fd4ff5a93 function=list_items tool=list_items duration_ms=3.5 bytes=153 outcome=ok origin=demo/list_items#1 attempts=1
```

Every line about a script, a call or a catalogue carries the `profile` it belongs to (see [Profiles](profiles.md)).
`queued_ms` is how long the script waited for a slot, 0 when it did not wait; `duration_ms` includes
that wait, and `wall_time` does not. `attempts` on a `call` line counts the initial upstream attempt
and any [connection-failure retries](upstreams.md#repeating-a-read).

The `outcome` of a script is `ok`, `script_error` or one of `timeout`, `runner_died`,
`code_too_large`, `invalid_code`, `invalid_result`, `canceled`, `busy`, `shutting_down`. A call the
runner refused, such as a forged call to a hidden function, is logged as a warning with outcome
`refused`. `result_placeholders` counts [matches for placeholder text](audit.md#placeholder-text)
in successful results returned directly to the client. By default, these log lines omit
script code, call arguments and call results. `log.debug_payloads: true` logs up to 2 KiB of
each payload and adds a startup warning. Payloads can contain sensitive data, including
credentials repeated by an upstream.
