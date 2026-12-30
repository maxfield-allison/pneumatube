# Threat model

## What this means for you

Pneumatube runs programs that a model wrote. The program can call the tools you expose, with the
credentials you gave Pneumatube. Three things follow.

1. **Expose less.** Give Pneumatube the narrowest upstream credential that does the job. That
   credential is the outer limit of the damage a bad script can do through tools.
2. **Do not treat the default local runner as a wall.** It restricts the script, not the process
   the script runs in. If the engine has an escape flaw, the attacker has your user account. For
   scripts you do not trust, run the runners in separate containers.
3. **Keep the runner port private and configure a shared secret.** Both ends
   authenticate the connection's start. The stream remains plaintext.

## Who is trusted

| Party | Trust |
|---|---|
| Operator, configuration file, saved scripts, hint files | trusted |
| The dispatcher (`serve`): holds credentials and applies policy | trusted |
| Upstream tool servers | trusted to act within their credential, and to describe their tools truthfully |
| Client (the program hosting the model) holding a token | trusted with everything its profile shows |
| Model-written script | hostile |
| Text that tools return | hostile |
| Runner service | partly: the dispatcher limits which calls it can make, but it sees code and results |

A **profile** is a named view with its own policy, endpoint and optionally its own token.

```mermaid
flowchart LR
    C[Client and model] -->|bearer token| D[Dispatcher: credentials and policy]
    D -->|shared-secret authentication| R[Runner: executes the script]
    R -->|function call requests| D
    D -->|upstream credential| U[Upstream tools]
    U -->|hostile text| D
```

## A hostile script

### What it can reach on every runner

- Each function the profile shows, with any arguments, up to the limits below. Running a script is
  not a review step.
- Only those functions. A name outside the list is refused.
- The values those functions return, and it can pass them to other exposed functions.
- Its own reply to the model: result, logs and error message.

### Per runner

| | Deno (TypeScript, JavaScript) | Monty (Python) | CPython (experimental) |
|---|---|---|---|
| What restricts the script | a worker thread with no permissions | the Monty interpreter library | a fresh gVisor (`runsc`) container per script |
| Environment, files, network, subprocesses | denied by Deno | denied by Monty | no network, read-only root, small scratch directory |
| Separate process per script | yes | yes | yes, a container |
| Memory bound set here | V8 heap flag, best effort | Monty's `max_memory` | container memory and swap limit |

The CPython guest program is not a security boundary; the container is. The container also drops
all capabilities, runs as an unprivileged user, and limits processes and processors.
The runner that starts these containers uses the Docker socket. Control of that socket is in
practice control of the host, so a flaw in that runner service is serious. It must listen on a
numeric loopback address. Set a runner secret to require authentication from local processes.

### Limits

| Limit | Default |
|---|---|
| Script running time | 10 s |
| One upstream call | 5 s |
| Calls per script; calls in flight at once | 50; 8 |
| Script size; result; logs | 64 KiB; 32 KiB; 16 KiB |
| Heap; arguments of one call; one call result | 256 MiB; 1 MiB; 4 MiB |
| Scripts running at once; waiting; longest wait | 4; 16; 2 s |

A frame from a local runner counts only if it carries a random per-script value that the script
is not given. A script therefore cannot forge a call or result by printing text.

### What the default local runner does not stop

The default is `local`: the runner is a child process of the dispatcher.

- **An engine escape.** This repository adds no user change, namespace or system-call filter to
  the local process. Code that breaks out of Deno or Monty runs as your user, with your files,
  your network and whatever credentials those can reach.
- **Processor and total memory use.** There is no processor limit, and the Deno heap flag does not
  cover all memory.
- **A process that leaves the group.** Cleanup kills the runner's process group. A process that
  moved out of it would survive.
- **A planted Deno or Python.** Discovery checks `PNEUMATUBE_DENO` or
  `PNEUMATUBE_PYTHON`, then looks beside the Pneumatube executable, then
  searches `PATH`. Keep the executable and its search paths under your control.
