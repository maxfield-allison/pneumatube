# Containers and Kubernetes

Run each engine in a separate container to add isolation beyond the script engine.
In the Compose example, the dispatcher holds credentials and talks to the runners on an
internal network. A script that escapes its engine can reach other services on that network.
See the [threat model](threat-model.md).

```mermaid
flowchart LR
  M[Model client] -->|127.0.0.1 port, bearer token| D[Dispatcher container]
  D -->|edge-net, the only route out| U[Tool servers]
  D -->|runner-net, internal: true| R[Runner container: Deno, no route out]
  D -->|runner-net, internal: true| P[Python runner container: Monty, no route out]
```

The main [Dockerfile](../Dockerfile) builds four images. All use base images pinned by digest,
run as a non-root user, and contain no shell. Install Docker and GNU Make to use
`make docker`. That target also builds the
experimental [CPython guest](cpython.md) using its separate Dockerfile.

```bash
make docker                          # build the service, fixture and CPython guest images, tagged :dev
make docker IMAGE_TAG=1.2.3          # or choose the tag
docker build --target runner-python . # one image on its own
```

- **runner** holds the `pneumatube` binary and the pinned Deno 2.9.8, checked against its SHA-256
  while the image is built. It runs `pneumatube runner --listen :7600 --engines deno`, writes only
  to `/tmp`, and reports its health with `pneumatube runner --probe 127.0.0.1:7600`.
- **runner-python** holds the `pneumatube` binary, the distroless Python 3.13 and the pinned
  `pydantic-monty`, which pip installs from `requirements-monty.txt` with `--require-hashes` and
  wheels only. It runs `pneumatube runner --listen :7600 --engines python`, writes only to `/tmp`
  and reports its health the same way.
- **dispatcher** holds the `pneumatube` binary alone and runs `pneumatube serve`.
- **fake-upstream** holds the bundled fake MCP server (`cmd/fakemcp`) with invented data, for the
  demo profile. It is not part of the product.

