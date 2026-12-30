"""Build CLI archives and their checksums and SBOMs."""

import argparse
import gzip
import hashlib
import json
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path

ARCHES = ("amd64", "arm64")
OS_NAMES = ("linux", "darwin")
LICENSE_FILES = ("LICENSE", "NOTICE", "THIRD_PARTY_NOTICES")
MODULE = "github.com/maxfield-allison/pneumatube"
ARCHIVES = Path("archives")


def output(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def version():
    resolved = output("sh", "scripts/version.sh")
    if not resolved:
        raise ValueError("internal/version did not supply a version")
    return resolved


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def write_json(path, document):
    path.write_text(json.dumps(document, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def go_build_info(binary):
    lines = output("go", "version", "-m", str(binary)).splitlines()
    toolchain = lines[0].rsplit(maxsplit=1)[1]
    dependencies = []
    settings = {}
    for line in lines[1:]:
        fields = line.strip().split("\t")
        if fields[0] == "dep":
            dependencies.append(tuple(fields[1:3]))
        if fields[0] == "=>":
            raise ValueError("release binaries cannot contain replaced modules")
        if fields[0] == "build":
            key, value = fields[1].split("=", 1)
            settings[key] = value
    return toolchain, dependencies, settings


def write_tar_gz(path: Path, files: list[Path], executable: Path | None = None) -> None:
    """Write a reproducible archive with flat member names and fixed permissions."""
    with (
        path.open("wb") as stream,
        gzip.GzipFile(filename="", fileobj=stream, mode="wb", mtime=0) as compressed,
        tarfile.open(fileobj=compressed, mode="w|", format=tarfile.USTAR_FORMAT) as archive,
    ):
        for file in files:
            member = tarfile.TarInfo(file.name)
            member.mode = 0o755 if file == executable else 0o644
            member.size = file.stat().st_size
            with file.open("rb") as contents:
                archive.addfile(member, contents)


def cli_archive(binary, path):
    write_tar_gz(path, [binary, *(Path(name) for name in LICENSE_FILES)], executable=binary)


def archive_sbom(path, release_version, toolchain, dependencies):
    return {
        "bomFormat": "CycloneDX",
        "specVersion": "1.6",
        "version": 1,
        "metadata": {
            "component": {
                "type": "application",
                "name": "pneumatube",
                "version": release_version,
                "hashes": [{"alg": "SHA-256", "content": sha256(path)}],
            },
        },
        "components": [
            {
                "type": "library",
                "name": "Go standard library",
                "version": toolchain.removeprefix("go"),
            },
            *[
                {
                    "type": "library",
                    "name": name,
                    "version": value,
                    "purl": f"pkg:golang/{name}@{value}",
                }
                for name, value in sorted(dependencies)
            ],
        ],
    }


def archive_candidates(release_version: str) -> None:
    ARCHIVES.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory() as scratch:
        binary = Path(scratch) / "pneumatube"
        for system in OS_NAMES:
            for arch in ARCHES:
                path = ARCHIVES / f"pneumatube-{release_version}-{system}-{arch}.tar.gz"
                env = {**os.environ, "CGO_ENABLED": "0", "GOOS": system, "GOARCH": arch}
                subprocess.run(
                    [
                        "go",
                        "build",
                        "-trimpath",
                        "-buildvcs=false",
                        "-ldflags",
                        f"-s -w -X {MODULE}/internal/version.Version={release_version}",
                        "-o",
                        str(binary),
                        "./cmd/pneumatube",
                    ],
                    env=env,
                    check=True,
                )
                toolchain, dependencies, settings = go_build_info(binary)
                if (settings["GOOS"], settings["GOARCH"], settings["CGO_ENABLED"]) != (
                    system,
                    arch,
                    "0",
                ):
                    raise ValueError(f"build produced an unexpected platform for {path.name}")
                cli_archive(binary, path)
                write_json(
                    path.with_suffix(".gz.cdx.json"),
                    archive_sbom(path, release_version, toolchain, dependencies),
                )
    write_checksums(ARCHIVES, sorted(ARCHIVES.glob("*.tar.gz")))


def write_checksums(directory, files):
    (directory / "SHA256SUMS").write_text(
        "".join(f"{sha256(path)}  {path.name}\n" for path in files), encoding="utf-8"
    )


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["archives"])
    parser.parse_args()
    try:
        archive_candidates(version())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f"Release check failed: {exc}\n")


if __name__ == "__main__":
    main()
