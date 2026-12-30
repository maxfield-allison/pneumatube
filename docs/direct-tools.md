# Direct tools

`serve` exposes `search`, `describe`, and `execute` by default. A profile may opt
into at most 32 exact normalized function names with `direct_tools`. Each selected
function appears as `direct_<function>` with its current upstream input and output
schemas. Names must be unique, match the script function identifier rules, and fit
within 121 bytes. Globs are rejected during configuration loading.

```yaml
direct_tools: [list_items]
profiles:
  writer:
    direct_tools: [create_item]
    policy:
      allow_writes: [create_item]
  scripts-only: {}
```

The top-level list applies only to the default profile. Named profiles opt in
independently. `--profile` selects that profile's list when serving one profile
over stdio.

A tool-only profile can set `hide_core_tools: true` to omit `search`,
`describe` and `execute`. It can also expose reviewed scripts by name with
[`script_tools`](script-library.md).

The current profile policy must make a function visible before it can be exposed
or called. Deny rules take precedence. Direct write tools also require an exact
`policy.allow_writes` entry and an unchanged canonical dispatch name: the original
tool key must equal the normalized function name. In a singular `upstream`
configuration, a glob in `allow_writes` can authorize script calls only. A write
whose upstream name needs normalization is never exposed directly. These checks
prevent a normalization collision or renamed tool from inheriting write authority.
A function that `policy.reads` declares a read is exposed as a read, and its direct tool
carries `readOnlyHint: true`, which is the operator's declaration and not the upstream's.
In a single-upstream configuration a `reads` pattern, a glob included, is enough for that:
listing the function in `direct_tools` then exposes it with no `allow_writes` entry.

Catalogue refresh publication is serialized across profiles. Tool definitions are
removed and replaced after publishing each profile's immutable view. Clients must
refresh their tool lists after changes. An SDK handler retained across refresh
checks one current view before dispatch: changed routing, class, input schema,
output schema, or visibility makes the old handler unavailable. Calls already
dispatched use their captured view. A catalogue refresh does not replay calls. Direct calls use
the same [upstream retry rules](upstreams.md#repeating-a-read) as calls made by scripts.

Direct calls share the profile and global concurrency slots, shutdown cancellation,
and upstream caller with script calls. Arguments must be a JSON object of at most
1 MiB and are forwarded without re-encoding. The deadline is the smaller of the
profile call and wall limits. Results must fit the smaller of the profile result
limit and 4 MiB; oversize or malformed values return a fixed error. An unavailable
or failed call receives a fixed message without upstream error text. Each failure message
ends in `; retry: now`, `; retry: later` or `; retry: no`, the same answer an `execute` error
gives in its `retry` field (see [Whether to try again](errors.md#whether-to-try-again)).
A failure whose cause lies outside the call (a busy slot, a shutdown, an upstream that was
unavailable, timed out or refused the credential) puts the same compact `status` object an `execute`
error carries before that word, as `; status: {...}; retry: later`. Setting
`resilience.status_on_errors` to false leaves it out. A direct failure names no wait: `retry_after_ms`
and its hint belong to `execute` errors and to the errors a script catches.

The existing upstream adapter supplies the value shape. Plain strings become MCP
text content; other valid JSON values become structured content with a matching
JSON text representation. This does not recover original image, audio, or other
MCP content discarded by that adapter. Upstream schemas are advertised unchanged;
the upstream remains responsible for schema-specific argument validation.

Direct calls do not create execute-script records. Context-savings reports based
on execute logs therefore do not count their payloads. Direct logs include the
function and failure timing. When enabled, observability records a call metric
and span with the `other` language label.

Verify with `go test -race ./internal/config ./internal/server ./cmd/pneumatube`.
The CLI test uses an isolated synthetic MCP upstream and exercises read calls,
acknowledged writes, refusal of glob-only writes, deny precedence, independent
profile lists, and one attempted dispatch after an ambiguous upstream failure.
