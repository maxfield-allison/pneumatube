# Benchmarking a model

Use `pneumatube bench` to compare scripts with individual tool calls on the same tasks.
The command sends each task to a model at an OpenAI-compatible chat endpoint. It runs the task
with plain tool calls and with each selected script language. It reports successes, rounds,
tokens, and repairs.

```bash
pneumatube bench --config pneumatube.yaml --endpoint http://127.0.0.1:8080/v1 \
  --model my-model --tasks tasks.yaml --repeat 3 --out results.json
```

The endpoint takes `POST <endpoint>/chat/completions` with `tools` and `tool_calls`, without
streaming. The upstream and the policy come from the same configuration file as `serve`, so a
benchmark sees the functions a model would see. A model with no API key needs no key flag; for
one that does, `--api-key-env NAME` or `--api-key-file PATH` names where the key is read from.
A key is never a flag value and never appears in the output, the results or an error message.
An endpoint URL that carries a user name, a query or a fragment is refused for the same reason.

| Flag | Meaning |
| --- | --- |
| `--config`, `--endpoint`, `--model`, `--tasks` | required; `--model` may repeat or hold commas to compare several models |
| `--modes` | `plain`, `code-typescript`, `code-javascript`, `code-python`; default every mode whose runner is available |
| `--repeat N` | runs of each task in each mode (default 1); a model that is not deterministic needs several |
| `--max-rounds N` | most model replies in one run (default 12); a task's `max_rounds` overrides it |
| `--plain-max-tools N` | most tools offered to a plain run (default 64) |
| `--timeout` | time allowed for one run (default 2m) |
| `--temperature` | sampling temperature (default 0) |
| `--reasoning-effort` | `none`, `minimal`, `low`, `medium` or `high`, sent as `reasoning_effort`; `none` asks a model that reasons not to. Not sent by default; the results' settings record it |
| `--api-key-env`, `--api-key-file` | where the API key is read from |
| `--system-prompt-file` | use this file as the base prompt for every mode. Code modes append server instructions unless `--no-server-instructions` is set |
| `--no-server-instructions` | omit MCP initialization instructions from code-mode prompts |
| `--input-price`, `--output-price` | prices of a million prompt and completion tokens, given together; adds costs to the report |
| `--out FILE` | the full results as JSON |

**The modes.** In `plain` mode the model gets the upstream's visible tools as function tools,
with their original names and input schemas, and the benchmark runs each call against the
upstream. When more tools are visible than `--plain-max-tools`, a task's own `tools:` come first
and the rest follow in name order; the report says how many were offered of how many. A tool
whose name the chat API cannot take as a function name (letters, digits, `_` and `-`, at most 64
bytes) is left out of plain runs and counted in the report. Code modes offer `search`, `describe`
and `execute` by default. The selected mode sets the default language. The benchmark uses the
profile's tool settings, including optional status, direct and saved script tools and core tool
hiding. The scripts run in the configured runner against the upstream. Each mode has a short
built-in system prompt, printed in the JSON.

**The task file** is YAML. A run passes when the model's final answer meets every expectation
given; a check that finds nothing to check is refused when the file is loaded.

```yaml
tasks:
  - id: open-owners              # letters, digits, "_", "-" and "."; unique
    prompt: "For each open item, return one id=owner line."
    tools: [list_items, get_user]   # optional: the tools a plain run certainly needs
    max_rounds: 8                   # optional
    expect:
      contains: [Ann]               # every string, ignoring case
      contains_any: ["1=", "3="]    # at least one string, ignoring case
      regex: '\bAnn\b'              # an RE2 expression, case-sensitive unless it starts with (?i)
                                    # one code fence around the whole answer is ignored
      not_contains: [Bo]            # no string, ignoring case
      items:                        # one key=value line per item; see below
        "1": Ann
        "3": Ann
```

