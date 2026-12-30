# Hints and compact stubs

A tool that declares no output schema shows as `Promise<unknown>` (Python: `-> Any`), and a small
model then guesses what comes back: a tool that returns formatted text gets treated as JSON. A hints
file lets the operator say what the functions return, and `stubs: compact` makes `describe` much
shorter for a model with a small context window.

```yaml
# pneumatube.yaml
hints_file: hints.yaml   # optional; a relative path is read from the directory of this file
stubs: full              # full (the default) or compact; PNEUMATUBE_STUBS overrides it
```

[`deploy/hints.example.yaml`](../deploy/hints.example.yaml) is a working example for the bundled fake upstream:

```yaml
# hints.yaml
functions:                       # a function name as search prints it, or a glob over names
  get_report:
    returns: plain text, one line per section   # required; the shape, on one line
    kind: text                                  # optional: text, json or object
    example: "Totals: 4"                        # optional
    note: Not JSON, so do not parse it.         # optional
  "list_*":
    returns: "{ items: [{ id, name }], total }"
```

- **Precedence.** An output schema from the upstream always decides the type; a hint then adds only
  its `example` and `note`. With no schema, `kind: text` makes the TypeScript type `Promise<string>`
  (Python `-> str`); any other hint leaves `unknown` or `Any` and prints `returns` in the doc comment
  (Python: under `Returns:`). With neither schema nor hint, the stub says
  `Returns: shape not declared; return a small slice first to see it.`
- **Where a hint shows.** `returns` appears on the function's search hit, in its compact line and
  in its full stub. `example` and `note` appear only in the full stub, so put field names a script
  needs into `returns`.
- **Matching.** A key is a function name or a glob in the same syntax as the policy lists (`*`, `?`,
  `[a-c]`). An exact name beats a glob, and a glob with more literal characters beats one with
  fewer; the file's order never matters. Only the winning entry applies; entries are not merged.
- **Limits.** Every text is one line. `returns` and `example` take up to 160 characters and `note`
  up to 200, and a longer text is refused when the file is read, so a hint cannot make a stub grow.
  The file may be up to 256 KiB and 2000 entries.
- **Checking.** A file that cannot be read, or has a misspelled field, an unknown `kind`, a text over
  its limit or a malformed key, stops `check` and `serve` at startup and names the file and the
  entry. A key that matches no function is only a warning, because catalogues change: `check`
  prints `hints: 3 from <file>, 1 match no function` with a line for each, and `serve` logs one
  warning at start and again whenever a refresh changes the list.

Use [return-hint proposals](return-hint-proposals.md) to extract observed
types from recorded tool results for operator review.

**Compact stubs.** `describe` takes an optional `format` argument, `full` or `compact`, which
overrides `stubs` for that call; `inspect --describe` has `--format` for the same. A compact reply
is one line per function, and then a line that tells the model how to ask for the full stub:

```text
list_items({ limit?: number; status?: string }) -> { items: { id: number; title?: string }[]; total: number } - List items, optionally filtered by status.
get_report({ id: string }) -> text: plain text, one line per section - Fetch a report.
find_things({}) -> unknown - Find things.
```

Each line is the signature that `search` prints, then `->` and the return shape (the output schema
on one line, or the hint's `returns`, or `unknown`, cut at 120 characters), then the first sentence
of the description. There are no interfaces and no per-argument notes.

**How search ranks.** Search uses the first ten distinct words in query order, ignoring case.
Words consist of letters and digits. Search checks for repeats before folding simple plurals
(`machines` finds `machine`, `queries` finds `query`). For each word, matches are strongest in the
function name, then the original tool name, then the description. A word
that few functions have counts for more than one that many have, using the inverse document
frequency of Lucene, so in `virtual machines list` the two words about virtual machines decide and
`list` only breaks ties. A function that matches every word of a longer query gets a boost, and a
function whose name is the query (`list_vms`, `list vms` or `vms list`) always comes first. Matches
that score under 40 per cent of the best one are left out, and the reply says how many.
Equal scores are ordered by name.
