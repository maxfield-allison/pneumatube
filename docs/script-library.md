# Reviewed script library

Pneumatube profiles can offer saved, read-only TypeScript scripts. The
Pneumatube project owns the manifest format and runtime. MCP clients consume
`search`, `describe` and `execute` by default, or call saved scripts as tools. Profile operators
select the library by setting `script_library_file` to a JSON manifest path
relative to the configuration file. Each profile opts in independently.

Set `script_tools` beside `script_library_file` to expose up to 32 exact
saved script names, or use `script_tools: "all"` to select the whole library.
Omitting it exposes no saved scripts as MCP tools. As with `direct_tools`,
the top-level setting applies to the default profile and each named profile
opts in independently. Configuration loading rejects duplicate or unknown
names and any clash with a built-in or configured direct tool.

```yaml
profiles:
  reviewed:
    script_library_file: manifest.json
    script_tools: [script_proxmox_inventory]
    hide_core_tools: true
```

Set `hide_core_tools: true` to omit `search`, `describe` and `execute` from
that profile. The default is false. A profile that hides these tools gets short
instructions for its available tools in place of the server's script-writing
instructions. Optional `status` and configured direct tools can still appear.

Each available script tool uses the manifest name, description and schemas.
Pass the argument object directly. The tool returns the result object as
structured content and JSON text. Warnings appear as additional text items.
Clients that read structured content must also read the text blocks for warnings.
If the script fails, the tool sets `isError` and returns the error as JSON text.
Script tools use the same script limits, output checks and audit trail as `execute`.
Tools appear or disappear as their dependencies become available or
unavailable. Clients subscribed to MCP tool changes receive a list-changed
notification. Search and initialize instructions
list the remaining saved scripts for discovery.

## Manifest version 1

The manifest has `version: 1` and a `scripts` array. Each entry defines:

| Field | Meaning |
| --- | --- |
| `name` | Stable identifier beginning with `script_` |
| `description` | Purpose in terms a model can search for |
| `owner` | Project or team that maintains the script |
| `source` | TypeScript file beside the manifest |
| `sha256` | Lowercase SHA-256 of the exact source bytes |
| `functions` | The upstream read functions the script may call: each a function name, or an object that also pins the upstream tool (see below) |
| `input_schema`, `output_schema` | JSON Schemas describing the arguments and returned object |

Review these files together in Git, including the source hash, permissions and
schemas. A deployment selects the reviewed Git revision. The hash identifies
the loaded bytes and lets inventory tooling find identical source. Changing the
script or configuration requires restarting the server to load the new revision.

The source is a normal TypeScript script body. The runner provides `args` as
the validated argument object. A saved script becomes available when TypeScript
can run, the profile's policy permits the script name, and all listed functions
are visible, are reads, and match their original tool names, or the tool the manifest
pins. A function is a read when
its upstream declares it read-only or `policy.reads` declares it one; a function the
upstream marks destructive never is. Without such a declaration, a tool that only reads
but carries no annotation makes the script unavailable.
A name conflict with an upstream function also makes that saved script
unavailable. Availability is rechecked when upstream tools change.

## Functions whose names were adjusted

A function name is the upstream tool name made safe for a script: `tracker-list-items`
becomes `tracker_list_items`. An entry in `functions` that is a plain string must
be the function's own name, and the function must be called exactly what its tool is
called. That rule keeps a renamed or colliding tool from inheriting a reviewed script's
dependency. The string form only applies to exact names. A reserved name such as `list`
or `type` also counts as adjusted. A gateway that names its tools with hyphens has every
name adjusted.

For such a tool, write the entry as an object that names the function and the exact upstream
tool:

```json
"functions": [
  "proxmox_get_nodes",
  {"function": "tracker_list_items", "tool": "tracker-list-items"}
]
```

Both forms can appear in one list, and the manifest stays version 1. The object takes
exactly two fields, `function` and a non-empty `tool`; the loader refuses any other field, a
missing one, an empty `tool` and a function listed twice. The dependency is satisfied only
when the visible function of that name is a read, is not marked destructive, and the tool
behind it is the pinned one, compared exactly. A different tool whose name adjusts to the same
function name does not satisfy it. When two tools adjust to one name, the catalogue gives it to
the one that is already a clean name, or else to the one that sorts first by tool name, and
numbers the other (`tracker_list_items_2`). The pin is checked against the tool the function
dispatches to, so pin the numbered function name to reach the second tool. Adding or removing a
colliding name can change that function name. The script becomes unavailable if the pin no longer matches.

With a named upstream configuration (`upstreams:`), the catalogue's tool name carries the
upstream's name and `__` in front: for the tool `list-items` of the upstream named `tracker`,
the function is `tracker__list_items` and `tool` is `tracker__list-items`, not `list-items`.
Use the tool name as `pneumatube check` prints it under `adjusted names`, on the left of the
arrow.

