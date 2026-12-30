// Trusted runner program. The supervisor (Go) starts one fresh `deno run` process per script
// and this file is its main thread. The untrusted script runs in a Worker created with no
// permissions; everything that arrives from that Worker is untrusted data and is only shape-checked,
// size-capped and forwarded as text. Policy (which functions may be called, how many, how
// long) belongs to the supervisor, which re-checks every frame it receives.
//
// Channels:
//   stdin  (supervisor -> here)  newline-delimited JSON: one init line, then one "ret" line per call result.
//   stdout (here -> supervisor)  newline-delimited JSON frames, each carrying the per-execution nonce.
// The script can write to stdout too, so a frame is trusted only if it carries the nonce. The
// nonce is read from stdin before the Worker exists and is never sent to the Worker.
//
// Frame field order is deliberate: nonce and type first, script-controlled text last. A frame
// longer than the pipe's atomic write size could in theory be interleaved with script output;
// that can only corrupt a frame or replace its script-controlled tail, never add a frame.

interface Init {
  nonce: string;
  language: "typescript" | "javascript";
  code: string;
  functions: string[];
  limits: { wallMs: number; maxResultChars: number; maxLogChars: number; maxArgsChars: number };
}

const NAME_PATTERN = /^[a-z_][a-z0-9_]*$/;
const MAX_NAME_CHARS = 128;
const MAX_ERROR_CHARS = 4096;
const MAX_STACK_CHARS = 16384;
// If the supervisor disappears or fails to kill this process, exit anyway.
const SELF_DESTRUCT_GRACE_MS = 2000;

const encoder = new TextEncoder();
const decoder = new TextDecoder();

// ---- stdin ----------------------------------------------------------------------------------

const stdin = Deno.stdin.readable.getReader();
let inbox = "";
let scanFrom = 0;

async function readLine(): Promise<string | null> {
  for (;;) {
    const end = inbox.indexOf("\n", scanFrom);
    if (end >= 0) {
      const line = inbox.slice(0, end);
      inbox = inbox.slice(end + 1);
      scanFrom = 0;
      return line;
    }
    scanFrom = inbox.length;
    const { value, done } = await stdin.read();
    if (done) return null;
    inbox += decoder.decode(value, { stream: true });
  }
}

const initLine = await readLine();
if (initLine === null) Deno.exit(4);
const init: Init = JSON.parse(initLine);
const nonce = init.nonce;
const limits = init.limits;
for (const name of init.functions) {
  // The names are interpolated into the Worker's source, so refuse anything but a plain identifier.
  if (!NAME_PATTERN.test(name) || name.length > MAX_NAME_CHARS) Deno.exit(4);
}

// ---- stdout ---------------------------------------------------------------------------------

function send(frame: Record<string, unknown>): void {
  // A leading newline ends any partial line the script left on stdout, so a frame always starts a line.
  const bytes = encoder.encode("\n" + JSON.stringify({ n: nonce, ...frame }) + "\n");
  try {
    let offset = 0;
    while (offset < bytes.length) offset += Deno.stdout.writeSync(bytes.subarray(offset));
  } catch {
    Deno.exit(5); // the supervisor is gone or stdout was closed
  }
}

function finish(frame: Record<string, unknown>): never {
  send(frame);
  Deno.exit(0);
}

setTimeout(() => Deno.exit(3), limits.wallMs + SELF_DESTRUCT_GRACE_MS);

// ---- the Worker's source --------------------------------------------------------------------

