"""Shared checks and formatting for notices from locked Cargo graphs."""

import json
import re
import subprocess
from collections import defaultdict
from pathlib import Path

ABOUT_VERSION = "0.9.2"
TARGETS = {
    "amd64": "x86_64-unknown-linux-gnu",
    "arm64": "aarch64-unknown-linux-gnu",
}


def read_pin(path: Path, pattern: str) -> str:
    """Require exactly one matching pin in a build input."""
    matches = re.findall(pattern, path.read_text(encoding="utf-8"), re.MULTILINE)
    if len(matches) != 1:
        raise ValueError(f"expected one {pattern} in {path}")
    return matches[0]


def check_bundle(bundle: Path, files: tuple[str, ...], expected: str) -> None:
    """Verify the packaged files and their reviewed input pins."""
    if sorted(file.name for file in bundle.iterdir()) != sorted(files):
        raise ValueError(f"{bundle} must contain {', '.join(files)}")
    for name in files:
        file = bundle / name
        if file.is_symlink() or not file.is_file() or not file.stat().st_size:
            raise ValueError(f"expected nonempty regular file {file}")
    if (bundle / "PINS").read_text(encoding="utf-8") != expected:
        raise ValueError(f"{bundle.name.title()} binary pins changed. Review docs/release.md")


def check_about_version() -> None:
    """Require the pinned version of the notice scanner."""
    installed = subprocess.check_output(["cargo", "about", "--version"], text=True).strip()
    if installed != f"cargo-about {ABOUT_VERSION}":
        raise ValueError(f"install cargo-about {ABOUT_VERSION} before regeneration")


def scan_targets(
    args: list[str],
    config: Path,
    scratch: Path,
    env: dict[str, str],
    reviewed_unknown: frozenset[tuple[str, str]] = frozenset(),
) -> dict[str, dict]:
    """Read locked metadata and scan each target without building or running build scripts."""
    subprocess.run(
        ["cargo", "metadata", "--format-version", "1", *args],
        cwd=scratch,
        env=env,
        stdout=subprocess.DEVNULL,
        check=True,
    )
    reports = {}
    for arch, target in TARGETS.items():
        output = subprocess.check_output(
            [
                "cargo",
                "about",
                "generate",
                *args,
                "--offline",
                "--fail",
                "--format",
                "json",
                "--config",
                str(config.resolve()),
                "--target",
                target,
            ],
            cwd=scratch,
            env=env,
        )
        report = json.loads(output)
        unknown = {
            (entry["package"]["name"], entry["package"]["version"])
            for entry in report["crates"]
            if entry["license"] == "Unknown"
        }
        if unknown - reviewed_unknown:
            raise ValueError(f"unclassified licenses for {target}: {sorted(unknown)}")
        reports[arch] = report
    return reports


def render_attribution(reports: dict[str, dict]) -> list[str]:
    """Deduplicate exact license texts and preserve attribution to each report's crates."""
    attribution = defaultdict(lambda: defaultdict(set))
    for label, report in reports.items():
        for license in report["licenses"]:
            for used in license["used_by"]:
                crate = used["crate"]
                name = f"{crate['name']} {crate['version']}"
                if crate["source"] and crate["source"].startswith("registry+"):
                    name += f" (https://crates.io/crates/{crate['name']}/{crate['version']})"
                attribution[license["id"], license["text"]][name].add(label)
    lines = []
    for (identifier, license_text), crates in sorted(attribution.items()):
        lines.extend(("", f"=== {identifier} ==="))
        lines.extend(
            f"- {crate} [{', '.join(sorted(labels))}]" for crate, labels in sorted(crates.items())
        )
        lines.extend(("", license_text.rstrip("\n")))
    return lines
