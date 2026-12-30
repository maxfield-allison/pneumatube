"""Load and run one Antigravity turn without mounting host directories."""

import argparse
import os
import re
import signal
import subprocess
import sys
import tempfile
import uuid
from contextlib import ExitStack
from pathlib import Path

HERE = Path(__file__).resolve().parent
TOOLS = "/opt/bench"
BASE_IMAGE = "python:3.13-slim"
HARDEN = (
    "--user",
    "1000:1000",
    "--read-only",
    "--cap-drop",
    "ALL",
    "--security-opt",
    "no-new-privileges",
    "--pids-limit",
    "512",
    "--memory",
    "3g",
    "--cpus",
    "4",
)


class BoxError(Exception):
    """A launcher failure safe to report without printing child diagnostics."""


class Docker:
    """Use a clean Docker configuration and track signals until teardown."""

    def __init__(self, config: str) -> None:
        self.config = config
        self.interrupted = False
        self.running_turn = False

    def interrupt(self, _signum: int, _frame: object) -> None:
        self.interrupted = True
        # Let a Docker create finish so we can record the ID before unwinding.
        if self.running_turn:
            raise BoxError("Antigravity turn interrupted")

    def call(
        self, *args: str, data: bytes = b"", turn: bool = False, cleanup: bool = False
    ) -> bytes:
        if self.interrupted and not cleanup:
            raise BoxError("Antigravity box interrupted")
        self.running_turn = turn
        try:
            result = subprocess.run(
                ["docker", "--config", self.config, *args],
                input=data,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                env={"PATH": os.environ.get("PATH", os.defpath)},
                start_new_session=True,
                timeout=345 if turn else 120,
                check=False,
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise BoxError(f"Docker {args[0]} could not finish") from exc
        finally:
            self.running_turn = False
        if result.returncode:
            raise BoxError(f"Docker {args[0]} failed")
        return result.stdout

    def container(self, stack: ExitStack, name: str, *args: str) -> str:
        container_id = (
            self.call("create", "--pull=never", "--log-driver=none", "--name", name, *args)
            .decode("ascii")
            .strip()
        )
        stack.callback(self.call, "rm", "-f", container_id, cleanup=True)
        return container_id

    def volume(self, stack: ExitStack, name: str, *args: str) -> str:
        volume = self.call("volume", "create", *args, name).decode("ascii").strip()
        stack.callback(self.call, "volume", "rm", volume, cleanup=True)
        return volume


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--stand-in", action="store_true", help="use the offline model fixture")
    parser.add_argument("--version", action="store_true", help="report the boxed client version")
    parser.add_argument("--arm", choices=["direct", "pneumatube"])
    parser.add_argument("--pneumatube")
    parser.add_argument("--chain-pad", type=int, default=0)
    parser.add_argument("--extra-tools", type=int, default=0)
    parser.add_argument("--model")
    parser.add_argument("--prompt")
    args = parser.parse_args()
    if not args.version and not (args.arm and args.model and args.prompt is not None):
        parser.error("a turn needs --arm, --model and --prompt")
    if args.chain_pad < 0 or args.extra_tools < 0:
        parser.error("fixture sizes must be non-negative")
    return args


def binary(value: str | None, name: str) -> Path:
    if not value:
        raise BoxError(f"set {name} to a Linux executable")
    path = Path(value).resolve()
    if not path.is_file() or not os.access(path, os.X_OK):
        raise BoxError(f"{name} must name an executable file")
    return path


def load_box(docker: Docker, stack: ExitStack, args: argparse.Namespace, suffix: str) -> str:
    image = os.environ.get("AGY_BOX_IMAGE", BASE_IMAGE)
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9./:_@-]*", image):
        raise BoxError("AGY_BOX_IMAGE must name a locally available Docker image")
    files = {"agy": binary(os.environ.get("AGY_BIN"), "AGY_BIN")}
    if not args.version:
        files.update(
            fakemcp=binary(os.environ.get("AGY_FAKEMCP"), "AGY_FAKEMCP"),
            pneumatube=binary(args.pneumatube, "--pneumatube"),
            deno=binary(os.environ.get("AGY_DENO"), "AGY_DENO"),
        )
        for name in ("turn.py", "gate.py", "egress.py", "fake_gemini.py"):
            files[name] = HERE / name
    # A fresh random part prevents a collision even when two callers choose the same suffix.
    prefix = f"clientbench-agy-{uuid.uuid4().hex}"
    tools = docker.volume(stack, f"{prefix}-tools-{suffix}")
    writable = f"{tools}:{TOOLS}"
    loader = docker.container(
        stack, f"{prefix}-load-{suffix}", "--network", "none", "-v", writable, image, "true"
    )
    for name, path in files.items():
        docker.call("cp", str(path), f"{loader}:{TOOLS}/{name}")

    socket_mount: list[str] = []
    if not (args.stand_in or args.version):
        socket_volume = docker.volume(
            stack,
            f"{prefix}-socket-{suffix}",
            "--driver",
            "local",
            "--opt",
            "type=tmpfs",
            "--opt",
            "device=tmpfs",
            "--opt",
            "o=uid=1000,gid=1000,mode=0750",
        )
        socket_mount = ["-v", f"{socket_volume}:/run/egress"]
        egress = docker.container(
            stack,
            f"{prefix}-egress-{suffix}",
            *HARDEN,
            "--network",
            "bridge",
            "--dns-search",
            ".",
            "-v",
            writable + ":ro",
            *socket_mount,
            image,
            "python3",
            "-I",
            f"{TOOLS}/egress.py",
            "egress",
        )
        docker.call("start", egress)

    return docker.container(
        stack,
        f"{prefix}-box-{suffix}",
        *HARDEN,
        "--network",
        "none",
        "--hostname",
        "bench",
        "--dns",
        "127.0.0.1",
        "--dns-search",
        ".",
        "-v",
        writable + ":ro",
        *socket_mount,
        "--tmpfs",
        "/home/bench:rw,nosuid,nodev,uid=1000,gid=1000,mode=0700,size=512m",
        "--tmpfs",
        "/work:rw,nosuid,nodev,uid=1000,gid=1000,mode=0700,size=64m",
        "--tmpfs",
        "/tmp:rw,nosuid,nodev,size=256m",
        "-w",
        "/work",
        "-e",
        "HOME=/home/bench",
        "-e",
        "AGY_CLI_DISABLE_AUTO_UPDATE=1",
        "-e",
        "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1",
        image,
        "sleep",
        "infinity",
    )