// Runs inside the Worker before the script. It is flattened onto one line so the script's first
// line sits on physical line 1 and reported line numbers match the script's own.
function preamble(functions: string[]): string {
  const stubs = functions.map((name) => `const ${name} = (a) => __call(${JSON.stringify(name)}, a);`).join(" ");
  const text = `
const __post = self.postMessage.bind(self);
const __pending = new Map();
let __n = 0;
self.addEventListener("message", (e) => {
  const m = e.data;
  if (m && m.t === "ret" && __pending.has(m.id)) {
    const p = __pending.get(m.id);
    __pending.delete(m.id);
    if (m.ok) p.res(m.value); else p.rej(__callError(m));
  }
});
function __callError(m) {
  const e = new Error(m.error);
  if (typeof m.kind === "string") e.kind = m.kind;
  if (typeof m.retry === "string") e.retry = m.retry;
  if (Number.isSafeInteger(m.retryAfterMs)) e.retryAfterMs = m.retryAfterMs;
  return e;
}
function __text(x) {
  if (typeof x === "string") return x;
  if (x instanceof Error) return x.name + ": " + x.message;
  try { const s = JSON.stringify(x); return s === undefined ? String(x) : s; } catch { return String(x); }
}
function __emit(prefix, args) { __post({ t: "log", text: prefix + args.map(__text).join(" ") }); }
for (const k of Object.keys(console)) { if (typeof console[k] === "function") console[k] = (...a) => __emit("", a); }
console.warn = (...a) => __emit("[warn] ", a);
console.error = (...a) => __emit("[error] ", a);
console.assert = (c, ...a) => { if (!c) __emit("[error] Assertion failed: ", a); };
const __stop = () => { const m = "scripts cannot end the process; use return to finish"; __post({ t: "error", name: "Error", message: m, stack: "" }); throw new Error(m); };
try { Deno.exit = __stop; self.close = __stop; } catch {}
function __ser(v) {
  if (v === undefined) return "null";
  const s = JSON.stringify(v, (k, x) => typeof x === "bigint" ? String(x) : x);
  return s === undefined ? "null" : s;
}
function __call(name, args) {
  const site = new Error();
  return new Promise((res, rej) => {
    if (args === undefined) args = {};
    if (args === null || typeof args !== "object" || Array.isArray(args)) { rej(new TypeError(name + " takes one object argument")); return; }
    let text;
    try { text = JSON.stringify(args); } catch (e) { rej(new TypeError(name + ": arguments are not JSON-serializable: " + e.message)); return; }
    const id = ++__n;
    __pending.set(id, { res, rej: (e) => { e.stack = e.name + ": " + e.message + String.fromCharCode(10) + String(site.stack).split(String.fromCharCode(10)).slice(1).join(String.fromCharCode(10)); rej(e); } });
    __post({ t: "call", id, name, args: text });
  });
}
${stubs}
(async () => { try { const __r = await (async () => {`;
  return text.replace(/\n/g, " ");
}

const POSTAMBLE = `
})();
__post({ t: "done", value: __ser(__r) });
} catch (e) {
__post({ t: "error", name: String(e?.name ?? "Error"), message: String(e?.message ?? e), stack: String(e?.stack ?? "") });
} })();
`;

function toBase64(bytes: Uint8Array): string {
  let binary = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  return btoa(binary);
}

const pre = preamble(init.functions);
const source = pre + init.code + "\n" + POSTAMBLE;
const mime = init.language === "typescript" ? "application/typescript" : "application/javascript";
const workerURL = `data:${mime};base64,${toBase64(encoder.encode(source))}`;

// Deno stacks look like "at <anonymous> (data:...:LINE:COL)". Frames inside the preamble share
// physical line 1 with the script's first line and are skipped by column: columns count from 1, so
// the script's first character sits at pre.length + 1 and is the script's. A frame past the
// script's last line is in the closing text this program adds, and is not a place in the script.
const scriptLines = init.code.split("\n").length;

function lineFromStack(stack: string): number {
  for (const m of stack.matchAll(/data:[^\s)]*?:(\d+):(\d+)/g)) {
    const line = Number(m[1]);
    if (line === 1 && Number(m[2]) <= pre.length) continue;
    if (line <= scriptLines) return line;
  }
  return 0;
}

// ---- the Worker -----------------------------------------------------------------------------

let nextCall = 0;
const pendingCalls = new Map<number, number>(); // supervisor-assigned id -> the Worker's own id
let logChars = 0;
let worker: Worker;

function capped(value: unknown, max: number): string | null {
  return typeof value === "string" ? value.slice(0, max) : null;
}

