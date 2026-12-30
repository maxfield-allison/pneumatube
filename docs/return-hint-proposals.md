# Propose return hints

Generate a proposal from one or more recordings and inspect it before selecting
it as a profile's `hints_file`.

```sh
pneumatube hints inventory.recording.json > proposed-hints.yaml
```

The command reads the existing version 1 recording format and writes YAML
that the existing hints loader accepts. The Pneumatube project maintains the
producer and loader. The operator reviews the proposal and chooses whether to
apply any of it.

Only successful tool results contribute to a proposal. The output keys are
the recorded function names. Each entry describes the top-level JSON type or
union of observed types. An object or array with a single observed top-level
type also describes the types of its immediate members when observed.
Empty collections contribute their container type. The proposal uses
`kind: text` when every observed result is a string and `kind: object`
when every observed result is an object.

The proposal contains type labels and function names. Arguments, error text,
object keys, string contents and literal values stay in the recording.
Absent observations and unobserved fields cannot establish a full schema.
Existing operator hints and upstream schemas are read and applied through
their ordinary configuration path. The command exits with a diagnostic if
the input is invalid or has no successful results.