- **A different engine version.** A Deno version other than the pinned one logs a warning and runs.

The local runner does give its child a reduced environment, not the dispatcher's.

## A hostile tool result

A tool result is data. The dispatcher does not run it, and a result cannot call a tool by itself.
It can still do harm in these ways.

- **Steering the script.** A script that feeds a returned value into a later call lets that value
  choose the target, within the exposed functions.
- **Steering the model.** Text that a script returns or logs, error messages, and upstream tool
  names, descriptions and schemas all reach the model. Nothing here detects prompt injection
  (text written to make a model follow it). Descriptions are cut to a length, not cleaned of
  instructions.
- **Flooding.** A response over the size limit fails the call.
- **Echoing a secret.** Configured header values are removed from connection and transport error
  text. Upstream results, tool errors and rejection messages can repeat those values in the
  script, its reply or debug logs.

## A hostile client

| The client has | It can |
|---|---|
| No token, endpoint requires one | get `401` |
| A profile's token | search, describe and run anything that profile shows; use `status` and direct tools if on; read stored results through scripts unless `policy.deny` matches `pneumatube_read_handle`, and through the peer endpoint when configured; occupy script slots |
| Access to a loopback endpoint with no token | the same, as any local user or process |
| The stdio pipe | the same; no token applies |

- The MCP listener refuses to start beyond loopback if any profile endpoint lacks a token.
- Each profile's endpoint accepts its own effective token, compared in constant time.
- **A profile with no token of its own uses `server.token`.** Holders of that one token can then
  use every such profile, including the default one, which may show more. Give profiles separate
  tokens when they are meant to separate clients.
- Result handles are tied to the profile and the token. Clients sharing a token share them.
  The store holds 128 entries, 16 MiB in total, 1 MiB each, for 15 minutes, so one client can
  fill it for others.
- A client that disconnects has its script cancelled.

The MCP listener serves plain HTTP and has no request rate limit, including for failed token
checks. Put a TLS proxy in front before crossing a network you do not control.

## Upstream credentials

- The dispatcher makes every upstream call with its own configured credential. All clients and
  profiles share it. A profile narrows which tools are visible, not what the credential can do.
- Header values are read from an environment variable or a file.
- Redirects are refused, so headers are not forwarded to another address.
- `http://` upstream addresses are accepted, which sends credentials unencrypted.
- A stdio upstream starts with an empty environment but runs as the dispatcher's user, with that
  user's files.

## What the read-only policy depends on

By default a function is shown only if it is a read. `deny` wins over every other rule.

A function counts as a read when its upstream annotates it read-only and not destructive.
That annotation is the upstream's own claim, and Pneumatube cannot verify it. **A tool that says it
only reads and in fact writes is treated as a read.** Give Pneumatube read-only
credentials for your tool servers. You can declare reads with `policy.reads` and allow writes
with `allow_writes`. Both depend on you being right.

A read may be sent again after a lost connection, so a mislabelled write can run twice.

With one `upstream`, `allow_writes` entries are patterns; with `upstreams`, exact names.

## The runner port

Keep the runner reachable only from the dispatcher. With a shared secret,
mutual HMAC authentication proves that both ends hold it before the
dispatcher sends code, execution limits or function names. The stream has no
encryption or per-frame integrity protection. A party on the network path
could read or modify the stream. Without a shared secret, anyone who can
connect can run scripts and occupy the service's execution slots. Listening beyond loopback
requires a shared secret of at least 32 bytes. The service warns at startup if you bypass this check with `--allow-unauthenticated`
or `PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true`.

The runner service applies its own ceilings to wall time, call timeout, heap,
source, result and log size, total calls, parallel calls and frame size. A
request over a ceiling is refused. Defaults include 15 minutes of script wall time,
five minutes per tool call, 10,000 calls and 1 MiB of source. Set ceilings to match your deployment's budget.
The service runs at most four scripts at once by default. A separate cap allows 128 open
connections by default, including peers that have yet to authenticate.

