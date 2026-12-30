"""Trusted runner program for Python scripts.

The supervisor (Go) starts one fresh `python runner.py` process per script, and this file is its
main program. The untrusted script runs in Monty, an interpreter that lives in a separate worker
process and reaches the outside only through the functions this program hands it. Everything
that comes back from the script is untrusted data: it is size-capped, serialized here and
forwarded as text. Policy (which functions may be called, how many, how long) belongs to the
supervisor, which re-checks every frame it receives.

Channels, the same as the Deno runner's:
  stdin  (supervisor -> here)  newline-delimited JSON: one init line, then one "ret" line per call result.
  stdout (here -> supervisor)  newline-delimited JSON frames, each carrying the per-execution nonce.

Monty's worker has its own pipes to this process and never receives this process's stdout or
stdin, and the script has no file, descriptor or os.write to reach them with. The nonce stays
anyway, so that the frame protocol does not depend on that.

Script contract: tools are bare async functions called with keyword arguments; the script is a
sequence of statements with top-level await; the result is the value of the final expression
(a top-level `return` also works); print() goes to the logs.
"""

from __future__ import annotations

import asyncio
import builtins
import datetime
import json
import os
import re
import sys
import threading
from collections.abc import Callable
from typing import Any, NoReturn

import pydantic_monty as monty

NAME_PATTERN = re.compile(r"^[a-z_][a-z0-9_]*$")
MAX_NAME_CHARS = 128
MAX_ERROR_CHARS = 4096
# The helper a script calls to read a failed call's kind and retry answer. Monty gives a host
# exception no attributes and lets a script subclass none of the builtin exceptions, so the answer
# is looked up by the exception's message instead. The catalogue reserves the name.
CALL_ERROR_INFO = "call_error_info"
# How many distinct failure messages the runner remembers answers for. A script is held to its call
# limit, which is far below this; the bound only stops a runner that was given a huge limit.
MAX_REMEMBERED_FAILURES = 4096

# Exit codes. They match the Deno runner's so that the supervisor's debug log reads the same.
EXIT_SELF_DESTRUCT = 3  # the supervisor never ended this process
EXIT_BAD_INIT = 4  # the first line was missing or not what the supervisor sends
EXIT_STDOUT_GONE = 5  # the supervisor closed stdout
EXIT_STDIN_CLOSED = 6  # the supervisor went away
EXIT_INTERNAL = 7  # a bug in this program

# If the supervisor disappears or fails to kill this process, exit anyway.
SELF_DESTRUCT_GRACE_S = 2.0

# Monty's own limits are the second layer: the supervisor's wall deadline is the real one, and it
# also covers the time a script spends waiting on a tool, which Monty's clock does not count.
# Monty's execution limit sits this far behind it so that the supervisor reports the timeout.
MONTY_TIME_GRACE_S = 1.0
# Calls to tools, name lookups, sleeps and future resolutions each use one suspension. A script
# at its call limit still has this much room before Monty ends it.
MONTY_SUSPENSIONS_PER_CALL = 2
MONTY_SUSPENSION_SLACK = 200
# Function depth. This is Monty's own default, named here so that it is a decision and not an
# accident; a script that recurses deeper ends with a RecursionError.
MONTY_MAX_RECURSION_DEPTH = 1000

# Error types this program reports itself. They match the supervisor's names in types.go.
ERR_UNSUPPORTED = "unsupported_feature"
ERR_INVALID_RESULT = "invalid_result"
ERR_RUNNER_DIED = "runner_died"

# Where Monty names an unsupported construct, how to say it and what to write instead.
# (substring of Monty's message, what is unsupported, rewrite)
NOT_IMPLEMENTED_REWRITES: tuple[tuple[str, str, str], ...] = (
    (
        "yield",
        "generators and `yield` are not supported",
        "build a list and return it, or use a list comprehension",
    ),
    (
        "'del' statement",
        "the `del` statement is not supported",
        "use list.pop(index) or dict.pop(key), or build a new container without the item",
    ),
    (
        "gather() does not yet support keyword arguments",
        "asyncio.gather with keyword arguments such as return_exceptions=True is not supported",
        "wrap each call in a small async function that catches its own exception, and gather those",
    ),
)
NOT_ITERATOR_MESSAGE = "'list' object is not an iterator"
NOT_ITERATOR_REWRITE = (
    "generator expressions are evaluated as lists in this sandbox, so rewrite it as "
    "next(iter(...)) or index the list"
)

