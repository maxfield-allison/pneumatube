"""One-shot full CPython guest; an external sandbox and validating adapter are mandatory.

The guest receives no supervisor nonce or credentials. Script code shares this interpreter
and can tamper with it, its descriptors and every frame: this is a convenience bridge, not a
security boundary. Only the external adapter can authorize calls and enforce resource limits.
"""

from __future__ import annotations

import ast
import asyncio
import datetime
import io
import json
import keyword
import os
import re
import sys
import threading
import traceback
from collections.abc import Callable
from typing import Any, NoReturn

MAX_INPUT_BYTES = 32 << 20
MAX_CODE_BYTES = 1 << 20
MAX_ERROR_BYTES = 4096
MAX_WORD_CHARS = 128
CALL_ERROR_INFO = "call_error_info"
NAME = re.compile(r"^[a-z_][a-z0-9_]{0,127}$")
SCRIPT_FILE = "<pneumatube>"


class CallError(RuntimeError):
    """A failed function call. kind, retry and retry_after_ms are None when not known."""

    def __init__(
        self,
        message: str,
        kind: str | None = None,
        retry: str | None = None,
        retry_after_ms: int | None = None,
    ) -> None:
        super().__init__(message)
        self.kind = kind
        self.retry = retry
        self.retry_after_ms = retry_after_ms


def call_error_info(error: BaseException) -> dict[str, Any]:
    """The kind, retry and retry_after_ms of a caught call error; keys are absent when unknown.

    Both Python runners offer this function, so a script can use it whichever one runs it. This
    runner also sets the same three names as attributes of the error.
    """
    info: dict[str, Any] = {}
    for key in ("kind", "retry", "retry_after_ms"):
        value = getattr(error, key, None)
        if value is not None:
            info[key] = value
    return info


def error_name(error: BaseException) -> str:
    """The error type reported for an uncaught error. A failed call is a RuntimeError, as in Monty."""
    return "RuntimeError" if type(error) is CallError else type(error).__name__


def word(value: Any) -> str | None:
    """A kind or retry answer from the supervisor: a short string, or None when absent."""
    return value[:MAX_WORD_CHARS] if isinstance(value, str) and value else None


def milliseconds(value: Any) -> int | None:
    """A retry delay from the supervisor: a positive integer, or None when absent."""
    return value if type(value) is int and value > 0 else None


def read_message() -> dict[str, Any]:
    """Read one bounded JSON object, rejecting partial, oversized and non-object lines."""
    raw = sys.stdin.buffer.readline(MAX_INPUT_BYTES + 1)
    if not raw or len(raw) > MAX_INPUT_BYTES or not raw.endswith(b"\n"):
        raise ValueError("missing, partial or oversized input frame")
    message = json.loads(raw)
    if not isinstance(message, dict):
        raise ValueError("input frame must be an object")
    return message


def cut_text(text: str, budget: int) -> str:
    """Return a UTF-8 prefix within the byte budget."""
    return text.encode("utf-8", "replace")[:budget].decode("utf-8", "ignore")


def cap_error_message(text: str) -> str:
    """Keep exception text and its cut marker within the UTF-8 byte limit."""
    encoded = text.encode("utf-8", "replace")
    if len(encoded) <= MAX_ERROR_BYTES:
        return encoded.decode("utf-8")
    marker = "...[cut]"
    return encoded[: MAX_ERROR_BYTES - len(marker)].decode("utf-8", "ignore") + marker


def json_default(value: object) -> object:
    """Apply the same JSON conversions as the Monty bridge."""
    if isinstance(value, set | frozenset):
        try:
            return sorted(value)
        except TypeError:
            return sorted(value, key=repr)
    if isinstance(value, datetime.datetime | datetime.date | datetime.time):
        return value.isoformat()
    raise TypeError(f"a value of type {type(value).__name__} cannot be sent as JSON")


def encode_capped(value: object, budget: int) -> tuple[str, bool]:
    """Serialize a JSON value, retaining at most budget bytes of its encoding."""
    parts: list[str] = []
    size = 0
    encoder = json.JSONEncoder(
        default=json_default, allow_nan=False, ensure_ascii=False, separators=(",", ":")
    )
    for chunk in encoder.iterencode(value):
        remaining = budget - size
        chunk_size = len(chunk.encode("utf-8", "replace"))
        if chunk_size > remaining:
            parts.append(cut_text(chunk, remaining))
            return "".join(parts), True
        parts.append(chunk)
        size += chunk_size
    return "".join(parts), False