The dispatcher independently checks the allowed functions, argument size,
total calls and parallel calls. A runner that holds the secret still sees the
code, tool results and allowed function names. It can return false results
and call any function the script was allowed.

## Per deployment

| | Local process | Compose example | Kubernetes example |
|---|---|---|---|
| Script separated from credentials by | the engine only | a separate container | a separate pod |
| Runner outbound network | the host's | none (internal network) | none, if the cluster enforces NetworkPolicy |
| Who can reach the runner port | not used | anything on the runner network | the dispatcher, if enforced |
| Container hardening | none | read-only root, unprivileged user, no capabilities, memory and process limits | unprivileged user, read-only root, no capabilities, default seccomp filter |
| Kernel isolation (gVisor) | none | off; commented out | off; commented out |

**Compose.** The two runners and the dispatcher share an internal network and
use a common runner secret. An escaped runner can reach the other runner and
can obtain their common secret. The MCP endpoint requires its own bearer token.
Scripts running at the same time in one runner container share that container
and its user. Compose publishes the MCP port on host loopback.

**Kubernetes.** Use a network plugin that enforces NetworkPolicy. The example
limits access to the unauthenticated metrics, health and status listener on
9464 to pods in namespaces labelled `pneumatube.io/monitoring: "true"`. The
pod's node can still reach it for kubelet probes. Some network plugins treat
host-network pods as node traffic. Use the plugin's host policy to constrain
that traffic where needed. The upstream egress rule and image names are
placeholders. [Kubernetes NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/#networkpolicy-and-hostnetwork-pods)

## Data that is written down

- With `log.debug_payloads` on, the dispatcher logs script source and the arguments and results
  of upstream calls, subject to log size caps. These payloads can contain sensitive data,
  including credentials repeated by an upstream.
- Server sampling saves source and call data in `samples.dir`. It covers successful ad hoc
  scripts in profiles that expose only reads. See [Audit sampling](audit.md#auditing-real-use)
  for the configuration requirements. `run --record` saves the source digest and call data.
  Keep the script separately for replay.
- The metrics listener asks for no credential. It must be on loopback unless
  `metrics_allow_remote` is set.
- With `server.handle_peers`, a copy sends the bearer token over plain HTTP to every address that
  name resolves to. Use it on a private, trusted network.

### Trace export

OTLP trace export is optional. It carries the service name (`pneumatube`),
instrumentation scope, script and call span names and kinds, trace IDs, span
IDs and parent span IDs, trace flags, timing, and status codes and messages.
Span attributes are `pneumatube.profile`, `pneumatube.language`,
`pneumatube.operation` and `pneumatube.outcome`. The status message on error
is the normalized outcome. Script source, function names, arguments, returned
values and credentials are excluded. With a plain HTTP endpoint beyond
loopback, startup logs a warning because an observer of the connection can
read these fields. Use a trusted path or HTTPS when they need confidentiality.

## Runtime and deployment checks

| Property | What the checks cover |
|---|---|
| Deno denies environment, file, network and subprocess access to the worker | Deno enforces these restrictions. The runner tests cover these operations and remote imports. |
| Monty denies environment, file, network and subprocess access and restricts reflection | Monty enforces these restrictions. The Python runner tests exercise them. |
| CPython escape containment | Depends on gVisor. Pneumatube does not verify the gVisor boundary. |
| DNS rebinding protection on loopback | The MCP Go SDK rejects non-loopback Host headers on a loopback listener. Pneumatube leaves this check enabled and applies the same rule to a loopback metrics listener. Browser behavior is unverified here. |
| Container execution, shell absence and runner egress | The Dockerfiles use shell-free runtime images. The opt-in [container tests](containers.md#container-tests) check script execution and runner egress for images built by the tests. Verify those properties on the exact images you deploy. |
| Kubernetes pod and network settings | The [Kubernetes example](containers.md#kubernetes) ran both script languages on single-node k3s. The reported network checks covered cross-namespace ingress to both runners and their internet egress, with and without policy. Other deployments depend on their own network plugin and settings. |

## Reporting a security problem

See [SECURITY.md](../SECURITY.md).
