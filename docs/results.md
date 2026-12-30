# Measured results

With 370 tools, the two larger local models read far fewer input tokens and finished sooner
with Pneumatube. Codex and the 9B model took longer. **With 30 tools, direct calls used fewer
input tokens and took less time for the three local models and Codex.**

In Antigravity CLI, Pneumatube took longer at both tool counts with all four selections.
The Helium High times at 30 tools both round to 23 seconds. Pneumatube generated more
output tokens in all seven comparisons with complete counts. At both counts it used
fewer input tokens with Gemini 4 Neon High and more with Helium High and Hydrogen High.
It also used more with Carbon High at 30 tools. At 370 tools with Carbon High, the CLI
omitted token counts for one Pneumatube question.

In Claude Code with native tool search off, Pneumatube took longer at both tool counts
for all three models. For each model, the client estimated higher costs at 30 tools and
lower costs at 370. At 370 tools, Opus went from 30 to 29 right. The comparison applies
to that configuration. Actual charges were unmeasured.

Every test used 30 distinct questions about made-up test records on a fake MCP server.
The questions were written separately and were not used while improving Pneumatube.
Each question ran once per setup.

The measurements cover a pre-release build of Pneumatube v1.
Pneumatube later changed how it handles concurrent calls and failures. The effect of
those changes on these results is unknown. Times are rounded to the nearest second.

## Local models

These pre-release v1 measurements were taken on December 27, 2026. One Nvidia RTX 3090
(24 GB) ran the two larger models and one RTX 4070 Ti (12 GB) ran the smallest.
The first table compares direct calls with Pneumatube using Python. TypeScript
results appear in the next table.

| Model | Tools | Way of asking | Right | Input tokens | Seconds |
|---|---|---|---|---|---|
| Gemma 4 31B | 30 | direct | 26 of 30 | 7,651 | 12 |
| | 30 | Pneumatube | 30 of 30 | 11,913 | 27 |
| | 370 | direct | 27 of 30 | 166,210 | 62 |
| | 370 | **Pneumatube** | **29 of 30** | **10,991** | **25** |
| Muse Glimmer 1.5 30B | 30 | direct | 30 of 30 | 12,273 | 17 |
| | 30 | Pneumatube | 30 of 30 | 15,051 | 30 |
| | 370 | direct | 30 of 30 | 190,916 | 52 |
| | 370 | **Pneumatube** | **30 of 30** | **16,748** | **32** |
| Qwen 3.5 9B | 30 | direct | 13 of 30 | 9,273 | 3 |
| | 30 | Pneumatube | 14 of 30 | 17,893 | 13 |
| | 370 | direct | 0 of 30 | 28,949 | 6 |
| | 370 | Pneumatube | 14 of 30 | 19,078 | 12 |

Tokens and seconds are averages for one question, over all its model calls.

- **With 370 tools and Pneumatube**, Gemma used 93% fewer input tokens and Muse Glimmer used
  91% fewer. Both finished sooner. Gemma got 29 of 30 right with Pneumatube and 27 of 30
  with direct calls. Muse Glimmer got all 30 right both ways.
- **With 30 tools**, direct calls used fewer input tokens and took less time for all three
  local models.
- **The 9B model got about half the questions right at best either way.** Direct calling scored zero
  with 370 tools because the tool descriptions did not fit its 16,384-token window. Try a small
  model on your own questions first.
- **Start with Python for a local model:** set `default_language: python` in the
  [configuration](configuration.md). Over both tool counts, Python and TypeScript got 28 and 24
  right of 60 on the 9B model, 59 and 57 on Gemma, and 60 each on Muse Glimmer.

### Pneumatube with TypeScript

| Model | Tools | Right | Mean input tokens | Mean seconds |
|---|---|---|---|---|
| Gemma 4 31B | 30 | 28 of 30 | 10,332 | 22 |
| | 370 | 29 of 30 | 10,479 | 22 |
| Muse Glimmer 1.5 30B | 30 | 30 of 30 | 14,989 | 28 |
| | 370 | 30 of 30 | 17,106 | 30 |
| Qwen 3.5 9B | 30 | 13 of 30 | 30,546 | 19 |
| | 370 | 11 of 30 | 35,703 | 23 |

## Codex

These pre-release v1 measurements were taken on December 27, 2026, with GPT-6.2 Sol at
medium effort in Codex 0.180.0-alpha.5.1 without its shell.

| Tools | Way of asking | Right | Input tokens | of which cached | Seconds |
|---|---|---|---|---|---|
| 30 | direct | 30 of 30 | 56,447 | 51,997 | 12 |
| 30 | Pneumatube | 30 of 30 | 66,330 | 62,104 | 18 |
| 370 | direct | 29 of 30 | 118,812 | 106,526 | 16 |
| 370 | Pneumatube | 30 of 30 | 63,318 | 59,030 | 18 |

