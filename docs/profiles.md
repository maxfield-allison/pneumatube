# Profiles

One Pneumatube process can show its upstreams in several ways, each tuned for one kind of
client. A small local model gets a handful of functions, Python and one-line stubs; a strong model
gets everything. Each view is a **profile**: a name, and the settings that differ from the rest.
All profiles share the upstream sessions, one cached tool list per upstream and one pool of script
slots, so a second profile costs almost nothing to run.

Each named profile can set these fields.

| Setting | What it changes |
|---|---|
| `policy` | Which functions the profile shows and a script may call (`allow`, `deny`, `allow_writes`, `reads`) |
| `default_language` | The language a call gets when it names none, and the one the tool texts name |
| `stubs` | `full` or `compact`, for `describe` |
| `search_routes`, `next_step_hints` | Enable [search routes and follow-up lookups](configuration.md#search-routes-and-follow-up-lookups) for this profile |
| `hints_file` | The hints this profile's stubs use |
| `upstreams` | Select named [upstreams](upstreams.md). Omit it to use all configured sources |
| `direct_tools`, `hide_core_tools` | Select [direct tools](direct-tools.md) or hide the three core MCP tools |
| `script_library_file`, `script_tools` | Select a [reviewed script library](script-library.md) and which saved scripts to expose as MCP tools |
| `result_handles` | Enable [result handles](result-handles.md) for this profile |
| `limits` | `wall_time`, `call_timeout`, `max_calls`, `max_parallel_calls`, `max_code_bytes`, `max_result_bytes`, `max_log_bytes`, `max_concurrent_scripts`, `queue_wait` and `max_queued_scripts` |
| `token` | The bearer token of this profile's endpoint, from `env` or `file` like `server.token` |

Named profiles inherit shared defaults. They opt in independently to direct tools, saved script
libraries, saved script tools, core tool hiding, and result handles.

The top-level settings define the **default profile**, served at `/mcp`.
The name `default` is reserved. Profile names use 1 to 32 lowercase letters, digits or hyphens.

> **A profile's `policy` replaces the top-level policy whole. The lists are not merged.** If the
> top level says `deny: [get_secret*]` and a profile says only `allow: [list_*]`, the profile has
> no deny list. The profile must carry any deny rule it still needs. A
> profile that must also hide `get_secret*` writes that `deny` again. This keeps "what can this
> profile reach" readable in one place: read the profile's own `policy`, and nothing else.
> `policy: {}` gives a profile the read-only default with no lists.

### A worked example

[`examples/profiles/pneumatube.yaml`](../examples/profiles/pneumatube.yaml) runs against the bundled
fake upstream (`make fake`). Set `PNEUMATUBE_SERVER_TOKEN` and `PNEUMATUBE_SMALL_TOKEN`
to distinct token values, and [make both script engines available](scripts.md#local-engines).
The relevant settings follow.

```yaml
default_language: typescript
hints_file: ../../deploy/hints.example.yaml
server:
  token:
    env: PNEUMATUBE_SERVER_TOKEN
policy:
  allow_writes: [create_item]

profiles:
  small:
    default_language: python
    stubs: compact
    policy:
      allow: [list_items, get_user, echo]
    limits:
      wall_time: 5s
      max_calls: 10
      max_concurrent_scripts: 1
    token:
      env: PNEUMATUBE_SMALL_TOKEN
```

The default profile is the top level: TypeScript, full stubs, every function that is read-only
plus `create_item`, and the hints file, guarded by `PNEUMATUBE_SERVER_TOKEN`. The `small` profile
writes Python, describes functions in one line each, shows only three functions, gives a script 5
seconds and 10 calls, and is guarded by its own token. It inherits the hints file, so its compact
lines still carry what each function returns. The model for `small` connects to
`http://127.0.0.1:8787/profiles/small/mcp` with `PNEUMATUBE_SMALL_TOKEN`; the strong model keeps
`http://127.0.0.1:8787/mcp`.

```bash
pneumatube check   --config examples/profiles/pneumatube.yaml
pneumatube inspect --config examples/profiles/pneumatube.yaml --profile small --describe get_user
pneumatube run     --config examples/profiles/pneumatube.yaml --profile small script.py
```

`check` lists each profile with how many functions it shows and hides, its default language and
stub format, and its hint warnings. `check` fails if the default language cannot run and names
the profile. An uninstalled local default engine stops `serve` with exit status 3. By default,
`serve` offers the languages of an unreachable remote runner and returns `unavailable` on calls
until it answers.

### Endpoints and tokens

- The default profile is served at `/mcp`. A named profile is served at `/profiles/<name>/mcp`.
- **Each endpoint checks its configured or inherited token.** Profiles that inherit
  `server.token` share the default endpoint's credential. Set distinct tokens to separate
  access. A loopback endpoint with no token accepts unauthenticated requests. A missing or
  wrong token on a protected endpoint returns `401` with no body and logs the refusal.
  Tokens are compared in constant time.
- A path under `/profiles/` that names no profile is also answered with `401` whenever any
  endpoint has a token, so the answers do not tell which profile names exist. When no endpoint has
  a token (loopback only), it is a `404`.
- **An MCP listener beyond loopback needs a token on every endpoint.** If any endpoint lacks a
  token, `serve` exits with status 2 and names it. Set `server.token` for the default endpoint.
  Named profiles can inherit it or set their own token.
- With `--stdio`, `--profile <name>` serves that one profile (the default profile when omitted).
  Over HTTP every profile is served.

### What is shared and what is not

- **Shared:** the upstream connections, with per-source headers, `connect_timeout` and
  `max_response_bytes`; the tool list and its refresh; the runners; the process-wide pool of script
  slots; shutdown. When the tool list changes, every profile's catalogue is rebuilt together.
  `connect_timeout` and `max_response_bytes` cannot be set in a profile, because they belong to
  those connections, and the file is refused with the profile and key named.
- **Per profile:** the visible functions, the tool texts a model reads, the default language, the
  stub format, the hints, the per-script limits and the token.
- **Ceilings.** A profile's `call_timeout` cannot exceed the top-level one, because the shared
  connection ends a call at that time whatever a script is allowed. A profile's
  `max_concurrent_scripts` cannot exceed the top-level one either: it is a *lower cap inside the
  one pool*, so a small model's profile cannot take every slot from the others. A script that
  would pass the cap waits in the queue like any other and is answered `busy` when the wait ends,
  and the reply says the profile's limit was reached. Other limits may be raised or lowered
  freely, `queue_wait` and `max_queued_scripts` included: each profile has its own queue, so a
  profile can wait longer than the others, or (with `queue_wait: 0`) not at all.
- **Environment overrides.** The `PNEUMATUBE_*` variables override the top-level settings, including
  shared defaults. A profile's own settings come from the file.
- An unknown key under a profile stops startup, and the message names the profile and the key
  (`profiles.small: unknown key "defalt_language"`).

`inspect`, `run --config`, `check` and `bench` take `--profile <name>` as well. An unknown name is
a usage error (exit status 2) that lists the profiles there are. `bench --profile` measures what a
model on that profile would see: its policy, its hints and its stub format.
