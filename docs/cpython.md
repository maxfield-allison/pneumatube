# Full CPython runner

Pneumatube can serve full CPython as an alternate Python engine for scripts
that need the standard library or language features outside Monty. The normal
Python runner continues to use Monty. The broker selects the full engine by
pointing `runners.python` at an explicitly configured runner service.

The release pipeline builds the experimental guest image for linux/amd64.
Build the guest image and use its immutable local image ID:

```sh
docker build --file deploy/cpython/Dockerfile --target runner-cpython --tag pneumatube-cpython:local .
guest_image=$(docker image inspect --format '{{.Id}}' pneumatube-cpython:local)
pneumatube runner --listen 127.0.0.1:8813 --cpython-image "$guest_image"
```

Run the service on a dedicated Linux Docker host with a trusted `runsc`
runtime registered in Docker and a numeric loopback address. The runner
service itself requires permission to use that host's local Docker socket.
Keep it and the dispatcher on the same host. Use the runner protocol's
Python language in the normal tools and set the dispatcher's YAML as follows:

```yaml
runners:
  python: "127.0.0.1:8813"
```

Each script uses a new `runsc` container with networking disabled, a read-only
root, a private scratch `/tmp`, user 65532, no capabilities, and fixed
process and CPU limits. The memory limit adds 128 MiB of runtime overhead to
the requested guest heap cap. The supervisor validates allowed tool names,
call arguments, request limits and guest replies outside the container.
Cleanup verifies that the named container is absent before returning success.
The supervisor gives the container 45 seconds to become ready. The script's
wall time starts once the guest is ready. The remote Python client allows up
to 60 additional seconds for startup and cleanup.

Use the built guest image on a dedicated runner. The CPython process is able
to use its standard library, inspect its own container and start child
processes. The isolation depends on the trusted Docker host and `runsc`.
The guest has no upstream credentials, host mounts, Docker socket or
supervisor nonce. Startup refuses an unavailable `runsc` runtime or a
missing pinned image. An uncertain cleanup is reported as a failed run for
operator inspection.

Use [the runner protocol](runner-protocol.md) for TCP details and the
[guest contract](../internal/runner/cpython/README.md) for the internal
process boundary. Registration examples are in the [gVisor Docker guide](https://gvisor.dev/docs/user_guide/quick_start/docker/).