The shipped images run no stdio MCP server. Use a Streamable HTTP upstream.
For a stdio upstream such as one launched by `npx` or `uvx`, run the dispatcher
[without containers](serving.md#run-without-containers) or build a dispatcher image
that includes the server and its runtime. To connect a client over stdio, use
[`pneumatube serve --stdio`](serving.md#connect-an-mcp-client) on the host.

A runner serves the engines named by `--engines` (`deno`, `python`, or both separated by a comma)
and refuses a request in any other language with an error that names what it serves, so the
dispatcher sends each language to the runner that has its engine. Without the flag a local
`pneumatube runner` serves every engine it can find.

## Use the release images

Each release includes the demo images for amd64 and arm64. Save these three verification
files together in your download directory.

- `SHA256SUMS` and `SHA256SUMS.sigstore.json` from the release attachments.
- `release.pub` from the source repository. Select the matching release tag (for example,
  `v1.0.1`) and save the raw `docs/release.pub` as `release.pub`.

From the same release attachments, download the `.oci.tar` files for `dispatcher`, `runner`,
`runner-python` and `fake-upstream` for your architecture into that directory. The
`runner-cpython` archive is for the separate [CPython guest](cpython.md).
Read [Verify downloaded artifacts](release.md#verify-downloaded-artifacts) for any
signing-key warning before you verify. In the download directory, paste its
`verify_release_files` function.

Set `version` to the release version without the leading `v` and `arch` to `amd64` or `arm64`.
This command verifies all four archives before it loads and tags the images.

```sh
version=1.0.1
arch=amd64
verify_release_files "pneumatube-dispatcher-linux-$arch.oci.tar" \
  "pneumatube-runner-linux-$arch.oci.tar" \
  "pneumatube-runner-python-linux-$arch.oci.tar" \
  "pneumatube-fake-upstream-linux-$arch.oci.tar" && (
  set -e
  for name in dispatcher runner runner-python fake-upstream; do
    loaded=$(docker load -q -i "pneumatube-$name-linux-$arch.oci.tar")
    docker tag "${loaded##* }" "pneumatube-$name:$version"
  done
)
```

Download and extract the **Source code** archive from the same release page for the
Compose files and demo client. Change to the extracted directory.

Copy the second command from the [quick start](../README.md#quick-start). Keep the
`.env` setup through `fi)` and the `&&` that follows it. Replace the following `docker compose`
line with the command below. Use the version you used to tag the images in place of `1.0.1`.

```bash
PNEUMATUBE_TAG=1.0.1 docker compose -f deploy/compose/docker-compose.yml \
  --profile demo up --no-build --detach --wait
```

Run the third quick start command, beginning with `(set -a;`, from the extracted source
directory. It requires Bash and Go 1.26 or newer. The reply includes `"result":2`.

For Kubernetes, tag the dispatcher and both runner images for your registry, push them
there and set their names and digests in
[kustomization.yaml](../deploy/kubernetes/kustomization.yaml). The project publishes no
registry images.

## Docker Compose

The [quick start](../README.md#quick-start) runs [the Compose example](../deploy/compose/docker-compose.yml).
It needs Compose 2.24.1 or newer and Docker Engine 25.0 or newer for the dispatcher's startup health check.
Use Docker Engine 28.0 or newer to keep ports published to localhost from being reachable
by other machines on the same network segment.

- the **dispatcher** serves `pneumatube serve` over HTTP, published on a loopback port only, with
  its bearer token read from `PNEUMATUBE_SERVER_TOKEN`, the runner secret it shares with the runners
  from `PNEUMATUBE_RUNNER_SECRET`, and its
  configuration from [`deploy/compose/pneumatube.yaml`](../deploy/compose/pneumatube.yaml);
- both runners sit on an `internal: true` network, with a read-only root filesystem, all
  capabilities dropped, `no-new-privileges`, memory and process limits and a tmpfs for their
  temporary directory, and a commented `runtime: runsc` line for gVisor;
- the **fake upstream** runs only under the `demo` profile, on a second internal network;
- only the dispatcher joins the network that has a route out. There are no real secrets in the
  files: every value is a placeholder or a variable.

To read the token from a file, remove the required `PNEUMATUBE_SERVER_TOKEN` environment entry
from the dispatcher and mount a Compose secret. In `pneumatube.yaml`, replace the `env` entry
under `server.token` with `file: /run/secrets/pneumatube_token`.

The first build downloads the pinned Deno and the other image dependencies. Use
`PNEUMATUBE_PORT` to change the host port (default 18787) and `PNEUMATUBE_TAG` to change the
image tag (default `dev`). The quick start uses TypeScript. To use the
Python runner, pass `"language":"python"` and a Python body:

```bash
(set -a; . ./deploy/compose/.env && go run ./cmd/mcpcall -url http://127.0.0.1:18787/mcp -token-env PNEUMATUBE_SERVER_TOKEN \
  execute '{"language":"python","code":"r = await list_items(status=\"open\")\nreturn len(r[\"items\"])"}')
```

The reply has the same `"result":2`.

### Stop or restart the demo

Run Compose from the repository root. It reads the token and runner secret from
`deploy/compose/.env` in each new terminal. Keep that file private. Values already exported
in your shell take precedence over the file.

```bash
docker compose -f deploy/compose/docker-compose.yml --profile demo down
```

Compose removes the demo containers and networks.

If you loaded [release images](#use-the-release-images), set `PNEUMATUBE_TAG` to the
version you loaded, without the leading `v`. Use the version each time you start the demo
so Compose selects those images from any terminal.

```bash
PNEUMATUBE_TAG=1.0.1 docker compose -f deploy/compose/docker-compose.yml \
  --profile demo up --no-build --detach --wait
```

To rebuild from source, run the following command.

```bash
docker compose -f deploy/compose/docker-compose.yml --profile demo up --build --detach --wait
```

Compose reports that the runners and dispatcher are healthy. If it reports the dispatcher as
unhealthy, read its log for the cause. A wrong runner secret shows there as `shared secrets do not match`.

```bash
docker compose -f deploy/compose/docker-compose.yml logs dispatcher
```

If you correct a runner secret while the dispatcher keeps restarting, add `--force-recreate` to
the start command you used. Without it, Compose can report the dispatcher as unhealthy while Docker waits
to restart it.

### Connect your own MCP server

Stop the demo first. In the mounted [configuration](../deploy/compose/pneumatube.yaml),
set `upstream.url` to a Streamable HTTP endpoint. For example, use
`https://learn.microsoft.com/api/mcp` for the commands below. For authenticated
upstreams, pass the header environment variables into the dispatcher or mount the
files it needs. See [Upstreams](upstreams.md).

Remove `- demo-net` from the dispatcher's `networks` list in
[docker-compose.yml](../deploy/compose/docker-compose.yml). Leave the demo profile off.

```bash
docker compose -f deploy/compose/docker-compose.yml up --build --detach --wait
```

The dispatcher and both runners report healthy.

```bash
docker compose -f deploy/compose/docker-compose.yml exec -T dispatcher \
  /usr/local/bin/pneumatube check --config /etc/pneumatube/pneumatube.yaml
```

The check prints the upstream's function count under `visible to a model`.

```bash
(set -a; . ./deploy/compose/.env && go run ./cmd/mcpcall -url http://127.0.0.1:18787/mcp \
  -token-env PNEUMATUBE_SERVER_TOKEN search '{"query":"docs search"}')
```

The reply lists matching functions, including `microsoft_docs_search` for the
Microsoft Learn endpoint. Run a script that calls it:

```bash
(set -a; . ./deploy/compose/.env && go run ./cmd/mcpcall -url http://127.0.0.1:18787/mcp \
  -token-env PNEUMATUBE_SERVER_TOKEN \
  execute '{"code":"const r = await microsoft_docs_search({query: \"network policy\"}); return r.results.length;"}')
```

The reply has a number in `result`. For another endpoint, call one of the functions that the
search lists.

### Run a file against a runner

From the repository root with the quick start's `deploy/compose/.env` file, run the following. The TypeScript example prints a JSON reply.

```bash
docker compose -f deploy/compose/docker-compose.yml up --build --detach runner runner-python
docker compose -f deploy/compose/docker-compose.yml run --build --rm --no-deps dispatcher \
  run --language typescript --runner runner:7600 /scripts/hello.ts
```

`pneumatube run --runner host:port` selects a runner service for standalone and fixture runs.
With `--config`, set `runners.deno` or `runners.python` in the configuration file. Set a
shared secret of at least 32 bytes on the caller and service. A runner
listening beyond loopback requires it unless you set `--allow-unauthenticated` or
`PNEUMATUBE_RUNNER_ALLOW_UNAUTHENTICATED=true`. The stream is not encrypted, so keep the port private too. See the [runner protocol](runner-protocol.md) for frames and disconnect behavior.

`pneumatube runner` accepts `--max-concurrent` (scripts at once, default 4; a request over the
limit is refused as busy), `--max-connections` (open connections, default 128),
`--max-frame-bytes` (largest protocol frame, default 8 MiB) and one
ceiling flag for each limit a caller can ask for, such as `--max-wall-time`. Size
the container's memory limit for the concurrency: each script can use a 256 MiB heap (V8's for
Deno, Monty's for Python) plus the process's own overhead.

## Kubernetes

[`deploy/kubernetes/`](../deploy/kubernetes) holds the same shape as plain manifests with a
kustomization: a dispatcher Deployment and Service, one Deployment and Service per runner, a
ConfigMap for the configuration, a restricted Pod Security namespace and three NetworkPolicies. The dispatcher's metrics listener is on `0.0.0.0:9464`
(`observability.metrics_allow_remote`), and its startup and liveness probes ask `GET /healthz` and
its readiness probe `GET /readyz` there, since the MCP port wants a bearer token. That listener
needs no credential, so the dispatcher's NetworkPolicy admits port 9464 only from namespaces
labelled `pneumatube.io/monitoring: "true"`. Put that label on your Prometheus namespace. The policies deny everything by default, let the dispatcher
reach the runners, cluster DNS and its upstream, and give the runners **no egress** and
**ingress from the dispatcher only**. Every pod runs as a non-root user with a read-only root
filesystem, no privilege escalation, all capabilities dropped, the `RuntimeDefault` seccomp
profile, no service account token and CPU and memory requests and limits. The runners have a
commented `runtimeClassName: gvisor` line.

Run these commands in Bash with Docker, GNU Make, Go, OpenSSL, and a `kubectl` that
reaches your cluster. Use a cluster with a CNI that enforces NetworkPolicy. Set `upstream.url` in
[configmap.yaml](../deploy/kubernetes/configmap.yaml) to your Streamable HTTP
endpoint. The call below uses `https://learn.microsoft.com/api/mcp`. Adjust the
dispatcher's [NetworkPolicy](../deploy/kubernetes/networkpolicy.yaml) for your
upstream and clients. The example allows upstream HTTPS to public addresses.

Build and load the three `:dev` images on a single-node k3s cluster. Run this
on the node:

```bash
(set -eo pipefail
 make docker
 for image in dispatcher runner runner-python; do
   docker save "pneumatube-${image}:dev" | sudo k3s ctr images import -
 done)
```

The imports list all three images. For a multi-node cluster, push the images
to a registry your nodes can reach and set their names and digests in
[kustomization.yaml](../deploy/kubernetes/kustomization.yaml).

1. Create the namespace.

   ```bash
   kubectl apply -f deploy/kubernetes/namespace.yaml
   ```

   The output lists `namespace/pneumatube` as created or unchanged.

2. Fill a private copy of the [Secret example](../deploy/kubernetes/secret.yaml.example)
   with two random values.

   ```bash
   (set -eC; umask 077
    token=$(openssl rand -hex 32); runner_secret=$(openssl rand -hex 32)
    printf 's/^  token: ""/  token: "%s"/\ns/^  runner-secret: ""/  runner-secret: "%s"/\n' \
      "$token" "$runner_secret" |
      sed -f /dev/stdin deploy/kubernetes/secret.yaml.example > pneumatube-secret.yaml)
   ```

   The command creates the file with mode 600 and refuses to replace an existing file.
   Git ignores the file.

   ```bash
   kubectl create -f pneumatube-secret.yaml
   ```

   The output includes `secret/pneumatube-server-token created`. You can also have a
   secret manager create the same Secret with the two keys.

3. Apply the workloads and policies.

   ```bash
   kubectl apply -k deploy/kubernetes
   kubectl -n pneumatube rollout status deployment --timeout=120s
   ```

   All three deployments roll out. The kustomization excludes the Secret, so
   running `apply -k` again leaves it alone. To inspect the render without
   contacting a cluster, run `kubectl kustomize deploy/kubernetes`.

Forward the local MCP port:

```bash
kubectl -n pneumatube port-forward svc/dispatcher 18888:8787
```

The command reports forwarding from `127.0.0.1:18888`. Leave it running and
search, then run one script in each runner from another terminal in the repository root:

```bash
(set -eo pipefail
 PNEUMATUBE_SERVER_TOKEN=$(kubectl -n pneumatube get secret pneumatube-server-token \
   -o jsonpath='{.data.token}' | base64 -d)
 export PNEUMATUBE_SERVER_TOKEN
 go run ./cmd/mcpcall -url http://127.0.0.1:18888/mcp -token-env PNEUMATUBE_SERVER_TOKEN \
   search '{"query":"docs search"}'
 go run ./cmd/mcpcall -url http://127.0.0.1:18888/mcp -token-env PNEUMATUBE_SERVER_TOKEN \
   execute '{"code":"const r = await microsoft_docs_search({query: \"network policy\"}); return r.results.length;"}'
 go run ./cmd/mcpcall -url http://127.0.0.1:18888/mcp -token-env PNEUMATUBE_SERVER_TOKEN \
   execute '{"language":"python","code":"r = await microsoft_docs_search(query=\"network policy\")\nreturn len(r[\"results\"])"}')
```

With the Microsoft Learn endpoint, the search lists `microsoft_docs_search`, and each
script's reply has a number in `result`. For another endpoint, call one of the functions
that the search lists.

With the deployments ready, check runner ingress from a probe in the
`default` namespace. The probe needs permission to run there and pull BusyBox.

```bash
(set -e
 selector=app.kubernetes.io/component
 runner_ip=$(kubectl -n pneumatube get pods -l "$selector=runner" -o jsonpath='{.items[0].status.podIP}')
 python_ip=$(kubectl -n pneumatube get pods -l "$selector=runner-python" -o jsonpath='{.items[0].status.podIP}')
 test -n "$runner_ip" && test -n "$python_ip" &&
 kubectl -n default run pneumatube-policy-probe --image=busybox:1.37 --restart=Never --rm -i \
   --command -- sh -c '
     reached=0
     for ip in "$@"; do
       if nc -z -w 3 "$ip" 7600; then
         echo "$ip: unexpected connection"
         reached=1
       else
         echo "$ip: blocked"
       fi
     done
     exit "$reached"' probe "$runner_ip" "$python_ip")
```

Expect a `blocked` line for each runner's pod IP. The command fails if either runner
accepts the connection. This checks connections into the runners. It does not check their way out.

The example has been applied to a single-node k3s cluster, where TypeScript and Python
scripts both ran. With the policies in place, a pod in another namespace could not reach
either runner, and neither runner could reach the internet. With the policies deleted,
all four connections worked.

## Container tests

The container tests build the images and are skipped unless you opt in:

```bash
PNEUMATUBE_DOCKER_TESTS=1 go test ./internal/remote/
```

They check that a TypeScript and a Python script each run end to end through their container,
that a script's `fetch` fails and a Python script cannot open a socket, start a process or read
a file, and that each runner container itself cannot reach an outside address. A compose smoke
test brings up the demo stack under the project name `pneumatube-smoke-<suffix>`, runs one script
per language through the MCP endpoint, checks that a wrong token gets 401 and that only the
dispatcher is on the network with a route out, and takes the stack down. They remove their
containers and networks and keep the images. `PNEUMATUBE_DOCKER_TEST_SUFFIX` names everything they
create, `PNEUMATUBE_DOCKER_RUNTIME=runsc` runs the runner under another runtime, and
`PNEUMATUBE_DOCKER_MEASURE=1` also prints per-execute latency.
