import hashlib
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import deno_notices
import monty_notices
import notices
import release


class VersionTests(unittest.TestCase):
    def test_source_archive_ignores_ci_variables(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            source = root / "internal/version/version.go"
            source.parent.mkdir(parents=True)
            source.write_text('var Version = "1.0.0"\n')
            script = Path("scripts/version.sh").resolve()
            env = {**os.environ, "CI_COMMIT_TAG": "v2.0.0", "CI_COMMIT_SHORT_SHA": "0123abcd"}

            self.assertEqual(release.output("sh", str(script), cwd=root, env=env), "1.0.0")

    def test_development_build_keeps_the_source_version(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            source = root / "internal/version/version.go"
            source.parent.mkdir(parents=True)
            source.write_text('var Version = "1.0.0"\n')
            script = Path("scripts/version.sh").resolve()

            result = release.output("sh", str(script), "--commit", "0123abcd", cwd=root)

            self.assertEqual(result, "1.0.0-dev+0123abcd")


class ExecuteTests(unittest.TestCase):
    def test_success_prints_expected_result(self):
        output = release.output(
            "python3", "scripts/check-execute.py", "python", input='{"result":2,"ok":true}'
        )
        self.assertEqual(output, "python execute returned ok with result 2")

    def test_a_wrong_result_or_error_cannot_pass(self):
        for response in ('{"result":1,"ok":true}', '{"result":2,"ok":false}'):
            with self.subTest(response=response), self.assertRaises(subprocess.CalledProcessError):
                release.output(
                    "python3",
                    "scripts/check-execute.py",
                    "typescript",
                    input=response,
                    stderr=subprocess.DEVNULL,
                )


class NoticeTests(unittest.TestCase):
    def test_unclassified_or_incompatible_licenses_fail_closed(self):
        for licenses in ([], ["GPL-2.0-only"], ["MIT", "AGPL-3.0-only"]):
            with (
                self.subTest(licenses=licenses),
                self.assertRaisesRegex(ValueError, "policy rejects"),
            ):
                notices.require_compatible("test dependency", licenses)

    def test_runtime_pin_change_requires_review(self):
        policy = json.loads(notices.POLICY.read_text())["runtime"]
        with (
            patch.object(notices, "runtime_pins", return_value={"changed": "true"}),
            self.assertRaisesRegex(ValueError, "Shipped runtime pins changed"),
        ):
            notices.runtime_notice(policy)


class ArchiveTests(unittest.TestCase):
    def test_includes_license_files_and_executable(self):
        with tempfile.TemporaryDirectory() as scratch:
            binary = Path(scratch) / "pneumatube"
            binary.write_bytes(b"test binary")
            path = Path(scratch) / "archive.tar.gz"

            release.cli_archive(binary, path)

            with tarfile.open(path) as archive:
                self.assertEqual(
                    archive.getnames(), ["pneumatube", "LICENSE", "NOTICE", "THIRD_PARTY_NOTICES"]
                )
                self.assertEqual(archive.getmember("pneumatube").mode, 0o755)
                self.assertEqual(archive.extractfile("pneumatube").read(), b"test binary")

    def test_archive_sbom_uses_file_digest_and_linked_module(self):
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / "archive.tar.gz"
            path.write_bytes(b"test archive")

            sbom = release.archive_sbom(
                path, "1.0.0", "go1.26.12", [("example.org/module", "v1.0.0")]
            )

            self.assertEqual(sbom["metadata"]["component"]["version"], "1.0.0")
            self.assertEqual(sbom["components"][1]["purl"], "pkg:golang/example.org/module@v1.0.0")
            self.assertEqual(
                sbom["metadata"]["component"]["hashes"],
                [{"alg": "SHA-256", "content": hashlib.sha256(b"test archive").hexdigest()}],
            )


class DenoNoticesTests(unittest.TestCase):
    def test_rejects_unreviewed_version_from_either_build_file(self) -> None:
        for filenames in (("Makefile",), ("Dockerfile",), ("Makefile", "Dockerfile")):
            with (
                self.subTest(filenames=filenames),
                tempfile.TemporaryDirectory() as scratch,
            ):
                root = Path(scratch)
                shutil.copytree(deno_notices.BUNDLE, root / deno_notices.BUNDLE)
                version, _ = deno_notices.pins(Path("."))
                for name in ("Makefile", "Dockerfile"):
                    text = Path(name).read_text()
                    if name in filenames:
                        text = text.replace(version, "999.9.9")
                    (root / name).write_text(text)
                with self.assertRaisesRegex(
                    ValueError, "DENO_VERSION differs|Deno binary pins changed"
                ):
                    deno_notices.check(root)


class MontyNoticesTests(unittest.TestCase):
    def test_rejects_stale_wheel_or_build_pins(self) -> None:
        for filename, original, changed, error in (
            (
                "Makefile",
                "MONTY_VERSION := ",
                "MONTY_VERSION := 99",
                "MONTY_VERSION differs|differs from MONTY_VERSION",
            ),
            ("Dockerfile", "--python-version 3.13", "--python-version 3.14", "binary pins changed"),
            ("requirements-monty.txt", "--hash=sha256:", "--hash=sha256:1", "binary pins changed"),
        ):
            with self.subTest(filename=filename), tempfile.TemporaryDirectory() as scratch:
                root = Path(scratch)
                shutil.copytree(monty_notices.BUNDLE, root / monty_notices.BUNDLE)
                for name in ("Makefile", "Dockerfile", "requirements-monty.txt"):
                    shutil.copyfile(name, root / name)
                path = root / filename
                path.write_text(path.read_text().replace(original, changed, 1))
                with self.assertRaisesRegex(ValueError, error):
                    monty_notices.check(root)


if __name__ == "__main__":
    unittest.main()