_MISSING_NAME = re.compile(r"^name '(\w+)' is not defined$")
_MISSING_MODULE = re.compile(r"^No module named '([\w.]+)'$")
_MISSING_ATTRIBUTE = re.compile(r"^module '(\w+)' has no attribute '(\w+)'$")
_NOT_SUPPORTED_PHRASE = re.compile(r"does not (?:yet )?support (.+)$")


def json_default(value: object) -> object:
    """Convert the Python values JSON has no spelling for, or refuse them with a repair hint.

    Tuples become lists (the json module does that itself). Sets and frozensets become sorted
    lists. datetime, date and time become ISO 8601 strings, as a JavaScript Date does. bytes,
    timedelta and anything else raise TypeError, because any choice would be a guess.
    """
    if isinstance(value, set | frozenset):
        items = list(value)
        try:
            return sorted(items)
        except TypeError:
            return sorted(items, key=repr)
    if isinstance(value, datetime.datetime | datetime.date | datetime.time):
        return value.isoformat()
    if isinstance(value, bytes | bytearray):
        raise TypeError("bytes values cannot be sent as JSON; call .decode() on them first")
    if isinstance(value, datetime.timedelta):
        raise TypeError("timedelta values cannot be sent as JSON; use .total_seconds()")
    raise TypeError(f"a value of type {type(value).__name__} cannot be sent as JSON")


def make_encoder() -> json.JSONEncoder:
    """A compact encoder that refuses NaN and infinity, which JSON cannot represent."""
    return json.JSONEncoder(
        default=json_default, allow_nan=False, ensure_ascii=False, separators=(",", ":")
    )


def encode_json(value: object) -> str:
    """Serialize value for a tool call. Raises TypeError or ValueError for an unusable value."""
    return make_encoder().encode(value)


def encode_capped(value: object, max_bytes: int) -> tuple[str, bool]:
    """Serialize value, stopping once the text is longer than max_bytes UTF-8 bytes.

    Returns the text and whether it was cut. A cut text is a prefix of the serialization, which
    is why the supervisor reports it as a string.
    """
    parts: list[str] = []
    size = 0
    for chunk in make_encoder().iterencode(value):
        parts.append(chunk)
        size += len(chunk.encode("utf-8", "replace"))
        if size > max_bytes:
            break
    text = "".join(parts)
    if size <= max_bytes:
        return text, False
    return text.encode("utf-8", "replace")[:max_bytes].decode("utf-8", "ignore"), True


def script_line(exc: monty.MontyRuntimeError | monty.MontySyntaxError) -> int:
    """The 1-based line in the script of the innermost frame, or 0 when Monty gives none.

    Monty 1.7.0 reports a line for every syntax error it was tested with, through the same
    traceback() a runtime error has; it is where the parser failed, which for an unclosed
    bracket is later than the line that opened it. Runtime errors that Monty ends from outside
    (a memory limit hit while allocating in a loop, a time limit) have no frame, so no line.
    """
    try:
        frames = exc.traceback()
    except Exception:  # noqa: BLE001 - a traceback that cannot be read only costs us the line
        return 0
    for frame in reversed(frames):
        if frame.line > 0:
            return frame.line
    return 0


def cap_error_message(text: str) -> str:
    """Keep exception text and its cut marker within the code point limit."""
    if len(text) <= MAX_ERROR_CHARS:
        return text
    marker = "...[cut]"
    return text[: MAX_ERROR_CHARS - len(marker)] + marker


