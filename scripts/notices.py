"""Generate notices from shipped Go package graphs and reviewed runtime pins."""

import argparse
import hashlib
import json
import os
import re
import subprocess
from collections import defaultdict
from pathlib import Path

import release

POLICY = Path("ci/licenses.json")
EXTERNAL_TEXT = Path("ci/runtime-licenses.txt")
NOTICES = Path("THIRD_PARTY_NOTICES")
PERMITTED = frozenset(
    {
        "Apache-2.0",
        "BSD-2-Clause",
        "BSD-3-Clause",
        "MIT",
        "PSF-2.0",
        "Python-2.0.1",
        "Unicode-3.0",
        "Zlib",
        "ISC",
        "CC0-1.0",
    }
)


def require_compatible(name, licenses):
    if not licenses or set(licenses) - PERMITTED:
        raise ValueError(f"License policy rejects {name}: {', '.join(licenses) or 'unclassified'}")


def linked_modules(system, arch, commands):
    lines = release.output(
        "go",
        "list",
        "-buildvcs=false",
        "-mod=readonly",
        "-deps",
        "-f",
        "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{if .Replace}}\treplaced{{end}}{{end}}{{end}}",
        *commands,
        env={**os.environ, "CGO_ENABLED": "0", "GOOS": system, "GOARCH": arch},
    )
    return {tuple(line.split("\t")) for line in lines.splitlines() if line.strip()}


def module_inputs():
    yield (
        "Go standard library",
        release.output("go", "env", "GOVERSION"),
        Path(release.output("go", "env", "GOROOT")),
    )
    modules = set()
    for system in release.OS_NAMES:
        commands = ["./cmd/pneumatube"]
        if system == "linux":
            commands.append("./cmd/fakemcp")
        for arch in release.ARCHES:
            modules.update(linked_modules(system, arch, commands))
    for entry in sorted(modules):
        if len(entry) != 3:
            raise ValueError(f"Release binaries cannot contain replaced module {entry[0]}")
        name, version, directory = entry
        yield name, version, Path(directory)


def license_files(path):
    return {
        file.name: release.sha256(file)
        for file in sorted(path.iterdir())
        if file.is_file()
        and file.name.lower().startswith(("license", "notice", "copying", "patents"))
    }


def modules_notice(policy):
    groups = defaultdict(list)
    content = {}
    summary = []
    for name, version, directory in module_inputs():
        entry = policy.get(name)
        if entry is None:
            raise ValueError(f"Unreviewed Go license: {name} {version}")
        require_compatible(name, entry["licenses"])
        files = license_files(directory)
        if not files or files != entry["files"]:
            raise ValueError(f"License text changed for {name} {version}; review ci/licenses.json")
        component = f"{name} {version}"
        summary.append(f"- {component} [{', '.join(entry['licenses'])}]")
        for filename, digest in files.items():
            groups[digest].append(f"{component} ({filename})")
            content[digest] = (directory / filename).read_text(encoding="utf-8").strip()
    return summary + [
        f"\nApplies to: {', '.join(groups[digest])}\n\n{content[digest]}"
        for digest in sorted(groups)
    ]


def runtime_pins():
    dockerfile = Path("Dockerfile").read_text()
    guest = Path("deploy/cpython/Dockerfile").read_text()
    args = dict(re.findall(r"^ARG ([A-Z0-9_]+)=(\S+)$", f"{dockerfile}\n{guest}", re.M))
    wheels = Path("requirements-monty.txt").read_text()
    return {
        "deno": {
            key: args[key] for key in ("DENO_VERSION", "DENO_SHA256_AMD64", "DENO_SHA256_ARM64")
        },
        "wheels": re.findall(r"^([\w-]+)==(\S+)", wheels, re.M),
        "wheel_hashes": re.findall(r"--hash=sha256:([a-f0-9]{64})", wheels),
        "bases": {
            key: args[key]
            for key in (
                "DISPATCHER_BASE_IMAGE",
                "RUNNER_BASE_IMAGE",
                "PYTHON_RUNNER_BASE_IMAGE",
                "PYTHON_BASE",
            )
        },
    }


def runtime_notice(policy):
    pins = runtime_pins()
    fingerprints = runtime_fingerprints(pins)
    if fingerprints["pin_sha256"] != policy["pin_sha256"]:
        raise ValueError(
            "Shipped runtime pins changed; review ci/licenses.json and ci/runtime-licenses.txt"
        )
    if fingerprints["notice_sha256"] != policy["notice_sha256"]:
        raise ValueError("Reviewed runtime license text changed; review ci/licenses.json")
    components = {"Deno": pins["deno"]["DENO_VERSION"], **dict(pins["wheels"])}
    lines = []
    for name, version in components.items():
        licenses = policy["licenses"].get(name, [])
        require_compatible(name, licenses)
        lines.append(f"- {name} {version} [{', '.join(licenses)}]")
    lines.extend(f"- {ref}" for ref in sorted(set(pins["bases"].values())))
    return lines + ["", EXTERNAL_TEXT.read_text(encoding="utf-8").rstrip()]


def runtime_fingerprints(pins):
    serialized = json.dumps(pins, sort_keys=True).encode()
    return {
        "pin_sha256": hashlib.sha256(serialized).hexdigest(),
        "notice_sha256": release.sha256(EXTERNAL_TEXT),
    }


def generate():
    policy = json.loads(POLICY.read_text(encoding="utf-8"))
    return "\n".join(
        [
            "Pneumatube third-party notices",
            "Generated by scripts/notices.py. See docs/release.md for how to update this file.",
            "",
            "Container runtimes and bases",
            *runtime_notice(policy["runtime"]),
            "",
            "Go code linked into the CLI, runner, dispatcher and fake upstream",
            *modules_notice(policy["go"]),
            "",
        ]
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true")
    mode.add_argument(
        "--fingerprints", action="store_true", help="print inputs for a license review"
    )
    args = parser.parse_args()
    try:
        if args.fingerprints:
            print(
                json.dumps(
                    {
                        "go": {
                            name: {"version": version, "files": license_files(directory)}
                            for name, version, directory in module_inputs()
                        },
                        "runtime": runtime_fingerprints(runtime_pins()),
                    },
                    indent=2,
                    sort_keys=True,
                )
            )
            return
        data = generate()
        if args.check:
            if not NOTICES.is_file() or NOTICES.read_text(encoding="utf-8") != data:
                raise ValueError("THIRD_PARTY_NOTICES is out of date; run make notices")
        else:
            NOTICES.write_text(data, encoding="utf-8")
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f"Third-party notice check failed: {exc}\n")


if __name__ == "__main__":
    main()