**This does not show a saving in ordinary use.** Codex can already run scripts over its tools and
normally loads tool definitions selectively. This setup sends the whole list, so direct
calls in an ordinary Codex session may use fewer input tokens than the table shows.

## Claude Code

The December 29, 2026 runs used Claude Code 2.1.358 with native tool search off. The
results apply to that configuration. Each setup ran the same 30 synthetic questions
once. The results exclude 18 practice attempts. Host load varied during the test.

Token counts and seconds are means per question. Tool calls and estimated cost are
totals for all 30 questions. The costs are Claude Code's estimates in US dollars.
Actual charges were unmeasured. Input totals include cached tokens and do not explain
the cost estimates on their own.

| Model | Tools | Way of asking | Right | Mean input tokens | Mean output tokens | Mean seconds | Total tool calls | Estimated cost |
|---|---|---|---|---|---|---|---|---|
| Claude Sonnet 5.6 | 30 | direct | 30 of 30 | 18,169 | 266 | 5 | 109 | $0.2979 |
|  | 30 | Pneumatube | 30 of 30 | 18,669 | 496 | 8 | 124 | $0.5448 |
|  | 370 | direct | 30 of 30 | 264,512 | 270 | 5 | 110 | $1.2675 |
|  | 370 | Pneumatube | 30 of 30 | 18,725 | 499 | 9 | 124 | $0.5517 |
| Claude Haiku 5.5 | 30 | direct | 21 of 30 | 18,979 | 344 | 5 | 113 | $0.0196 |
|  | 30 | Pneumatube | 20 of 30 | 22,189 | 678 | 9 | 154 | $0.0350 |
|  | 370 | direct | 16 of 30 | 271,228 | 350 | 5 | 114 | $0.1065 |
|  | 370 | Pneumatube | 20 of 30 | 21,882 | 649 | 8 | 147 | $0.0342 |
| Claude Opus 5.6 | 30 | direct | 29 of 30 | 18,683 | 300 | 5 | 121 | $0.6384 |
|  | 30 | Pneumatube | 29 of 30 | 12,837 | 474 | 7 | 114 | $1.0923 |
|  | 370 | direct | 30 of 30 | 268,997 | 313 | 5 | 128 | $2.6163 |
|  | 370 | Pneumatube | 29 of 30 | 12,761 | 463 | 7 | 111 | $1.0692 |

At 30 tools, direct calls took less time and had a lower cost estimate for all three
models. At 370 tools, Pneumatube used fewer input tokens and had a lower cost estimate
for all three models, with longer mean times. Opus got 30 of 30 right with direct calls
and 29 of 30 with Pneumatube. Claude scores follow the scoring rule set before the runs.

A later diagnostic stripped Markdown fences, inline backticks and bold markers. For
five of the 46 misses, including the Opus miss at 370 tools, the resulting text matched
the first rule the answer had failed. Other rules could still fail. The reported
scores stayed the same.

## Antigravity CLI

The runs used Antigravity CLI 1.6.4. The CLI reported the selected model name.
The backend model identity was unreported.
The experiment used a private subscription harness outside the public package.

The same tool restriction applied to every selection, with direct calls and Pneumatube.

> Use only the fake MCP server and its tool schemas. Use the file viewer to read individual schemas if needed. Do not run terminal commands or use other tools.

Each of the 30 distinct questions ran once per setup. A tool attempt refused by the
restriction counted as a failed question, even if the final reply looked right.

### Gemini 4 Neon High

The December 28, 2026 runs used the CLI selection `gemini-4-neon-high`.

| Tools | Way of asking | Right | Mean input tokens | Mean output tokens | Mean seconds | Refusals | Total tool calls |
|---|---|---|---|---|---|---|---|
| 30 | direct | 29 of 30 | 83,415 | 1,833 | 35 | 1 | 224 |
| 30 | Pneumatube | 30 of 30 | 80,351 | 2,330 | 37 | 0 | 182 |
| 370 | direct | 28 of 30 | 94,974 | 1,971 | 37 | 2 | 234 |
| 370 | Pneumatube | 30 of 30 | 90,635 | 2,691 | 42 | 0 | 245 |

### Gemini 4 Carbon High

The December 28 and 29, 2026 UTC runs used the CLI selection `gemini-4-carbon-high`.

| Tools | Way of asking | Right | Mean input tokens | Mean output tokens | Mean seconds | Refusals | Client errors | Total tool calls |
|---|---|---|---|---|---|---|---|---|
| 30 | direct | 28 of 30 | 89,584 | 3,142 | 66 | 2 | 0 | 318 |
| 30 | Pneumatube | 30 of 30 | 94,374 | 7,032 | 95 | 0 | 0 | 241 |
| 370 | direct | 27 of 30 | 106,185 | 3,788 | 71 | 3 | 0 | 408 |
| 370 | Pneumatube | 29 of 30 | Unavailable | Unavailable | 106 | 0 | 1 | 290 |