def validate_init(message: dict[str, Any]) -> None:
    """Refuse malformed requests, including accidental disclosure of the outer nonce."""
    if set(message) != {"language", "code", "functions", "limits"}:
        raise ValueError("init requires only language, code, functions and limits; no nonce")
    if message["language"] != "python":
        raise ValueError("language must be python")
    if not isinstance(message["code"], str) or len(message["code"].encode()) > MAX_CODE_BYTES:
        raise ValueError("code must be a string of at most 1 MiB")
    functions = message["functions"]
    if functions is None:  # Go encodes an absent []string as null in the existing init frame.
        functions = []
        message["functions"] = functions
    if not isinstance(functions, list) or len(functions) > 4096:
        raise ValueError("functions must be a list of at most 4096 names")
    if any(
        not isinstance(name, str) or not NAME.fullmatch(name) or keyword.iskeyword(name)
        for name in functions
    ) or len(set(functions)) != len(functions):
        raise ValueError("functions must be distinct sanitized Python identifiers")
    limits = message["limits"]
    bounds = {
        "wallMs": 3_600_000,
        "maxResultChars": 16 << 20,
        "maxLogChars": 16 << 20,
        "maxArgsChars": 16 << 20,
        "maxHeapMiB": 1 << 20,
        "maxCalls": 1_000_000,
    }
    if not isinstance(limits, dict) or set(limits) != set(bounds):
        raise ValueError("limits must contain the six supervisor limit fields")
    if any(
        type(limits[key]) is not int or not 0 < limits[key] <= cap for key, cap in bounds.items()
    ):
        raise ValueError("limits must be positive bounded integers")


class LogStream(io.TextIOBase):
    """Capture ordinary Python output with a bounded partial-line buffer."""

    def __init__(self, guest: Guest, prefix: str = "") -> None:
        self.guest = guest
        self.prefix = prefix
        self.partial = ""

    def write(self, text: str) -> int:
        """Forward complete lines, retaining only a bounded unterminated prefix."""
        length = len(text)
        # Split only a bounded prefix; a huge print must not allocate an unbounded line list.
        text = cut_text(text, self.guest.max_log + 1)
        lines = (self.partial + text).split("\n")
        self.partial = cut_text(lines.pop(), self.guest.max_log + 4)
        for line in lines:
            self.guest.log(self.prefix + line)
        return length

    def flush(self) -> None:
        """Forward any final unterminated output."""
        if self.partial:
            self.guest.log(self.prefix + self.partial)
            self.partial = ""


