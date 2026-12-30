# Auditing a script's result

`pneumatube audit --replay trace.json [--timeout 10s] script.ts` replays a script against a
[recording](record-replay.md) of its calls. It checks whether each result value or its parts
match values the calls returned. Use `--samples <directory>` to audit a directory of samples.

```sh
pneumatube run --config read-profile.yaml --record inventory.json inventory.ts
pneumatube audit --replay inventory.json inventory.ts
```

The replay runs in the local sandbox and needs no upstream, credentials or network. A script that
fails, or whose calls differ from the recording, has no result to audit; the command says why on
standard error and exits 1 with no report.

## What the report says

The report is version 1 JSON on standard output.

- `calls`, `failed_calls` and `upstream_bytes` describe the recording. `result_bytes` is the size
  of the returned value, and `result_truncated` says it was cut at its limit, in which case the
  audit read only its first bytes as one string.
- `values` groups strings and numbers by how they match the recording. Booleans, nulls,
  empty strings and object keys are not counted.
  - `copied`: the value matches one a call returned, or text from inside one. A JSON document that a
    tool returned as text is opened, so its values count as values.
  - `composed`: a string whose parts, split at `=`, `:`, `,`, `;`, `|`, tabs and line breaks,
    all match. `name=namespace` built from two returned fields is composed.
  - `derived`: everything else. This can include a count, a sum or a sentence.
  - `with_placeholder`: strings that hold placeholder text, whatever their class.
- `derived` lists the derived values with their place in the result, such as `$.items[3].owner`,
  in the result's order. It holds at most 50 entries, each cut at 120 characters, and
  `derived_omitted` counts the rest.
- `placeholders` counts placeholder text by kind, and `placeholder_values` lists the strings that
  hold it, with the same limits.

## Placeholder text

A script that formats a missing value into a string returns text that reads like data.
`"owner=" + user.name` for a user with no name is `owner=undefined`. The same text can also
appear in an upstream result. The audit counts
`undefined`, `NaN` and `[object Object]` in a TypeScript or JavaScript result and `None` in a
Python result. A word that only contains one of these, such as `undefinedBehaviour`, is not
counted. A JSON `null` is a faithful "no value" and is not counted.

The server makes the same check on successful results returned directly to the client. An `execute`
reply carries a `warnings` entry for each kind found, a saved script exposed as a tool adds the
warnings as text items, and the script's log line carries `result_placeholders`.
Stored results skip this check.

## Auditing real use

A recording made by hand shows one script. To see what scripts return in real use, let `serve`
keep samples:

```yaml
samples:
  dir: /var/lib/pneumatube/samples   # off unless set; relative paths start at the configuration file
  every: 20                          # the first eligible script, then one in this many
  keep: 50                           # the newest samples kept; the oldest beyond it are removed
```

`PNEUMATUBE_SAMPLES_DIR`, `PNEUMATUBE_SAMPLES_EVERY` and `PNEUMATUBE_SAMPLES_KEEP` override the
file. A sample is two files with one name, the UTC second and the script's `request_id` from the
log: the recording (`.json`) and the script as the model sent it (`.ts`, `.js` or `.py`). Both
are readable by the server's user only, and the directory is created that way when missing.

Sampling requires result handles to be off in every profile. It selects ad hoc scripts from
profiles that expose only reads. A read declared under `policy.reads` counts, and an unused write
allowance leaves the profile eligible. The server saves a selected sample only if its script succeeds. If the sample
cannot be written, the server logs a warning and returns the script's result as usual.

The samples hold script code, call arguments and call results, which the logs omit by default. Choose
a directory on a machine you trust with that data; the server says at start that samples are
on. A recording can be as large as 8 MiB, so `keep` bounds the disk the directory takes.

```sh
pneumatube audit --samples /var/lib/pneumatube/samples
```

The report holds one entry per sample, in the order they were taken, each with its report or
the `error` that left it without one, and `totals`: how many samples were audited, how many
failed, how many hold placeholder text, and the value counts summed. A sample fails when its
script is missing or no longer replays against its recording. The command exits 1 when a
sample failed or holds placeholder text.

## Reading the result

A match shows that a value or its parts occurred in the recording. The audit cannot tell
whether the script read it, hard-coded it, or found it in the right record. Check derived
values by hand, including calculations such as counts and totals.

A string shorter than three bytes counts as copied only when it equals a whole returned value,
and a number is not found inside a longer number, so `10` is not copied from `104`.

Exit status: 0 when the report shows no placeholder text, 1 when it shows some or when there is
no report, 2 on a usage error or an unreadable input file, and 3 when scripts cannot run. The
report names values from the result, so handle it as you handle the recording.