At 370 tools, one Pneumatube question failed with a client error. The CLI returned
token counts for 29 of the 30 questions, so the token averages are unavailable.

### Gemini Helium High

The December 29, 2026 UTC runs used the CLI selection `gemini-helium-high`.

| Tools | Way of asking | Right | Mean input tokens | Mean output tokens | Mean seconds | Refusals | Client errors | Total tool calls |
|---|---|---|---|---|---|---|---|---|
| 30 | direct | 30 of 30 | 88,431 | 1,772 | 23 | 0 | 0 | 278 |
| 30 | Pneumatube | 30 of 30 | 92,767 | 1,941 | 23 | 0 | 0 | 203 |
| 370 | direct | 30 of 30 | 100,404 | 1,720 | 23 | 0 | 0 | 266 |
| 370 | Pneumatube | 30 of 30 | 108,970 | 2,295 | 28 | 0 | 0 | 308 |

At 30 tools, the mean was 22.56 seconds for direct calls and 23.28 seconds for Pneumatube.
Both round to 23 seconds.

### Gemini 4 Hydrogen High

The December 29, 2026 UTC runs used the CLI selection `gemini-4-hydrogen-high`.

| Tools | Way of asking | Right | Mean input tokens | Mean output tokens | Mean seconds | Refusals | Client errors | Total tool calls |
|---|---|---|---|---|---|---|---|---|
| 30 | direct | 30 of 30 | 84,170 | 1,368 | 21 | 0 | 0 | 188 |
| 30 | Pneumatube | 30 of 30 | 99,193 | 1,919 | 25 | 0 | 0 | 192 |
| 370 | direct | 30 of 30 | 94,936 | 1,457 | 21 | 0 | 0 | 202 |
| 370 | Pneumatube | 30 of 30 | 110,304 | 2,053 | 27 | 0 | 0 | 264 |

Pneumatube used more input and output tokens and took longer at both tool counts.

Mean times include all 30 questions per setup, including failures. Times include client
startup and setup. Where all 30 token counts are available, the means include failed
questions. Input includes cache reads. The CLI reports the output counts. Cost was unmeasured.

The harness counted allowed MCP requests from the client to the test server across all
30 questions, including failures. The total excludes schema views, refused attempts, and
calls made inside scripts.

## Which questions did each approach get right?

At each tool count, the table matches each direct result with the Pneumatube result for
the same question. It leaves out questions both approaches got right or both missed.
The 30- and 370-tool runs used the same 30 questions. The table uses the Python runs
for local models and the corrected scores for Codex.

| Model or client | Only direct, 30 tools | Only Pneumatube, 30 tools | Only direct, 370 tools | Only Pneumatube, 370 tools |
|---|---:|---:|---:|---:|
| Gemma 4 31B | 0 | 4 | 1 | 3 |
| Muse Glimmer 1.5 30B | 0 | 0 | 0 | 0 |
| Qwen 3.5 9B | 4 | 5 | 0 | 14 |
| GPT-6.2 Sol in Codex | 0 | 0 | 0 | 1 |
| Claude Sonnet 5.6 in Claude Code | 0 | 0 | 0 | 0 |
| Claude Haiku 5.5 in Claude Code | 3 | 2 | 1 | 5 |
| Claude Opus 5.6 in Claude Code | 1 | 1 | 1 | 0 |
| Antigravity CLI (Gemini 4 Neon High selected) | 0 | 1 | 0 | 2 |
| Antigravity CLI (Gemini 4 Carbon High selected) | 0 | 2 | 0 | 2 |
| Antigravity CLI (Gemini Helium High selected) | 0 | 0 | 0 | 0 |
| Antigravity CLI (Gemini 4 Hydrogen High selected) | 0 | 0 | 0 | 0 |

With Neon High and Carbon High selected, all direct misses came from refused tool attempts.
There were three with Neon High and five with Carbon High. With Carbon High at 370 tools,
both approaches missed the same question. The direct call was refused, and the Pneumatube
run had the client error.

## Limits

- The questions cover short lookups, lists and chains of linked test records.
- One run per setup cannot tell a small difference in scores from chance.
- Results depend on the model, its settings, the tools and the context window.
- Exact local model quantizations and hosted backend snapshots are unavailable.
- A scoring correction after the Codex runs added three correct answers to each Codex
  row. Local model scores stayed the same. Claude used the corrected rule from the
  start. A regex can match the original answer or the trimmed contents of one
  multiline Markdown code fence that encloses the whole answer. Inline backticks
  and bold markers remain part of the text checked.

To measure your own model and tools, see [Benchmarking](benchmarking.md).