def classify_runtime_error(type_name: str, message: str, tools: set[str]) -> tuple[str, str]:
    """Turn Monty's "not supported" failures into one error type with a rewrite.

    Monty reports a missing language feature in four ways: NotImplementedError, a NameError for
    a Python builtin it does not have, a ModuleNotFoundError for a standard-library module it
    does not have, and a TypeError when next() meets a generator expression that Monty
    evaluated as a list. Every other error is returned unchanged.
    """
    if type_name == "NotImplementedError":
        return ERR_UNSUPPORTED, unsupported_message(message)
    if type_name == "TypeError" and message == NOT_ITERATOR_MESSAGE:
        return (
            ERR_UNSUPPORTED,
            f"next() on a generator expression is not supported; {NOT_ITERATOR_REWRITE}",
        )
    name = _MISSING_NAME.match(message)
    if type_name == "NameError" and name and hasattr(builtins, name[1]) and name[1] not in tools:
        return ERR_UNSUPPORTED, f"the Python builtin {name[1]} is not available in this sandbox"
    module = _MISSING_MODULE.match(message)
    if type_name == "ModuleNotFoundError" and module:
        top = module[1].split(".")[0]
        if top in sys.stdlib_module_names:
            return (
                ERR_UNSUPPORTED,
                f"the standard-library module {module[1]} is not available in this sandbox",
            )
        return (
            type_name,
            f"{message}; the sandbox has part of the standard library and no installed packages",
        )
    attribute = _MISSING_ATTRIBUTE.match(message)
    if type_name == "AttributeError" and attribute:
        # Best effort: only a module this program has loaded can tell a gap from a typo.
        real = sys.modules.get(attribute[1])
        if real is not None and hasattr(real, attribute[2]):
            gap = f"{attribute[1]}.{attribute[2]} is not available in this sandbox"
            if (attribute[1], attribute[2]) == ("asyncio", "wait_for"):
                gap += "; await the call directly, since the script's wall-clock limit already bounds it"
            return ERR_UNSUPPORTED, gap
    return type_name, message


def unsupported_message(message: str) -> str:
    """Name the unsupported construct in a NotImplementedError from Monty, with a rewrite if known."""
    for needle, construct, rewrite in NOT_IMPLEMENTED_REWRITES:
        if needle in message:
            return f"{construct} in this sandbox; rewrite: {rewrite}"
    phrase = _NOT_SUPPORTED_PHRASE.search(message)
    return f"{phrase[1] if phrase else message} is not supported in this sandbox"


def log_prefix(text: str, room: int) -> bytes:
    """Keep the byte prefix, including a rune that crosses the limit to signal truncation."""
    data = text.encode("utf-8", "replace")
    while room < len(data) and data[room] & 0xC0 == 0x80:
        room += 1
    return data[:room]


