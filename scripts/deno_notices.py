"""Generate or check the committed license bundle for the two Linux Deno binaries."""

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

BUNDLE = Path("licenses/deno")
ABOUT_CONFIG = Path("ci/deno-about.toml")
# Deno's Linux release workflow enables this feature and rebuilds Rust std.
FEATURE = "deno/panic-trace-frame-pointer"
FILES = ("LICENSE", "NATIVE", "PINS", "RUST-STD.html", "SOURCE", "THIRD_PARTY")


def pins(root: Path) -> tuple[str, str]:
    """Return the common version and the exact Linux binary archive identifiers."""
    makefile, dockerfile = root / "Makefile", root / "Dockerfile"
    version_pattern = r"([0-9]+\.[0-9]+\.[0-9]+)$"
    version = read_pin(makefile, r"^DENO_VERSION := " + version_pattern)
    if version != read_pin(dockerfile, r"^ARG DENO_VERSION=" + version_pattern):
        raise ValueError("DENO_VERSION differs between Makefile and Dockerfile")
    text = [f"Deno v{version}"]
    for arch, target in TARGETS.items():
        digest = read_pin(
            makefile,
            rf"^(?:else )?ifeq \(\$\(DENO_PLATFORM\),Linux-{target.split('-')[0]}\)\n"
            rf"DENO_TARGET := {target}\nDENO_SHA256 := ([a-f0-9]{{64}})$",
        )
        if digest != read_pin(dockerfile, rf"^ARG DENO_SHA256_{arch.upper()}=([a-f0-9]{{64}})$"):
            raise ValueError(f"Deno linux/{arch} SHA-256 differs between Makefile and Dockerfile")
        text.append(f"{digest}  deno-{target}.zip")
    return version, "\n".join(text) + "\n"


def check(root: Path = Path(".")) -> str:
    """Validate filenames, reviewed versions and binary pins without network access."""
    version, expected = pins(root)
    bundle = root / BUNDLE
    check_bundle(bundle, FILES, expected)
    for name in ("NATIVE", "SOURCE", "THIRD_PARTY"):
        first_line = (bundle / name).read_text(encoding="utf-8").splitlines()[0]
        if first_line != f"Deno v{version}":
            raise ValueError(f"{name} is stale for Deno v{version}. See docs/release.md")
    return version


def render(version: str, lock_digest: str, reports: dict[str, dict]) -> str:
    """Deduplicate exact license texts while retaining their target and crate attribution."""
    lines = [
        f"Deno v{version}",
        f"Source: https://github.com/denoland/deno/tree/v{version}",
        f"Cargo.lock SHA-256: {lock_digest}",
        f"Generated with cargo-about {ABOUT_VERSION}, targeting the Deno CLI on Linux.",
        f"Targets: {', '.join(TARGETS.values())}. Feature: {FEATURE}.",
        "Development-only dependencies are omitted. The graph includes build dependencies.",
        "libuv-sys-lite 1.48.4 has no SPDX declaration. Its packaged text is in NATIVE.",
        "See NATIVE for notices outside the Cargo scan and SOURCE for MPL-2.0 source links.",
    ]
    return "\n".join([*lines, *render_attribution(reports)]) + "\n"


def scan(source: Path, scratch: Path) -> dict[str, dict]:
    """Run cargo metadata and cargo-about without compiling Deno or running its build scripts."""
    manifest = source / "cli/Cargo.toml"
    toolchain = read_pin(source / "rust-toolchain.toml", r'^channel = "([0-9.]+)"$')
    subprocess.run(
        ["rustup", "which", "--toolchain", toolchain, "cargo"],
        cwd=scratch,
        stdout=subprocess.DEVNULL,
        check=True,
    )
    env = {**os.environ, "CARGO_HOME": str(scratch / "cargo"), "RUSTUP_TOOLCHAIN": toolchain}
    args = ["--manifest-path", str(manifest), "--locked", "--features", FEATURE]
    return scan_targets(args, ABOUT_CONFIG, scratch, env, frozenset({("libuv-sys-lite", "1.48.4")}))


def generate() -> None:
    """Refresh the Cargo report from the pinned tag in an isolated temporary directory."""
    version, expected = pins(Path("."))
    check_about_version()
    with tempfile.TemporaryDirectory(prefix="deno-notices-") as directory:
        scratch = Path(directory)
        archive = scratch / "deno.tar.gz"
        subprocess.run(
            [
                "curl",
                "-q",
                "-fsSL",
                "--max-time",
                "120",
                "--output",
                str(archive),
                f"https://codeload.github.com/denoland/deno/tar.gz/refs/tags/v{version}",
            ],
            cwd=scratch,
            check=True,
        )
        with tarfile.open(archive) as sources:
            sources.extractall(scratch, filter="data")
        source = scratch / f"deno-{version}"
        reports = scan(source, scratch)
        lock_digest = hashlib.sha256((source / "Cargo.lock").read_bytes()).hexdigest()
        (BUNDLE / "THIRD_PARTY").write_text(render(version, lock_digest, reports), encoding="utf-8")
        shutil.copyfile(source / "LICENSE.md", BUNDLE / "LICENSE")
        (BUNDLE / "PINS").write_text(expected, encoding="utf-8")


def main() -> None:
    """Run the offline check or request an explicit online refresh."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--generate", action="store_true")
    args = parser.parse_args()
    try:
        if args.generate:
            generate()
        print(f"Verified notice bundle for Deno v{check()}")
    except (OSError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as exc:
        parser.exit(1, f"Deno notice check failed: {exc}\n")


if __name__ == "__main__":
    main()