function capErrorMessage(value: unknown): string {
  if (typeof value !== "string") return "";
  if (value.length <= MAX_ERROR_CHARS) return value;
  const marker = "...[cut]";
  let end = MAX_ERROR_CHARS - marker.length;
  const before = value.charCodeAt(end - 1);
  const after = value.charCodeAt(end);
  if (before >= 0xd800 && before <= 0xdbff && after >= 0xdc00 && after <= 0xdfff) {
    end--;
  }
  return value.slice(0, end) + marker;
}

function onWorkerMessage(m: any): void {
  if (m === null || typeof m !== "object") return;
  switch (m.t) {
    case "log": {
      const text = capped(m.text, limits.maxLogChars);
      // Keep sending until the log budget is crossed once; the supervisor does the exact accounting.
      if (text === null || logChars > limits.maxLogChars) return;
      logChars += text.length + 1;
      send({ t: "log", x: text });
      return;
    }
    case "call": {
      const name = capped(m.name, MAX_NAME_CHARS);
      const args = capped(m.args, limits.maxArgsChars + 1);
      if (!Number.isSafeInteger(m.id) || name === null || args === null) return;
      const id = ++nextCall;
      pendingCalls.set(id, m.id);
      const tooLarge = args.length > limits.maxArgsChars;
      send({ t: "call", id, name, big: tooLarge, args: tooLarge ? "" : args });
      return;
    }
    case "done": {
      const result = capped(m.value, limits.maxResultChars + 1);
      if (result === null) return;
      const cut = result.length > limits.maxResultChars;
      finish({ t: "done", cut, result: cut ? result.slice(0, limits.maxResultChars) : result });
      return;
    }
    case "error": {
      const stack = capped(m.stack, MAX_STACK_CHARS) ?? "";
      finish({
        t: "error",
        line: lineFromStack(stack),
        etype: capped(m.name, MAX_NAME_CHARS) ?? "Error",
        message: capErrorMessage(m.message),
      });
      return;
    }
  }
}

function onWorkerError(ev: ErrorEvent): void {
  ev.preventDefault();
  // Syntax errors arrive here. Deno's message embeds the whole data: URL; strip it and read the
  // line from the code frame ("  3 | ...").
  const message = String(ev.message).replace(/\n\s*at data:\S*/g, "");
  const frameLine = message.match(/^\s*(\d+) \|/m);
  const type = message.match(/^(?:Uncaught \([^)]*\) )?(\w*Error)/);
  finish({
    t: "error",
    line: frameLine ? Number(frameLine[1]) : 0,
    etype: type ? type[1] : "WorkerError",
    message: capErrorMessage(message),
  });
}

try {
  worker = new Worker(workerURL, { type: "module", deno: { permissions: "none" } } as WorkerOptions);
} catch (e) {
  finish({ t: "error", line: 0, etype: (e as Error).name, message: capErrorMessage(String((e as Error).message)) });
}
worker.onmessage = (ev: MessageEvent) => onWorkerMessage(ev.data);
worker.onerror = onWorkerError;
worker.onmessageerror = () => finish({ t: "error", line: 0, etype: "MessageError", message: "the script sent a message that cannot be read" });

send({ t: "ready" });

// ---- call results from the supervisor -------------------------------------------------------

for (;;) {
  const line = await readLine();
  if (line === null) Deno.exit(6); // stdin closed: the supervisor is gone
  const m = JSON.parse(line);
  const workerId = pendingCalls.get(m.id);
  if (m.t !== "ret" || workerId === undefined) continue;
  pendingCalls.delete(m.id);
  // kind, retry and retryAfterMs are optional: an older supervisor does not send them.
  worker.postMessage({
    t: "ret", id: workerId, ok: m.ok === true, value: m.value, error: String(m.error ?? ""),
    kind: capped(m.kind, MAX_NAME_CHARS) ?? undefined, retry: capped(m.retry, MAX_NAME_CHARS) ?? undefined,
    retryAfterMs: Number.isSafeInteger(m.retryAfterMs) ? m.retryAfterMs : undefined,
  });
}