**Scoring items.** A pass or fail says little about a long answer, such as 87 `name=value` lines
with one wrong. `expect.items` maps each expected key to its expected value, and the report says
how many items were right. YAML scalars such as numbers count as their text, and an empty value
(`key: ""`) means "no value". The model's final answer is read as one `key=value` pair per line:
backticks, asterisks and a leading list marker (`-`, `*`, `•`) are stripped, the line is split at
its first `=`, and a line without `=` is ignored, as is a line with an unexpected key of more than
three words (prose that happens to hold an `=`). A later line for the same key replaces an earlier
one. An item is right when its key is present and its value equals the expected one after trimming
spaces; keys are case-sensitive. A key of up to three words that nobody expected is an extra. A
task with `items` passes only when every item is right, there are no extras and every other
expectation holds; `items` alone is enough to satisfy the rule that a task needs an expectation. At
most 2000 items are allowed, and a key must not be empty or hold `=` or a newline.

```yaml
tasks:
  - id: owner-by-item
    prompt: "Give the owner of every item, one `id=owner` line per item."
    expect:
      items:
        "1": Ann
        "2": Bo
        "3": Ann
```

When `plain` is selected, every tool in a task's `tools` list must exist and be visible to the profile. The file
[`examples/bench/fake-tasks.yaml`](../examples/bench/fake-tasks.yaml) runs against the bundled fake
upstream (`make fake`), so `bench` can be tried without a real tool server, with any local model
endpoint.

**The report.** Standard output gets, for each model, a table with one row per mode and a grid of
pass and fail per task; progress goes to standard error. The row shows runs passed over runs made
(tasks times `--repeat`), the median rounds, the median tokens, the median bytes of tool results fed back
to the model, the median wall time and the number of failed `execute` calls (repair attempts).
When any task has `items`, an `items` column adds the items right over the items expected, summed
over the runs of that mode; a run that ended without an answer counts all its items as missing.
The medians cover every run, passed or not. Tokens are the endpoint's own `usage` numbers, summed
over the rounds; a run with a round that has no `usage` has no token count, and when a mode has
such a run the table shows request plus response bytes marked `B` instead. Tokens are never
estimated. Each run ends as `answered`, `round_limit`, `timeout`, `endpoint_error` or
`malformed_tool_call`. When the plain mode ran, a line under the table says how each code mode's
median tokens differ from plain's, as a signed percentage, and the JSON holds the same change as
`vs_plain`. With `--input-price` and `--output-price`, each run has a `cost`, each mode a
`median_cost` and a `med cost` column, and the comparison covers cost as well. The cost is the
run's own prompt and completion tokens at those prices, in the prices' currency; an endpoint that
bills cached prompt tokens at another rate will bill a different amount. A tool call whose arguments are not a JSON object, or that names a tool
the model was not offered, gets an error message back and counts as a round; three rounds in a
row with nothing else stop the run as `malformed_tool_call`. The benchmark does not retry a
failed request.

`--out` writes JSON with a `schema_version` (1), the settings and system prompts the run used (no
address and no credential), and for each model a summary per mode and every run. A run holds `task`,
`mode`, `repeat`, `passed`, `failed_expectation`, `outcome`, `error`, `rounds`, `tool_calls`,
`malformed_tool_calls`, `repair_attempts`, `prompt_tokens`, `completion_tokens`, `total_tokens`
(null without usage), `request_bytes`, `response_bytes`, `tool_result_bytes`, `wall_seconds`,
`tools_offered`, `tools_visible`, `tools_skipped_name` and the model's `answer`, cut to 2000 bytes.
It also holds `final_finish_reason`, `final_completion_tokens` and `final_reasoning_bytes` of the last
reply, each null when the endpoint did not say; the reasoning's text is not kept. `scripts` holds the
arguments of each `execute` call of a code-mode run, each cut to 2000 bytes, so the file can carry
values a script wrote out.
For a task with `items`, a run also holds `items_expected`, `items_right`, `items_missing`,
`items_wrong` and `items_extra` (the key names, sorted and cut to 20 each) and the whole counts
`items_missing_count`, `items_wrong_count` and `items_extra_count`; all eight are null for a task
without `items`. A mode summary holds `items_expected` and `items_right`, the totals over its
runs, or null.

The command exits 0 when the benchmark ran, whatever the pass rates. It exits 1 when the endpoint
answered nothing (three runs in a row with no reply stop it), when the upstream cannot be used or
the results cannot be written, 2 on a usage or configuration error, and 3 when a mode named in
`--modes` cannot run because its runner is missing. The code modes need a runner (`make tools`);
a mode that was only a default is left out with a note.
