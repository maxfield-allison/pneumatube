"""Generate or check notices for the pinned Linux Monty wheels."""

import argparse
import hashlib
import os
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path

from cargo_notices import (
    ABOUT_VERSION,
    TARGETS,
    check_about_version,
    check_bundle,
    read_pin,
    render_attribution,
    scan_targets,
)

BUNDLE = Path("licenses/monty")
ABOUT_CONFIG = Path("ci/monty-about.toml")
FILES = ("LICENSE", "NATIVE", "PINS", "RUST-STD.html.gz", "SOURCE", "THIRD_PARTY")
COMPONENTS = {"runtime": "monty-runtime", "client": "monty-python"}
VERSION_PATTERN = r"([0-9]+\.[0-9]+\.[0-9]+)"


def pins(root: Path) -> tuple[str, str]:
    """Bind the notices to the wheel requirement lock and Docker selection rules."""
    version = read_pin(root / "Makefile", rf"^MONTY_VERSION := {VERSION_PATTERN}$")
    requirements = root / "requirements-monty.txt"
    for package in ("pydantic-monty", "pydantic-monty-client", "pydantic-monty-runtime"):
        if version != read_pin(requirements, rf"^{package}=={VERSION_PATTERN} \\$"):
            raise ValueError(f"{package} differs from MONTY_VERSION in Makefile")
    dockerfile = root / "Dockerfile"
    stage = read_pin(dockerfile, r"(?ms)^(FROM [^\n]+ AS monty\n.*?)(?=^# -{5,}|^FROM |\Z)")
    builder = read_pin(dockerfile, r"^ARG PYTHON_BUILD_IMAGE=(\S+)$")
    text = [
        f"Monty v{version}",
        f"{hashlib.sha256(requirements.read_bytes()).hexdigest()}  {requirements.name}",
        f"{hashlib.sha256(stage.strip().encode()).hexdigest()}  Dockerfile monty stage",
        f"PYTHON_BUILD_IMAGE={builder}",
    ]
    return version, "\n".join(text) + "\n"


def check(root: Path = Path(".")) -> str:
    """Verify the committed bundle without network access."""
    version, expected = pins(root)
    bundle = root / BUNDLE
    check_bundle(bundle, FILES, expected)
    for name in ("NATIVE", "SOURCE", "THIRD_PARTY"):
        if (bundle / name).read_text(encoding="utf-8").splitlines()[0] != f"Monty v{version}":
            raise ValueError(f"{name} is stale for Monty v{version}. See docs/release.md")
    return version


def render(tag: str, lock_digest: str, reports: dict[str, dict]) -> str:
    """Render the worker and extension inventories together, preserving target labels."""
    lines = [
        f"Monty {tag}",
        f"Source: https://github.com/pydantic/monty/tree/{tag}",
        f"Cargo.lock SHA-256: {lock_digest}",
        f"Generated with cargo-about {ABOUT_VERSION}. Targets: {', '.join(TARGETS.values())}.",
        "The client uses pyo3/extension-module. The runtime uses default features.",
        "The graphs include build dependencies and omit development-only dependencies.",
        "See NATIVE for code outside the Cargo scan and SOURCE for source links.",
        *render_attribution(reports),
    ]
    return "\n".join(lines) + "\n"


def generate(toolchain: str) -> None:
    """Refresh the Cargo inventory from the release tag, without building any crates."""
    version, expected = pins(Path("."))
    check_about_version()
    tag = f"v{version}"
    with tempfile.TemporaryDirectory(prefix="monty-notices-") as directory:
        scratch = Path(directory)
        archive = scratch / "monty.tar.gz"
        subprocess.run(
            [
                "curl",
                "-q",
                "-fsSL",
                "--max-time",
                "120",
                "--output",
                str(archive),
                f"https://codeload.github.com/pydantic/monty/tar.gz/refs/tags/{tag}",
            ],
            cwd=scratch,
            check=True,
        )
        with tarfile.open(archive) as sources:
            sources.extractall(scratch, filter="data")
        source = scratch / f"monty-{version}"
        env = {**os.environ, "CARGO_HOME": str(scratch / "cargo"), "RUSTUP_TOOLCHAIN": toolchain}
        reports = {}
        for component, crate in COMPONENTS.items():
            args = ["--manifest-path", str(source / "crates" / crate / "Cargo.toml"), "--locked"]
            if component == "client":
                args.extend(("--features", "pyo3/extension-module"))
            for arch, report in scan_targets(args, ABOUT_CONFIG, scratch, env).items():
                reports[f"{component} linux/{arch}"] = report
        lock_digest = hashlib.sha256((source / "Cargo.lock").read_bytes()).hexdigest()
        (BUNDLE / "THIRD_PARTY").write_text(render(tag, lock_digest, reports), encoding="utf-8")
        shutil.copyfile(source / "LICENSE", BUNDLE / "LICENSE")
        (BUNDLE / "PINS").write_text(expected, encoding="utf-8")


def main() -> None:
    """Run the offline check or refresh the graph with a locally installed Rust toolchain."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--generate", metavar="TOOLCHAIN")
    args = parser.parse_args()
    try:
        if args.generate:
            generate(args.generate)
        print(f"Verified notice bundle for Monty v{check()}")
    except (OSError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as exc:
        parser.exit(1, f"Monty notice check failed: {exc}\n")


if __name__ == "__main__":
    main()
