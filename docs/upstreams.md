# MCP upstreams

`upstream:` configures a single MCP server and keeps its existing function
names. It accepts a streamable HTTP `url` or a local stdio `command`.

`upstreams:` configures one to eight named MCP servers. Names begin with a
lowercase ASCII letter and can contain up to 32 lowercase letters and digits.
Pneumatube prefixes each function with its source name and two underscores.
For example, two servers can both provide `get_status` and be called as
`inventory__get_status` and `metrics__get_status`. Policy and hint globs
match those qualified names, such as `inventory__*`.
In a named-source configuration, `allow_writes` takes exact qualified
tool names such as `inventory__update_status`. A renamed alias cannot
authorize a write. `reads`, which declares an unannotated tool a read, follows the
same rule: it takes exact qualified names, and a function whose name was adjusted
from its tool name is never declared a read. The original single-upstream format
keeps its existing script policy syntax.

```yaml
upstreams:
  - name: inventory
    url: "https://inventory.example.test/mcp"
    headers:
      Authorization:
        env: INVENTORY_TOKEN
        prefix: "Bearer "
  - name: metrics
    command: ["/opt/mcp/bin/metrics-server", "--stdio"]
profiles:
  reporting:
    upstreams: [metrics]
```

Use exactly one of `upstream:` and `upstreams:`. The existing environment
overrides for the single upstream are available in single-upstream mode.
Per-source HTTP headers may read values from the configured environment or
file. A stdio command uses an absolute executable path and receives the
configured arguments directly, with an empty environment and no shell.
Configure a trusted executable. Stdio is an upstream transport and its child
uses the dispatcher's OS permissions. Keep credentials out of the argument list.
The shipped dispatcher image includes no stdio upstream server. Use a
Streamable HTTP endpoint, or run the dispatcher [without containers](serving.md#run-without-containers)
or in a custom image that contains the upstream executable and its runtime.

## Shared stdio process

A stdio upstream has a child process shared by callers. Canceling one call or reaching its deadline
ends that caller's wait. Other callers stay connected to the same child. Any work already accepted
by the upstream may still run. A broken stdio transport closes the child and the next operation
can reconnect.

Each named profile inherits all configured upstreams unless it specifies a
non-empty list under `upstreams:`. Its policy then filters those functions.
The default profile uses all configured upstreams. Standalone commands and
stdio serving with a named profile connect only to the selected upstreams.
HTTP serving opens all sources for its profile routes. A failed refresh
preserves the last complete catalogue. Use `watch_changes: false` for a
source to disable change notifications and rely on periodic refresh.

## Tokens that expire or rotate

A header whose value comes from a file (`file:`, or `env:` with its `_FILE` form)
is read when Pneumatube starts. A missing, empty or unreadable file stops
`check` and `serve` with exit status 2, and the message names the header and
the file but never the value.

When an upstream answers a request with HTTP 401, Pneumatube reads every
header's source again. If a value changed, it sends the refused request once
more with the new value and keeps the value for later requests. The session
stays open and nothing restarts, so a token that a renewal job rewrites in its
file needs no action from you. The upstream refused the request before running
it, so sending it again is safe. A value that did not change, or a file that
cannot be read, is not retried: the call fails. Only a value from a file can
change while the process runs; an environment variable cannot.

Replace the file in one step, by writing the new token to a temporary name in
the same directory and renaming it over the old file. A reader that opens the
file between truncating and writing it sees an empty file, and that one call
fails with the refusal below.

While the upstream refuses the credential:

- A script's call fails at once, without waiting for `call_timeout`, with
  `echo: the upstream refused the credential: HTTP 401; retrying will not help
  until the operator renews it`. A script can catch it like any call error.
  The upstream's own text about the refusal is dropped, so a token that the
  upstream repeats back never reaches a script or a log.
- `search` and `describe` keep answering from the catalogue read earlier, and
  the next refresh that fails keeps that catalogue and logs a warning.
- The log has one `upstream call failed` warning for each failed call, with
  `kind` set to `the upstream refused the credential`. When a new value is
  found it logs `the upstream refused the credential; using the value read
  again from its source` with the header names, and when the file cannot be
  read it logs a warning that names the file. No line holds a token value.
- The call after you fix the file succeeds on the same session.

The connection that watches for tool changes uses the same value, so it
recovers too.

## When an HTTP upstream restarts

A restart drops every connection and, for most servers, forgets every session.

- A call in flight when the connection drops fails within moments with
  `the upstream is unavailable`, long before `call_timeout`. A write is not sent
  again, because it may already have run. A read is: a function whose tool
  declares itself read-only, or that `policy.reads` declares a read, is sent again, once by default, after a pause that
  starts at 200ms. The call and its repeat share `call_timeout`, so a pause that
  would reach the deadline is not started and the call fails at once. The reply's
  `calls` row and the `call` log line say `attempts: 2` for a read that was
  repeated. Set `resilience.read_retries: 0` to turn off retries after a lost connection, or raise it
  (up to 5) and set `resilience.retry_backoff` for an upstream that takes longer
  to come back. See [Repeating a read](#repeating-a-read).
- A call that still fails as `unavailable` or `timeout` can carry `retry_after_ms`
  (`resilience.retry_after`, 5s by default, 0 omits it). If the script tried to write, check
  which changes already took effect before repeating any call. A script that catches the
  error can read the same wait. See [Whether to try again](errors.md#whether-to-try-again).
- A write made while the upstream is down fails the same way at once. A read
  waits and tries again, within the same deadline. The first call after the
  upstream returns opens a new session and succeeds.
- When the upstream answers a request for a session it no longer knows
  (HTTP 404, as the specification asks), Pneumatube opens a new session and
  sends the call, or the tool-list read, once more, and logs that it did. The
  upstream refused the request before running it. Another status for an
  unknown session is treated as the connection failing: that call fails, and the
  next one opens a new session.
- A tool the upstream removed or renamed stays in the catalogue until the next refresh. A call to it
  gets the upstream's "unknown tool" rejection, and Pneumatube then reads the tool list at once,
  once at most in `resilience.unknown_tool_refresh_interval` (30s by default, 0 turns it off), and
  says in the call's error that it did. See [A tool the upstream no longer has](#a-tool-the-upstream-no-longer-has).
- A call that is sent at the moment the upstream closes its connections can fail
  with `the upstream is unavailable` even though the upstream is back a moment
  later. Only that call fails.
- The watch for tool changes reconnects with a pause that starts at one second and
  doubles to one minute, and refreshes the catalogue once after it reconnects,
  because a change made while it was down is lost.

## A tool the upstream no longer has

An upstream that removes or renames a tool leaves a stale name in the catalogue until the next
refresh. A script that calls it gets the upstream's rejection, and a second script would get the same
one. So when the upstream answers a call with "unknown tool", the server reads its tool list at once,
and the call's error, which still fails with `retry: no`, begins with "the catalogue was refreshed
because the upstream did not know this tool; call search or describe for the functions it has now".

- **Which answers.** A rejection (JSON-RPC invalid params or method not found) whose message says
  `unknown tool`, `tool not found` or `no such tool`. A server that words it another way, or that
  reports it as a tool's own error, is not recognized and fails as before.
- **One refresh for a burst.** Calls that meet an unknown tool while a refresh is already running wait
  for it and share it, so eight scripts cost one listing.
- **Rate limit.** `resilience.unknown_tool_refresh_interval` is the least time between two such
  refreshes: 30s by default, at most 1h, and 0 turns them off (as does
  `PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL=0`). A call inside the interval fails with the
  plain rejection and does not claim a refresh. A failed refresh counts as an attempt, and the call's
  error stays plain; the last good catalogue stays in use. The scheduled and tools-changed refreshes
  are not limited by it.
- **What it counts.** `pneumatube_unknown_tool_refresh_total{result}` has `refreshed`, `failed`,
  `joined` (waited for a refresh already running) and `limited` (held back by the interval).
- **Direct tools.** A direct call's failure text says "the upstream no longer has this tool and the
  catalogue was refreshed; list the tools again; retry: no", and the client's tool list changes as
  the refresh publishes.

## Repeating a read

An upstream that restarts drops the connection of every call in flight. A call that only reads
loses nothing when it is sent again, so Pneumatube sends it once more instead of failing the script
for a restart that takes a moment.

- **Which calls.** Only a function of the `read` class: its tool declares itself read-only, or
  `policy.reads` declares it a read (see [Declaring a read](configuration.md#declaring-a-read)). It is the class
  a direct tool offers without a write allowance. Writes may take effect before a connection drops,
  so only reads retry after a lost connection. Pneumatube can resend a refused request, including
  a write, after [credential renewal](#tokens-that-expire-or-rotate) or replacement of a missing session.
- **Which failures.** Only `unavailable`: the upstream could not be reached or the connection broke.
  This retry rule applies to connection failures. A timeout, a rejection, an oversized response, a
  refused credential and a tool's own error do not trigger it.
- **How often and how long.** `resilience.read_retries` repeats (default 1, at most 5; 0 turns
  repeats off). The pause before the first repeat is
  `resilience.retry_backoff` (default 200ms, at most 30s) and doubles for each later one, with up to
  a quarter more at random so that calls that failed together do not repeat together. Both settings
  have environment forms, `PNEUMATUBE_RESILIENCE_READ_RETRIES` and
  `PNEUMATUBE_RESILIENCE_RETRY_BACKOFF`. They apply to every profile; the upstream connection is
  shared, so a profile has no setting of its own.
- **One deadline.** The call and its repeats share `limits.call_timeout`, and the script's own
  deadline still applies. A pause that would reach the deadline is not started: the call returns its
  `unavailable` failure at once. A script that is canceled stops waiting at once.
- **What the script sees.** A repeat that works looks like a slow call: the script gets the value,
  and the `calls` row and the `call` log line say `attempts: 2`. A read that fails every time gives
  an `unavailable` error (`retry: later`), with `attempts` on its row if it retried.
  `attempts` counts the initial attempt and connection-failure retries. Resends after credential
  renewal or session replacement do not count.

The rule sits in the upstream client, which repeats only a call whose context carries
`upstream.WithRepeatable`. The dispatcher sets that mark only for read-class functions.
The client does not retry an unmarked call after a connection failure.
