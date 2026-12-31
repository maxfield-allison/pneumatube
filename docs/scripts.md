# Writing and running scripts

## Run a fixture

Build the CLI with `make build` and [set up the local engines](#local-engines).
`pneumatube run` executes one script file in the sandbox and prints the result as JSON. A fixture
file maps each function name the script may call to the JSON value it returns:

```bash
cat > tools.json <<'EOF'
{"list_issues": [{"id": 1, "state": "opened"}, {"id": 2, "state": "closed"}]}
EOF
cat > script.ts <<'EOF'
const issues: { id: number; state: string }[] = await list_issues({ state: "opened" });
return issues.filter((i) => i.state === "opened").length;
EOF
./pneumatube run --language typescript --fixture tools.json --timeout 10s script.ts
```

Pass `--language` for standalone and fixture runs. `--config` and `--replay` supply a default.

The script body runs as the body of an async function: top-level `await` and `return` work, and
the returned value is the result. Each callable function is a bare async global taking one object
argument. `console.log` and the other console methods go to the `logs` list, never to the result.
The command exits 0 when the script succeeds, 1 when it fails, 2 on a usage error and 3 when
scripts cannot run on the machine (for example, Deno or Monty is missing).

Use [record and replay](record-replay.md) to capture one read-only script
run and check later edits against the same tool exchanges offline.
Use [result handles](result-handles.md) to leave a complete result with
`serve` and return only a handle with metadata. A later ad hoc script can read the
value in the same authenticated profile scope or on the same stdio connection, unless
`policy.deny` matches `pneumatube_read_handle`.

Use [audit](audit.md) to see which result values match what the calls returned and which contain
placeholder text such as `undefined`. With `samples.dir` set, `serve` keeps a recording of some
successful read-only scripts, and `pneumatube audit --samples <dir>` audits them all.

## Large whole numbers

JavaScript `Number` represents whole numbers exactly throughout the safe integer range from
`-9007199254740991` to `9007199254740991`. Outside that range, different integers can become the
same value. For example, `JSON.parse("9007199254740993")` produces `9007199254740992`.

An `execute` reply with an inline result warns when a returned TypeScript or JavaScript number
falls outside that range and is a whole number, including in an array or object. The result still
contains the number the script returned. Intermediate values can round during JSON parsing or
arithmetic and affect later comparisons or lookups without leaving an unsafe integer in the
result. A reply containing only a result handle skips this check.

Python keeps every digit of an integer, and its reply holds the exact number. The reply still warns
when a returned integer falls outside the range, because a client written in JavaScript may round
the number when it reads the reply. Return such a number as a string, as in `str(record_id)`.

In TypeScript and JavaScript, for IDs that can exceed the safe range, have the source supply them as JSON strings and keep
them as strings in the script and its tool arguments. Calling `String()` after parsing an ID as
a number preserves the rounded value.

## Python scripts

`--language python` runs the script on [Monty](https://pypi.org/project/pydantic-monty/), a Python
interpreter written in Rust for running code a model wrote. It is a subset of Python, and the
script contract differs from the TypeScript one in the ways Python usually does:

```bash
cat > script.py <<'EOF'
issues = await list_issues(state="opened")
print("found", len(issues))
[i["id"] for i in issues if i["state"] == "opened"]
EOF
./pneumatube run --language python --fixture tools.json --timeout 10s script.py
```

- Each callable function is a bare async function that takes **keyword arguments only**:
  `await get_issue(id=7)`. A positional argument gets a clear error that shows the keyword form.
- Top-level `await` works. The result is the value of the **final expression**; a top-level
  `return value` works too. `print` goes to the `logs` list, never to the result.
- An exception comes back with its type, message and line, the same shape as for TypeScript. A
  syntax error comes back as `SyntaxError` with the line where the parser failed.
- A value JSON has no spelling for is converted, not guessed at. Tuples become lists, sets and
  frozensets become sorted lists, and `datetime`, `date` and `time` become ISO 8601 strings, in
  both the result and the arguments of a call. `bytes` and `timedelta` are refused with a message
  that says how to convert them (`.decode()`, `.total_seconds()`), as are `NaN` and infinity.
- Monty implements part of the language and the standard library. When a script uses something it
  lacks, the error has the type `unsupported_feature` and names the construct and a rewrite. A
  generator expression is evaluated as a list, so `next(x for x in items)` fails and
  `next(iter(x for x in items))` works; `yield` and `del` have list and dict replacements;
  `socket`, `subprocess`, `ctypes` and a standard-library module Monty lacks say the module is
  not available. `import os` and `pathlib` load, but reading the environment or a file is refused.
  A script can read neither the environment nor the file system, open no network connection and
  start no process.
- The same limits apply as for TypeScript: wall time, call count, code size, result size, log size
  and heap size. Monty's own memory, recursion-depth and total-sleep limits are set from them
  by the runner, so a script that exhausts memory or recurses without end ends with a
  `MemoryError` or `RecursionError` and one that sleeps past its wall time is stopped at once.
  The supervisor's wall-clock deadline is the one that counts: it kills the whole process group.

Monty runs under a Python interpreter. The reviewed version is `pydantic-monty` 1.7.0. `make tools` creates `.tools/monty-venv` from `requirements-monty.txt`, which pins the version and the hash of
every file pip may install. The runner's process starts
with `python -I` to ignore Python import environment variables, the user site directory, and files next to the runner.

## Local engines

Run `make deno monty` to install Deno 2.9.8 and the pinned Monty environment.
Make recipes use those copies when present. For direct CLI and test commands from the checkout,
set their paths first.

```bash
export PNEUMATUBE_DENO="$PWD/.tools/deno"
export PNEUMATUBE_PYTHON="$PWD/.tools/monty-venv/bin/python"
```

The CLI checks these variables first. Without them it looks beside its executable, then on
`PATH`, for `deno` or a `python3` that can import `pydantic-monty`. See the
[runner protocol](runner-protocol.md) for worker discovery. Other engine versions can run with a
warning. If no Python runner is available, `run --language python` exits 3 with
"Python runner not installed". Tests that need an absent engine skip with a message, or fail
when `CI` is set.
