# Context payload savings

`pneumatube savings [--bytes-per-token 4] [--price-per-million-tokens p] execute.jsonl`
reads the structured JSON logs produced by the server and writes a version 1
JSON report to stdout. The report joins `script` and `call` rows by the pair of
`profile` and `request_id`. Other structured log rows are ignored. A row that is
not a JSON object, such as the plain startup line or a blank line that a
container log collector merges into the stream, is skipped and counted in
`skipped_rows`, so the output of `kubectl logs` or `docker logs` can be passed
as it is. A row that starts as a JSON object and does not parse fails the input,
as does an input with no structured row at all.

Each run reports identified successful upstream value bytes, the script's
returned value bytes, its expected and observed call counts, and evidence
issues. `delta_bytes` equals upstream value bytes minus returned value bytes.
It can be negative. `estimated_delta_tokens` divides that signed delta by
the chosen bytes-per-token ratio, which must be finite and positive.
The ratio defaults to four.

With `--price-per-million-tokens`, the price of a million input tokens for the
model in use, each run and profile also reports `estimated_delta_cost`: the
token estimate times that price, in the price's currency. The price must be
finite and not negative. Without the flag the cost fields and
`price_per_million_tokens` are null.

Bytes per token depend on the model's tokenizer and the payload format.
Dense JSON can take more tokens per byte than English prose. To calibrate,
compare the prompt tokens your endpoint reports before and after adding a
tool result of known size, and pass the ratio with `--bytes-per-token`.

Only a successful script with all call rows present, all calls successful
and identified by an origin, and no truncation or conflicting rows contributes
to profile totals. A complete zero-call run is valid and can have a negative
delta. Incomplete runs retain observed byte counts and have null savings
fields. A profile reports how many runs were included and excluded. A
profile's totals are null when it has no eligible runs.

Identical duplicate rows are counted once and reported in `duplicate_rows`.
Conflicting script rows or reused call origins make that run incomplete.
Missing script rows and missing calls remain visible as evidence issues.
Repeated calls with distinct origins each contribute their measured bytes.
Runs and profiles are sorted by name and request ID for stable output.

The measurement covers serialized JSON value payloads from successful nested
calls and the final returned value. It excludes tool definitions, scripts,
arguments, error messages, logs, and protocol wrappers. The token and cost
fields are estimates from the byte difference. They carry no provider usage
claim.

The report compares the upstream payload a script read with the value it returned.
A script that fetches the same list twice counts both reads. A direct caller
might ask for a shorter result, and the byte difference excludes the cost of
finding tools and repairing scripts. Use `pneumatube bench` to compare both
ways of calling tools on your own tasks using the endpoint's token counts.
Input debug payloads are ignored and never copied into the report.

The input is a regular file up to 16 MiB, with at most 100,000 rows and 10,000
runs. Each JSON row is at most 1 MiB. A malformed or oversized input fails
with no report. File and command failures exit 1, usage errors exit 2, and a
report with incomplete evidence exits 0 so consumers can inspect its issues.

## Value accounting

`pneumatube savings [--output-price-per-million-tokens p]` also estimates savings from the
sizes and rounds logged for each script (see "Measuring value" in [observability](observability.md)).
The accounting fields are `code_bytes` (the size of the script the model wrote), `upstream_value_bytes`,
`call_bytes` (the size each call returned, in the order the calls started, 0 for a failed call),
`call_rounds` (the round each call belongs to; calls that overlapped share one) and `rounds` (how
many rounds the script made), `calls_omitted`, `warnings` and `error_kind`. A script that made
more than 200 calls logs `call_bytes_cut` in place of the per-call sizes and rounds, and keeps
`rounds`.

The report derives each run's and profile's `value` object from those fields.
A run has `value: null` when the script row is absent, lacks `code_bytes` or conflicts with another row.

- `withheld_bytes`: upstream bytes minus returned bytes, not below zero. It differs from
  `delta_bytes` in being floored at zero and in counting the sizes the script row carries, not the
  call rows, so it needs no complete set of call rows.
- `rounds` and `rounds_assumed_serial`: the groups of calls plain tool calling would have needed;
  calls that overlapped share one. If the log line lacks round counts, the report assumes one
  round per call and sets `rounds_assumed_serial`. This assumption favors the savings estimate.
- `compounded_bytes`: the estimate that counts every later round's re-read of each result, the sum
  of each call's bytes times the rounds from its own to the end (inclusive of the round that writes
  the answer), minus the returned bytes, not below zero. It is null when the sizes were cut. The
  script code is counted once as overhead and is not compounded, so the net compounded figure is
  generous.
- `model_turns_avoided`: rounds minus one for a script that returned a value, gross. At profile
  level, `net_model_turns` takes off a turn for each failed run; the log carries no search or
  describe calls, so it leaves discovery out.
- `code_bytes` and `estimated_code_tokens`: what the model spent writing scripts.
- At profile level, `estimated_net_tokens_unweighted` and
  `estimated_net_compounded_tokens_unweighted`: withheld (or compounded) tokens of the scripts that
  returned a value minus the tokens of every script's code, failed ones included. They count an
  output token as one input token, which flatters the saving. `estimated_net_cost` and
  `estimated_net_compounded_cost` price the two sides apart and are the fair figures; they need both
  prices.

Savings are input tokens the model did not read and code is output tokens it wrote, so
`--price-per-million-tokens` prices the saving and `--output-price-per-million-tokens` prices the
code, and the net costs need both. The log carries no reply sizes and no search or describe
replies, so this report's net figure subtracts script code only; the metrics endpoint subtracts
the rest. Both ratios and the counterfactual assumptions are explained in "Measuring value".
