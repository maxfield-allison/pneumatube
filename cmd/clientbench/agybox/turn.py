"""Start the loopback fixture and run a single headless agy turn."""

import json
import os
import re
import socket
import subprocess
import sys
import time
from pathlib import Path

TOOLS = Path("/opt/bench")
SETTINGS = Path("/home/bench/.gemini")
AUDIT = Path("/work/tool-decisions")
FAKE_PORT = 8101
TUBE_PORT = 8201
RATE_LIMIT = re.compile(
    rb"\b429\b|RESOURCE_EXHAUSTED|rate[ _-]?limit|too many requests|quota exceeded",
    re.IGNORECASE,
)
OVERLOADED = re.compile(rb"\b503\b|UNAVAILABLE|high demand|overloaded", re.IGNORECASE)


def start(port: int, *argv: str) -> None:
    """Start a fixture process and wait for its loopback listener."""
    child = subprocess.Popen(argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    # The container owns this process and removes it at the end of the turn.
    deadline = time.monotonic() + 15
    while child.poll() is None and time.monotonic() < deadline:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                return
        except OSError:
            time.sleep(0.05)
    raise RuntimeError("a fixture process did not become ready")


def configure(arm: str, pad: str, extra: str) -> None:
    """Set up one fixture size and give agy one way to reach it."""
    start(
        FAKE_PORT,
        str(TOOLS / "fakemcp"),
        "-addr",
        f"127.0.0.1:{FAKE_PORT}",
        "-chain",
        "-chain-pad",
        pad,
        "-extra-tools",
        extra,
        "-page-size",
        "1000",
    )
    port = FAKE_PORT
    if arm == "pneumatube":
        path = Path("/tmp/upstream.yaml")
        path.write_text(f"upstream:\n  name: demo\n  url: http://127.0.0.1:{FAKE_PORT}/mcp\n")
        os.environ["PNEUMATUBE_DENO"] = str(TOOLS / "deno")
        port = TUBE_PORT
        start(
            port,
            str(TOOLS / "pneumatube"),
            "serve",
            "--config",
            str(path),
            "--listen",
            f"127.0.0.1:{port}",
        )

    config, cli = SETTINGS / "config", SETTINGS / "antigravity-cli"
    config.mkdir(parents=True)
    cli.mkdir()
    (config / "mcp_config.json").write_text(
        json.dumps(
            {
                "mcpServers": {"fake": {"url": f"http://127.0.0.1:{port}/mcp"}},
            }
        )
    )
    (config / "hooks.json").write_text(
        json.dumps(
            {
                "gate": {
                    "PreToolUse": [
                        {
                            "matcher": "*",
                            "hooks": [
                                {
                                    "type": "command",
                                    "command": f"python3 -I {TOOLS}/gate.py",
                                    "timeout": 10,
                                }
                            ],
                        }
                    ]
                },
            }
        )
    )
    (cli / "settings.json").write_text(
        json.dumps(
            {
                "modelProvider": "gemini",
                "enableTelemetry": False,
                "allowNonWorkspaceAccess": False,
                "useG1Credits": False,
                "trustedWorkspaces": ["/work"],
                "permissions": {"allow": ["mcp(fake/*)"]},
            }
        )
    )
    AUDIT.touch(mode=0o600)


def report(process: subprocess.CompletedProcess[bytes], key: bytes) -> None:
    """Report JSON and tool decisions, withholding diagnostics and credential values."""
    decisions = AUDIT.read_text().splitlines()
    output = process.stdout.replace(key, b"[redacted]")
    try:
        result = json.loads(output)
        result = json.loads(
            json.dumps(result, ensure_ascii=False).encode().replace(key, b"[redacted]")
        )
    except (ValueError, UnicodeError):
        result = None
    diagnostics = process.stderr.replace(key, b"[redacted]")
    failed = process.returncode != 0 or (isinstance(result, dict) and bool(result.get("error")))
    if failed:
        diagnostics += output
    # Keep the provider output in memory and export no provider error or diagnostic text.
    if isinstance(result, dict):
        result.pop("error", None)
    outcome = ""
    if RATE_LIMIT.search(diagnostics):
        outcome = "rate_limited"
    elif "deny" in decisions:
        outcome = "tool_refused"
    elif failed and b"invalid model selection" in diagnostics:
        outcome = "unknown_model"
    elif failed and OVERLOADED.search(diagnostics):
        outcome = "overloaded"
    elif failed:
        outcome = "client_error"
    sys.stdout.write(
        json.dumps(
            {
                "agy_result": result,
                "outcome": outcome,
                "tool_calls": decisions.count("call"),
            }
        )
    )


def main() -> None:
    mode, arm, pad, extra, model, prompt = sys.argv[1:]
    key = sys.stdin.buffer.read() if mode == "key" else b"offline-fixture"
    if not key:
        raise RuntimeError("the box did not receive a key")
    configure(arm, pad, extra)
    client_env = os.environ.copy()
    client_env["GEMINI_API_KEY"] = key.decode("ascii")
    if mode == "stand-in":
        start(8089, sys.executable, "-I", str(TOOLS / "fake_gemini.py"), arm)
        client_env["GOOGLE_GEMINI_BASE_URL"] = "http://127.0.0.1:8089"
    else:
        start(8888, sys.executable, "-I", str(TOOLS / "egress.py"), "forward")
        client_env.update(
            HTTPS_PROXY="http://127.0.0.1:8888",
            HTTP_PROXY="http://127.0.0.1:8888",
            NO_PROXY="127.0.0.1,localhost",
        )
    try:
        process = subprocess.run(
            [
                str(TOOLS / "agy"),
                "--no-server",
                "--output-format",
                "json",
                "--print-timeout",
                "300s",
                "--model",
                model,
                "-p=" + prompt,
            ],
            capture_output=True,
            env=client_env,
            timeout=330,
            check=False,
        )
    except subprocess.TimeoutExpired:
        print(json.dumps({"agy_result": None, "outcome": "timeout"}))
        return
    report(process, key)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError):
        # Child stderr can contain URLs, arguments and credentials. Do not relay it.
        print(json.dumps({"agy_result": None, "outcome": "setup_error"}))