def main() -> int:
    args = parse_args()
    # Pass by stdin. Docker never receives the key as an argument, environment or file.
    key = os.environ.pop("GEMINI_API_KEY", "")
    if args.stand_in:
        key = ""
    if not args.stand_in and not key:
        raise BoxError("GEMINI_API_KEY is required in key mode. Use --stand-in for an offline run.")
    if key and not re.fullmatch(r"[!-~]+", key):  # one word of printable ASCII
        raise BoxError("GEMINI_API_KEY contains invalid characters")
    suffix = os.environ.get("AGY_BOX_SUFFIX", "")
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]{0,39}", suffix):
        raise BoxError(
            "set AGY_BOX_SUFFIX to a short name using letters, digits, hyphens or underscores"
        )
    delivered = False
    try:
        with tempfile.TemporaryDirectory(prefix="clientbench-agy-") as config, ExitStack() as stack:
            docker = Docker(config)
            for signum in (signal.SIGINT, signal.SIGTERM):
                signal.signal(signum, docker.interrupt)
            box = load_box(docker, stack, args, suffix)
            docker.call("start", box)
            if args.version:
                output = docker.call("exec", box, f"{TOOLS}/agy", "--version")
            else:
                output = docker.call(
                    "exec",
                    "-i",
                    box,
                    "python3",
                    "-I",
                    f"{TOOLS}/turn.py",
                    "stand-in" if args.stand_in else "key",
                    args.arm,
                    str(args.chain_pad),
                    str(args.extra_tools),
                    args.model,
                    args.prompt,
                    data=key.encode("ascii"),
                    turn=True,
                )
            if docker.interrupted:
                raise BoxError("Antigravity box interrupted")
            if key:
                output = output.replace(key.encode("ascii"), b"[redacted]")
            sys.stdout.buffer.write(output)
            sys.stdout.buffer.flush()
            delivered = True
    except BoxError as error:
        # The answer is complete, so a slow Docker cleanup must not discard it.
        if not delivered:
            raise
        print(f"agy-isolated: {error}; remove what is left by hand", file=sys.stderr)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (BoxError, OSError) as error:
        print(
            f"agy-isolated: {error}"
            if isinstance(error, BoxError)
            else "agy-isolated: could not prepare the box",
            file=sys.stderr,
        )
        sys.exit(1)