A saved script may call only the functions it lists, whichever form lists them.

## Why a script is unavailable

`pneumatube check` lists each saved script of each profile that has a library, after the runners:

```text
script library, profile default: 1 of 3 saved scripts available
  script_docs_pinned: available
  script_docs_unpinned: unavailable: function "legacy_search_docs": name was adjusted and no tool is pinned
  script_needs_write: unavailable: function "create_item": not visible
```

An unavailable script gives its first reason, which is one of:

| Reason | Meaning |
| --- | --- |
| `TypeScript cannot run` | No runner serves TypeScript |
| `the name conflicts with an upstream function` | An upstream function has the script's name |
| `policy hides the script name` | The profile's policy does not let the name through |
| `function "<name>": not visible` | The function is missing or policy hides it |
| `function "<name>": not a read` | The function is a write; declare it in `policy.reads` if it only reads |
| `function "<name>": marked destructive` | The upstream marks the tool destructive |
| `function "<name>": tool name is "<X>", not the pinned "<Y>"` | A different tool is behind the function |
| `function "<name>": name was adjusted and no tool is pinned` | Use the object form |

Dependencies are checked in the order the manifest lists them. The server logs the same
reason once per script when it loads, as a warning for an unavailable script, and again only
when a catalogue refresh changes it. The reason is not part of the `execute` error a model
sees, which stays `script_unavailable`. An unavailable script does not change the exit status
of `check`.

## MCP calls

For a script listed as its own MCP tool, pass the arguments directly to that tool:

```json
{"name":"script_proxmox_inventory","arguments":{"include_offline":true}}
```

The tool returns the script's value as structured content and as the first text block.
An additional text warning flags results that may be partial when function calls fail or
the call summary omits entries. It also tells you when the script produced logs or the
logs were truncated. Use the saved-script form of `execute` on a profile that offers it
to get call summaries and logs from a new run. A new run may give a different result.

For other available scripts, use `search` and `describe` to find the entry and
read its argument and result types. The MCP `execute` tool accepts a saved script
by name:

```json
{"script":"script_proxmox_inventory","arguments":{"include_offline":true}}
```

Omitted or null `arguments` count as `{}`, so a script with nothing required
needs none. An array, string or number is refused: `arguments` is an object. The
saved script selects its language. The other execution form remains
`{"code":"…","language":"typescript"}`. A script that calls a saved script as a
function gets a hint about the named execution form. A `script` value that fails
the naming rule of `script_` followed by 1 to 48
lowercase letters, digits or underscores is refused with a message that
`script` takes a saved script's name and code goes in `code`.

The `execute` reply includes `script.name` and `script.sha256` for
a selected saved entry. Both its runner functions and dispatch are scoped to
the intersection of its explicit dependencies and the profile's read
permissions. Execution shares the same slots, timeout, memory, call and size
limits as an ad hoc script. Invalid arguments and unavailable scripts are
refused before execution. An `invalid_script_arguments` message names the
missing required fields, the unexpected field names, and the path and expected
form of a wrong value, then lists the accepted fields with the required ones
marked. For a nested field it shows the shape, such as
`array of {project: string, iid: integer}`, with `?` on an optional one, and for
a list outside its limits, how many items were sent. It repeats no argument value, writes `*` for a key the schema does not
name, and is cut at 1200 bytes. For a rule it does not read, such as `not` or
`dependentRequired`, it says only that a rule of the schema is broken.
The output is validated against its schema. An
invalid or truncated result produces an error. The `execute` reply includes
the call summaries.

To roll back a script, select the prior reviewed revision of its manifest and
source or remove `script_tools` and `script_library_file` from that profile,
then restart.

## Try it with the synthetic inventory

From the repository root, start the bundled fixture in one terminal.

```sh
go run ./cmd/fakemcp -proxmox-inventory
```

In another terminal, install Deno, set its path and start Pneumatube.

```sh
make deno
export PNEUMATUBE_DENO="$PWD/.tools/deno"
go run ./cmd/pneumatube serve --config examples/script-library/pneumatube.yaml
```

Use `/profiles/reviewed/mcp` for the saved script and `/mcp` for the baseline
profile. The two endpoints use the same read tools. The fixture models the
text returned by Proxmox reads. Call the saved script from another terminal.

```sh
go run ./cmd/mcpcall -url http://127.0.0.1:8787/profiles/reviewed/mcp \
  script_proxmox_inventory '{"include_offline":true}'
```

The reply reports 2 online nodes, 1 offline node and 3 unique VMs.
The inventory reads VM records after the `[vm] Virtual Machines` heading. It
ignores preamble and blank lines, and an empty section reports zero VMs. Any
other line in the section must have the form `[vm] name (ID: 123)` or the script
reports an error with the response line number.