class Runner:
    """One script run: reads the init line, runs the script in Monty, writes frames."""

    def __init__(self, init: dict[str, Any]) -> None:
        limits = init["limits"]
        self.nonce: str = init["nonce"]
        self.code: str = init["code"]
        self.functions: list[str] = init["functions"]
        self.wall_s = limits["wallMs"] / 1000
        self.max_result_bytes: int = limits["maxResultChars"]
        self.max_log_bytes: int = limits["maxLogChars"]
        self.max_args_bytes: int = limits["maxArgsChars"]
        self.heap_bytes: int = limits["maxHeapMiB"] << 20
        self.max_calls: int = limits["maxCalls"]
        self.loop: asyncio.AbstractEventLoop | None = None
        self.next_call_id = 0
        self.pending: dict[int, asyncio.Future[dict[str, Any]]] = {}
        self.log_bytes = 0
        self.partial: dict[str, bytes] = {}
        # Message of a failed call -> its kind, retry and retry_after_ms, for call_error_info.
        self.failures: dict[str, dict[str, Any]] = {}

    # ---- stdout ---------------------------------------------------------------------------

    def send(self, frame: dict[str, Any]) -> None:
        """Write one authenticated frame as one line. Only the event loop thread calls this."""
        line = json.dumps({"n": self.nonce, **frame}, ensure_ascii=False, separators=(",", ":"))
        data = memoryview((line + "\n").encode("utf-8", "replace"))
        try:
            while data:
                data = data[os.write(1, data) :]
        except OSError:
            os._exit(EXIT_STDOUT_GONE)  # the supervisor is gone or stdout was closed

    def finish(self, frame: dict[str, Any]) -> NoReturn:
        """Send the final frame and end the process without tearing the interpreter down.

        Tearing down is slow, can crash on exit with the worker pool still attached, and gains
        nothing: the supervisor kills the whole process group, Monty's worker included.
        """
        self.send(frame)
        os._exit(0)

    def finish_error(self, error_type: str, message: str, line: int = 0) -> NoReturn:
        self.finish(
            {"t": "error", "line": line, "etype": error_type, "message": cap_error_message(message)}
        )

    # ---- stdin ----------------------------------------------------------------------------

    def start_reading(self, loop: asyncio.AbstractEventLoop) -> None:
        """Read call results on a thread and hand each to the event loop."""

        def read() -> None:
            for raw in sys.stdin.buffer:
                try:
                    message = json.loads(raw)
                except ValueError:
                    break  # the channel is corrupt; treat it like a closed one
                loop.call_soon_threadsafe(self.deliver, message)
            os._exit(EXIT_STDIN_CLOSED)  # stdin closed: the supervisor is gone

        threading.Thread(target=read, name="stdin-reader", daemon=True).start()

    def deliver(self, message: dict[str, Any]) -> None:
        """Wake the call a result belongs to. Anything else is dropped."""
        if message.get("t") != "ret":
            return
        call_id = message.get("id")
        waiting = self.pending.pop(call_id, None) if isinstance(call_id, int) else None
        if waiting is not None and not waiting.done():
            waiting.set_result(message)

    # ---- tools ----------------------------------------------------------------------------

    def make_tool(self, name: str) -> Callable[..., Any]:
        """The async function a script sees for one tool."""

        async def tool(*args: Any, **kwargs: Any) -> Any:
            if args:
                raise TypeError(
                    f"{name}() takes keyword arguments only, for example "
                    f'{name}(status="open"); got {len(args)} positional '
                    f"argument{'s' if len(args) != 1 else ''}"
                )
            try:
                text = encode_json(kwargs)
            except (TypeError, ValueError) as exc:
                raise TypeError(f"{name}: the arguments are not JSON-serializable: {exc}") from exc
            big = len(text.encode("utf-8", "replace")) > self.max_args_bytes
            return await self.call(name, "" if big else text, big)

        return tool

    async def call(self, name: str, args: str, big: bool) -> Any:
        assert self.loop is not None
        self.next_call_id += 1
        call_id = self.next_call_id
        waiting: asyncio.Future[dict[str, Any]] = self.loop.create_future()
        self.pending[call_id] = waiting
        self.send({"t": "call", "id": call_id, "name": name, "big": big, "args": args})
        answer = await waiting
        if not answer.get("ok"):
            message = str(answer.get("error") or "the call failed")
            self.remember_failure(message, answer)
            raise RuntimeError(message)
        return answer.get("value")

    def remember_failure(self, message: str, answer: dict[str, Any]) -> None:
        """Keep the kind and retry answer the supervisor sent with a failed call, if it sent any.

        An older supervisor sends none, and the script's call_error_info(e) then returns {}.
        """
        info: dict[str, Any] = {}
        for key in ("kind", "retry"):
            value = answer.get(key)
            if isinstance(value, str) and value:
                info[key] = value[:MAX_NAME_CHARS]
        after = answer.get("retryAfterMs")
        if isinstance(after, int) and not isinstance(after, bool) and after > 0:
            info["retry_after_ms"] = after
        if info and (message in self.failures or len(self.failures) < MAX_REMEMBERED_FAILURES):
            self.failures[message] = info

    def call_error_info(self, error: Any) -> dict[str, Any]:
        """What a script learns about a caught call error: kind, retry, retry_after_ms.

        Keys are absent when unknown, and the dict is empty for an error that did not come from a
        call, or whose message the script changed.
        """
        return dict(self.failures.get(str(error), {}))

    # ---- logs -----------------------------------------------------------------------------

    def on_print(self, stream: str, text: str) -> None:
        """Turn print() output into one log entry per line. Monty hands it over in batches."""
        prefix = "[error] " if stream == "stderr" else ""
        line = self.partial.get(stream, b"")
        self.partial[stream] = b""
        start = 0
        while self.log_bytes <= self.max_log_bytes:
            end = text.find("\n", start)
            cap = max(1, self.max_log_bytes - self.log_bytes - len(prefix))
            room = max(0, cap - len(line))
            stop = start + room
            fragment = text[start : stop if end < 0 else min(stop, end)]
            line += log_prefix(fragment, room)
            if end < 0:
                self.partial[stream] = line
                return
            self.log(prefix + line.decode())
            line = b""
            start = end + 1

    def flush_partial_lines(self) -> None:
        """Log what print(end="") left without a line break."""
        for stream, rest in self.partial.items():
            if rest:
                self.log(("[error] " if stream == "stderr" else "") + rest.decode())
        self.partial.clear()

    def log(self, text: str) -> None:
        text = text[: self.max_log_bytes]
        # Keep sending until the log budget is crossed once; the supervisor does the exact accounting.
        if self.log_bytes > self.max_log_bytes:
            return
        self.log_bytes += len(text.encode("utf-8", "replace")) + 1
        self.send({"t": "log", "x": text})

    # ---- the run --------------------------------------------------------------------------

    def monty_limits(self) -> monty.ResourceLimits:
        return {
            "max_feed_duration_secs": self.wall_s + MONTY_TIME_GRACE_S,
            "max_memory": self.heap_bytes,
            "max_recursion_depth": MONTY_MAX_RECURSION_DEPTH,
            "max_suspensions": MONTY_SUSPENSIONS_PER_CALL * self.max_calls + MONTY_SUSPENSION_SLACK,
            # Sleeping is waiting, which Monty's execution clock does not count; cap it.
            "max_total_sleep_secs": self.wall_s,
        }

    async def run(self) -> NoReturn:
        self.loop = asyncio.get_running_loop()
        self.start_reading(self.loop)
        self.loop.call_later(
            self.wall_s + SELF_DESTRUCT_GRACE_S, lambda: os._exit(EXIT_SELF_DESTRUCT)
        )
        tools = {name: self.make_tool(name) for name in self.functions}
        tools.setdefault(CALL_ERROR_INFO, self.call_error_info)
        try:
            async with (
                monty.AsyncMonty(max_processes=1) as pool,
                pool.checkout(limits=self.monty_limits()) as session,
            ):
                self.send({"t": "ready"})
                value = await session.feed_run(
                    self.code, external_lookup=tools, print_callback=self.on_print
                )
        except monty.MontySyntaxError as exc:
            self.flush_partial_lines()
            self.finish_error("SyntaxError", str(exc.exception()), script_line(exc))
        except monty.MontyRuntimeError as exc:
            self.flush_partial_lines()
            inner = exc.exception()
            error_type, message = classify_runtime_error(
                type(inner).__name__, str(inner), set(self.functions)
            )
            self.finish_error(error_type, message, script_line(exc))
        except monty.MontyError as exc:
            # The worker crashed, was refused or went away: not the script's own error.
            self.flush_partial_lines()
            self.finish_error(ERR_RUNNER_DIED, f"the Python interpreter ended unexpectedly: {exc}")
        self.flush_partial_lines()
        try:
            text, cut = encode_capped(value, self.max_result_bytes)
        except (TypeError, ValueError, RecursionError) as exc:
            self.finish_error(ERR_INVALID_RESULT, f"the script's return value is not JSON: {exc}")
        self.finish({"t": "done", "cut": cut, "result": text})


