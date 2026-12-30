// The measured results shown on the page. Source: docs/results.md.
// To add a client or model, add an entry to `models`; the page builds its button and bars from it.
// `runs` holds one entry per number of connected tools, shown in this order.
// Tokens and seconds are averages for one question. A `note` appears above the bars.
window.PNEUMATUBE_RESULTS = {
  questions: 30,
  models: [
    {
      name: 'Gemma 4 31B',
      setup: 'Pre-release v1 measurement on December 27, 2026. Local model on one RTX 3090 (24 GB). Scripts in Python.',
      runs: [
        { tools: 370, direct: { tokens: 166210, seconds: 62, right: 27 }, pneumatube: { tokens: 10991, seconds: 25, right: 29 } },
        { tools: 30, direct: { tokens: 7651, seconds: 12, right: 26 }, pneumatube: { tokens: 11913, seconds: 27, right: 30 } },
      ],
    },
    {
      name: 'Muse Glimmer 1.5 30B',
      setup: 'Pre-release v1 measurement on December 27, 2026. Local model on one RTX 3090 (24 GB). Scripts in Python.',
      runs: [
        { tools: 370, direct: { tokens: 190916, seconds: 52, right: 30 }, pneumatube: { tokens: 16748, seconds: 32, right: 30 } },
        { tools: 30, direct: { tokens: 12273, seconds: 17, right: 30 }, pneumatube: { tokens: 15051, seconds: 30, right: 30 } },
      ],
    },
    {
      name: 'Qwen 3.5 9B',
      setup: 'Pre-release v1 measurement on December 27, 2026. Local model on one RTX 4070 Ti (12 GB). Scripts in Python.',
      note: 'This model got at most 14 of 30 questions right in these tests. Direct calling scored zero with 370 tools because the tool descriptions did not fit its 16,384-token window.',
      runs: [
        { tools: 370, direct: { tokens: 28949, seconds: 6, right: 0 }, pneumatube: { tokens: 19078, seconds: 12, right: 14 } },
        { tools: 30, direct: { tokens: 9273, seconds: 3, right: 13 }, pneumatube: { tokens: 17893, seconds: 13, right: 14 } },
      ],
    },
    {
      name: 'GPT-6.2 Sol in Codex',
      setup: 'Pre-release v1 measurement on December 27, 2026. Medium effort, Codex 0.180.0-alpha.5.1 without its shell.',
      note: 'This does not show a saving in ordinary use. Codex can already run scripts over its tools, and this bare setup loads the whole list of 370 tools, which Codex does not normally do. Most input tokens here were cached.',
      runs: [
        { tools: 370, direct: { tokens: 118812, seconds: 16, right: 29 }, pneumatube: { tokens: 63318, seconds: 18, right: 30 } },
        { tools: 30, direct: { tokens: 56447, seconds: 12, right: 30 }, pneumatube: { tokens: 66330, seconds: 18, right: 30 } },
      ],
    },
    {
      name: 'Claude Sonnet 5.6 in Claude Code',
      setup: 'Measured on December 29, 2026, in Claude Code 2.1.358 with native tool search off. Input includes cached tokens.',
      note: 'In this configuration, Pneumatube took longer and the client estimated lower cost at 370 tools. At 30 tools, direct calls were faster and had a lower cost estimate. Actual charges were unmeasured.',
      runs: [
        { tools: 370, direct: { tokens: 264512, seconds: 5, right: 30 }, pneumatube: { tokens: 18725, seconds: 9, right: 30 } },
        { tools: 30, direct: { tokens: 18169, seconds: 5, right: 30 }, pneumatube: { tokens: 18669, seconds: 8, right: 30 } },
      ],
    },
    {
      name: 'Claude Haiku 5.5 in Claude Code',
      setup: 'Measured on December 29, 2026, in Claude Code 2.1.358 with native tool search off. Input includes cached tokens.',
      note: 'In this configuration, Pneumatube took longer and the client estimated lower cost at 370 tools. At 30 tools, direct calls were faster and had a lower cost estimate. Actual charges were unmeasured.',
      runs: [
        { tools: 370, direct: { tokens: 271228, seconds: 5, right: 16 }, pneumatube: { tokens: 21882, seconds: 8, right: 20 } },
        { tools: 30, direct: { tokens: 18979, seconds: 5, right: 21 }, pneumatube: { tokens: 22189, seconds: 9, right: 20 } },
      ],
    },
    {
      name: 'Claude Opus 5.6 in Claude Code',
      setup: 'Measured on December 29, 2026, in Claude Code 2.1.358 with native tool search off. Input includes cached tokens.',
      note: 'In this configuration, Pneumatube took longer and the client estimated lower cost at 370 tools. Opus went from 30 to 29 right. At 30 tools, direct calls were faster and had a lower cost estimate. Actual charges were unmeasured.',
      runs: [
        { tools: 370, direct: { tokens: 268997, seconds: 5, right: 30 }, pneumatube: { tokens: 12761, seconds: 7, right: 29 } },
        { tools: 30, direct: { tokens: 18683, seconds: 5, right: 29 }, pneumatube: { tokens: 12837, seconds: 7, right: 29 } },
      ],
    },
    {
      name: 'Antigravity CLI (Gemini 4 Neon High selected)',
      setup: 'Measured on December 28, 2026, in Antigravity CLI 1.6.4. Backend model identity was unreported.',
      note: 'This run used an experimental subscription harness outside the public package. Input includes cache reads. Time includes client startup and setup. At both tool counts, Pneumatube used fewer input tokens and generated more output tokens. Three direct questions failed because tool attempts were refused. The full results include output tokens and refusal counts.',
      runs: [
        { tools: 370, direct: { tokens: 94974, seconds: 37, right: 28 }, pneumatube: { tokens: 90635, seconds: 42, right: 30 } },
        { tools: 30, direct: { tokens: 83415, seconds: 35, right: 29 }, pneumatube: { tokens: 80351, seconds: 37, right: 30 } },
      ],
    },
    {
      name: 'Antigravity CLI (Gemini 4 Carbon High selected)',
      setup: 'Measured on December 28 and 29, 2026 UTC, in Antigravity CLI 1.6.4. Backend model identity was unreported.',
      note: 'This run used an experimental subscription harness outside the public package. Input includes cache reads. Time includes client startup and setup. At 30 tools, Pneumatube used more input tokens and generated more output tokens. At 370 tools one Pneumatube question failed with a client error. It counts in the score and time. The CLI returned token counts for 29 of the 30 questions, so the token averages are unavailable. All five direct misses across the two tool counts came from refused tool attempts.',
      runs: [
        { tools: 370, direct: { tokens: 106185, seconds: 71, right: 27 }, pneumatube: { tokens: null, seconds: 106, right: 29 } },
        { tools: 30, direct: { tokens: 89584, seconds: 66, right: 28 }, pneumatube: { tokens: 94374, seconds: 95, right: 30 } },
      ],
    },
    {
      name: 'Antigravity CLI (Gemini Helium High selected)',
      setup: 'Measured on December 29, 2026 UTC, in Antigravity CLI 1.6.4. Backend model identity was unreported.',
      note: 'This run used an experimental subscription harness outside the public package. Input includes cache reads. Time includes client startup and setup. Pneumatube used more input tokens and generated more output tokens at both tool counts. At 30 tools, the means were 22.56 seconds for direct calls and 23.28 seconds for Pneumatube. Both round to 23 seconds.',
      runs: [
        { tools: 370, direct: { tokens: 100404, seconds: 23, right: 30 }, pneumatube: { tokens: 108970, seconds: 28, right: 30 } },
        { tools: 30, direct: { tokens: 88431, seconds: 23, right: 30 }, pneumatube: { tokens: 92767, seconds: 23, right: 30 } },
      ],
    },
    {
      name: 'Antigravity CLI (Gemini 4 Hydrogen High selected)',
      setup: 'Measured on December 29, 2026 UTC, in Antigravity CLI 1.6.4. Backend model identity was unreported.',
      note: 'This run used an experimental subscription harness outside the public package. Input includes cache reads. Time includes client startup and setup. Pneumatube used more input tokens and generated more output tokens at both tool counts.',
      runs: [
        { tools: 370, direct: { tokens: 94936, seconds: 21, right: 30 }, pneumatube: { tokens: 110304, seconds: 27, right: 30 } },
        { tools: 30, direct: { tokens: 84170, seconds: 21, right: 30 }, pneumatube: { tokens: 99193, seconds: 25, right: 30 } },
      ],
    },
  ],
};