class Guest:
    """Bridge ordinary CPython script behavior to the nonce-free guest channel."""

    def __init__(self, message: dict[str, Any]) -> None:
        self.code: str = message["code"]
        self.functions: list[str] = message["functions"]
        self.limits: dict[str, int] = message["limits"]
        self.max_log = self.limits["maxLogChars"]
        self.log_bytes = 0
        self.next_id = 0
        self.pending: dict[int, asyncio.Future[Any]] = {}
        self.lock = threading.Lock()
        self.loop: asyncio.AbstractEventLoop | None = None

    def send(self, message: dict[str, Any]) -> None:
        """Serialize one frame, including when the stdin-reader reports a fatal error."""
        raw = (json.dumps(message, ensure_ascii=False, separators=(",", ":")) + "\n").encode()
        with self.lock:
            while raw:
                written = os.write(1, raw)
                if written == 0:
                    raise BrokenPipeError("guest stdout is closed")
                raw = raw[written:]

    def finish(self, frame: dict[str, Any], status: int = 0) -> NoReturn:
        """Send a terminal frame and stop without user-controlled atexit handlers."""
        self.send(frame)
        os._exit(status)

    def fail(self, error: BaseException, error_type: str | None = None) -> NoReturn:
        """Report a bounded terminal error with the original script line when known."""
        line = error.lineno or 0 if isinstance(error, SyntaxError) else 0
        for entry in traceback.extract_tb(error.__traceback__):
            if entry.filename == SCRIPT_FILE:
                line = entry.lineno
        self.finish(
            {
                "t": "error",
                "etype": error_type or error_name(error),
                "message": cap_error_message(str(error)),
                "line": line,
            },
            1,
        )

    def log(self, text: str) -> None:
        """Cross the log budget once so the outer supervisor can report truncation."""
        remaining = self.max_log - self.log_bytes
        if remaining < 0:
            return
        # At most one UTF-8 codepoint beyond the remaining budget, then stop.
        text = cut_text(text, remaining + 4)
        self.log_bytes += len(text.encode()) + 1
        self.send({"t": "log", "x": text})

    def deliver(self, message: dict[str, Any]) -> None:
        """Resolve exactly one pending call; malformed/duplicate replies fail the run."""
        call_id = message.get("id")
        if (
            message.get("t") != "ret"
            or type(call_id) is not int
            or type(message.get("ok")) is not bool
            or call_id not in self.pending
        ):
            self.fail(ValueError("invalid or unknown call result"), "runner_died")
        future = self.pending.pop(call_id)
        if message["ok"]:
            future.set_result(message.get("value"))
        else:
            future.set_exception(
                CallError(
                    str(message.get("error") or "the call failed"),
                    word(message.get("kind")),
                    word(message.get("retry")),
                    milliseconds(message.get("retryAfterMs")),
                )
            )

    def read_replies(self) -> None:
        """Read bounded call replies until the adapter disconnects."""
        assert self.loop is not None
        try:
            while True:
                message = read_message()
                self.loop.call_soon_threadsafe(self.deliver, message)
        except (ValueError, OSError) as exc:
            self.fail(exc, "runner_died")

    def tool(self, name: str) -> Callable[..., Any]:
        """Create an async keyword-only function visible to the script."""

        async def call(**kwargs: Any) -> Any:
            if self.next_id >= self.limits["maxCalls"]:
                raise CallError("the script reached its function call limit", "refused", "no")
            args, big = encode_capped(kwargs, self.limits["maxArgsChars"])
            self.next_id += 1
            call_id = self.next_id
            assert self.loop is not None
            future = self.loop.create_future()
            self.pending[call_id] = future
            self.send(
                {"t": "call", "id": call_id, "name": name, "args": "" if big else args, "big": big}
            )
            return await future

        return call

    async def run(self) -> None:
        """Run a script as an async body, returning its last expression when present."""
        self.loop = asyncio.get_running_loop()
        threading.Thread(target=self.read_replies, daemon=True, name="guest-stdin").start()
        stdout, stderr = LogStream(self), LogStream(self, "[error] ")
        sys.stdout, sys.stderr = stdout, stderr
        try:
            tree = ast.parse(self.code, filename=SCRIPT_FILE)
            futures = [
                node
                for node in tree.body
                if isinstance(node, ast.ImportFrom) and node.module == "__future__"
            ]
            body = [node for node in tree.body if node not in futures]
            if body and isinstance(body[-1], ast.Expr):
                body[-1] = ast.copy_location(ast.Return(body[-1].value), body[-1])
            body_name = "__pneumatube_script__"
            while body_name in self.functions:
                body_name += "_"
            wrapper = ast.AsyncFunctionDef(
                name=body_name,
                args=ast.arguments(
                    posonlyargs=[], args=[], kwonlyargs=[], kw_defaults=[], defaults=[]
                ),
                body=body or [ast.Pass()],
                decorator_list=[],
            )
            module = ast.fix_missing_locations(
                ast.Module(body=[*futures, wrapper], type_ignores=[])
            )
            scope: dict[str, Any] = {"__name__": "__pneumatube__", "__file__": SCRIPT_FILE}
            scope[CALL_ERROR_INFO] = call_error_info
            scope.update({name: self.tool(name) for name in self.functions})
            exec(compile(module, SCRIPT_FILE, "exec"), scope)  # noqa: S102 - isolated guest only
            self.send({"t": "ready"})
            value = await scope[body_name]()
            stdout.flush()
            stderr.flush()
            try:
                result, cut = encode_capped(value, self.limits["maxResultChars"])
            except (TypeError, ValueError) as exc:
                self.fail(exc, "invalid_result")
            self.finish({"t": "done", "result": result, "cut": cut})
        except BaseException as exc:  # boundary: scripts can raise SystemExit and KeyboardInterrupt
            stdout.flush()
            stderr.flush()
            self.fail(exc)


def main() -> int:
    """Consume one init and execute once; external lifecycle enforcement remains mandatory."""
    try:
        message = read_message()
        validate_init(message)
    except (ValueError, TypeError, UnicodeError, OSError) as exc:
        sys.stderr.write(f"invalid CPython guest init: {cut_text(str(exc), MAX_ERROR_BYTES)}\n")
        return 4
    guest = Guest(message)
    # Best-effort failsafe only. Script code can disable this, spawn children or block it.
    timer = threading.Timer(message["limits"]["wallMs"] / 1000 + 2, os._exit, args=(3,))
    timer.daemon = True
    timer.start()
    try:
        asyncio.run(guest.run())
    except (OSError, ValueError) as exc:
        sys.__stderr__.write(f"CPython guest failed: {cut_text(str(exc), MAX_ERROR_BYTES)}\n")
        return 7
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