def read_init() -> dict[str, Any]:
    """Read and check the init line. Exits with EXIT_BAD_INIT when it is not what the supervisor sends."""
    line = sys.stdin.buffer.readline()
    if not line:
        os._exit(EXIT_BAD_INIT)
    try:
        init = json.loads(line)
        names = init["functions"]
        init["nonce"], init["code"]  # noqa: B018 - a missing key is the check
        for key in (
            "wallMs",
            "maxResultChars",
            "maxLogChars",
            "maxArgsChars",
            "maxHeapMiB",
            "maxCalls",
        ):
            if not isinstance(init["limits"][key], int):
                raise ValueError(key)
        # The names are looked up by the script, so refuse anything but a plain identifier.
        if not all(NAME_PATTERN.match(n) and len(n) <= MAX_NAME_CHARS for n in names):
            raise ValueError("function name")
    except (ValueError, KeyError, TypeError) as exc:
        sys.stderr.write(f"runner: bad init line: {exc!r}\n")
        os._exit(EXIT_BAD_INIT)
    return init  # type: ignore[no-any-return]


def main() -> None:
    runner = Runner(read_init())
    try:
        asyncio.run(runner.run())
    except Exception as exc:  # noqa: BLE001 - process boundary: log and exit non-zero
        sys.stderr.write(f"runner: internal error: {type(exc).__name__}: {exc}\n")
        os._exit(EXIT_INTERNAL)


if __name__ == "__main__":
    main()
