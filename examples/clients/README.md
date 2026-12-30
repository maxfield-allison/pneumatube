# Trying an MCP client against invented data

`fake-stdio.sh` serves Pneumatube over stdio with the bundled fake MCP server as its only
upstream. A client connected to it sees the usual `search`, `describe` and `execute` tools, but
every function returns invented data: three items, two users, an echo tool and a small synthetic
Proxmox inventory. The launcher clears inherited Pneumatube server settings so every call goes
to the fake upstream. Try it to see how a model uses code mode before giving it real tools.

Install Python 3. Build the binaries and the pinned Deno, then put them beside the script:

```sh
make build deno
go build -o fakemcp ./cmd/fakemcp
mkdir -p ./demo-client
cp pneumatube fakemcp .tools/deno examples/clients/fake-stdio.sh ./demo-client/
```

Register the full path to `demo-client/fake-stdio.sh` as a stdio MCP server in the client. Set `PNEUMATUBE_LOG` to a file
to keep the server's JSON log: one `script` line per `execute` with its outcome, and one `call`
line per upstream call. The fake upstream picks a free loopback port and stops when the client
disconnects.

Questions with known answers:

| Ask | Answer |
|---|---|
| List the open items and who owns each. | "Fix login redirect" and "Update the guide", both owned by Ann |
| Who owns the closed item, and what is it? | "Add CSV export", owned by Bo |
| How many items are open? | 2 |
| Look up the user with id 99. | Not found |

[`examples/bench/fake-tasks.yaml`](../bench/fake-tasks.yaml) holds the same questions as a scored
suite for `pneumatube bench`.
