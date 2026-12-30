# Preview a QEMU snapshot

## Check the intent using local facts

Snapshot preflight reads a local facts file and shows the exact intent for a snapshot without guest memory. It uses no credentials and calls no tools. Build from the repository root and try the [invented facts](snapshot-facts.json).

```sh
make build
./pneumatube preview --snapshot-facts examples/preview/snapshot-facts.json --session demo --snapshot-name before-upgrade
```

Inspect the target, node, VMID and name in `intent.args`. The report names `proxmox_write_create_snapshot`, sets `vmstate` to `false`, and shows `writes_executed` as `0`, `authority` as `none` and `continuation` as `unknown`. The two ordered read entries carry hashes of the arguments and projected observations.

If the command detects cancellation before reporting its result, it exits with code 130.
A deadline expires with code 3. In either case the command prints no proposal or digest.
Run a fresh preview to check the intended action.

### Project fresh observations

Use your adapter's read-only operations to get the guest config and list its snapshots.
The report calls these operations `proxmox_get_vm_config` and `proxmox_list_snapshots`.
It labels the proposed write `proxmox_write_create_snapshot`. Pneumatube supplies these
labels for the report. Supply the same Proxmox target alias, node label and decimal-string
VMID to both reads. Select QEMU for the snapshot list (`vm_type: "qemu"` in this adapter
example). Check each response against its own call before extracting these fields.

| Object | Fields to keep |
| --- | --- |
| `config` | `target`, `node`, `vmid` and `vm_type` from the verified QEMU request. Keep the observed `name` and 40-hex `digest`. Verify the reported VMID matches the request. Set `lock` to the observed lock value, or `""` when a complete config omits the lock or shows it empty. |
| `snapshots` | `target`, `node`, `vmid` and `vm_type` from the verified QEMU request. If the result renders a heading, check the QEMU type, node and VMID in it against the request. Keep only the full list of snapshot names in `names`. |

Set `complete` to `true` in each object only after checking the corresponding response for success and completeness. For an empty list, use `"names": []` only when the client confirms the list is complete and empty. A heading by itself, with uncertain completeness, is insufficient. If the response includes a documented `current` pseudo-row, omit that metadata from the list of created snapshots. The proposed name `current` is reserved regardless of spelling case.

Save only the two projected objects in a local JSON file under 64 KiB. Leave raw config, snapshot descriptions, endpoints and credentials out of the file. Change the facts path in the example command to use your file. If either read fails, is truncated or has an uncertain guest identity, repeat the read before producing complete facts.

To compare with an earlier preview, gather both observations again and pass the earlier report's `digest` as `--expect`. The digest binds the session label, the policy, both read observations and the exact intent. Whitespace, JSON object key order and snapshot list order do not change the digest. A changed digest exits with `digest_mismatch` and prints no intent. The digest compares caller-supplied facts and carries no authentication, freshness guarantee or approval.

## Run the synthetic script example

Run these commands from the repository root with Go and Python 3. The files describe an
invented guest. The command reads a local fixture and proposes a write without executing it.
The session label binds the comparison to this example. Anyone can supply a label, so it
provides no authentication or permission.

```sh
make deno
export PNEUMATUBE_DENO="$PWD/.tools/deno"
make build
./pneumatube preview --session demo --fixture examples/preview/guest-41.json examples/preview/snapshot.ts
```

The first call reads the guest. The second proposes `create_snapshot` with guest `test-vm-17` and name `before-upgrade`. Look for `writes_executed` equal to 0, `authority` equal to `none` and `continuation` equal to `unknown`. The script would only record the snapshot if creation succeeded. A fixture supplies no write result, so the preview stops there.

## Check an earlier preview

Capture the first digest and repeat the preview with the same input.

```sh
digest=$(./pneumatube preview --session demo --fixture examples/preview/guest-41.json examples/preview/snapshot.ts | python3 -c 'import json,sys; print(json.load(sys.stdin)["digest"])')
./pneumatube preview --session demo --expect "$digest" --fixture examples/preview/guest-41.json examples/preview/snapshot.ts
```

Now change the guest revision alone.

```sh
./pneumatube preview --session demo --expect "$digest" --fixture examples/preview/guest-42.json examples/preview/snapshot.ts
```

Expect exit 1 with `digest_mismatch` on standard error. The requested snapshot is identical. The observed guest revision changed, so run again without `--expect` to inspect a fresh preview. Changing the source bytes, session, fixture function list, observed input or intended arguments can also invalidate a digest. Keep the fixture synthetic because the report shows intended arguments.

## Script limits

The preview accepts a small subset of TypeScript. Use explicit semicolons, `const` bindings, sequential `await` calls with one object argument and `return`. An `if` can guard a single call or return. Conditions support truthiness, negation, strict equality and numeric comparisons. Values can be JSON scalars, earlier scalar bindings or scalar fields on the JSON object returned by a read. Use lower-case identifiers. The CLI rejects parallel calls, clocks, randomness and exception handlers. Run `./pneumatube preview --help` for input limits.
