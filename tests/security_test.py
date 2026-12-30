"""Offline negative controls for the checks that allow an archive to be published."""
import hashlib
import io
import json
import subprocess
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

import codeql
import release
import sbom
import vulndb


class SecurityTest(unittest.TestCase):
    def test_go_toolchain_alignment(self):
        version = Path(".github/go-version").read_text().strip()
        self.assertIn(f"toolchain go{version}", Path("go.mod").read_text().splitlines())
        builder = Path("Dockerfile").read_text().splitlines()[0]
        self.assertTrue(builder.startswith(f"FROM golang:{version}-"))
        self.assertRegex(builder, r"@sha256:[0-9a-f]{64} AS build$")

    def test_codeql_policy(self):
        rule = {"id": "go/example", "properties": {"security-severity": "7.0"}}
        run = {"tool": {"driver": {"name": "CodeQL"}, "extensions": [{"rules": [rule]}]},
               "results": [], "invocations": [{"executionSuccessful": True}]}
        data = {"version": "2.1.0", "runs": [run]}
        self.assertEqual(codeql.findings(data), (0, set()))
        run["results"].append({"ruleId": "go/example"})
        self.assertEqual(codeql.findings(data), (1, {"go/example"}))
        rule["properties"]["security-severity"] = "6.9"
        self.assertEqual(codeql.findings(data), (1, set()))
        run["invocations"][0]["executionSuccessful"] = False
        with self.assertRaises(ValueError):
            codeql.findings(data)
        data["runs"].clear()
        with self.assertRaises(ValueError):
            codeql.findings(data)


class ReleaseTest(unittest.TestCase):
    def test_archives(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(ValueError, "four platform"):
                release.verify(root, root, "v1", "abc")
            archive = root / "one.tar.gz"
            for members in (["packetd", "extra"], ["different"], ["packetd"]):
                with tarfile.open(archive, "w:gz") as tar:
                    for name in members:
                        entry = tarfile.TarInfo(name)
                        entry.size = 1
                        entry.mode = 0o755
                        tar.addfile(entry, io.BytesIO(b"x"))
                checksum = root / "one.tar.gz.sha256"
                checksum.write_text(hashlib.sha256(archive.read_bytes()).hexdigest() + "  one.tar.gz\n")
                dest = root / "linux" / "packetd"
                if len(members) > 1 or members[0] != "packetd":
                    with self.assertRaisesRegex(ValueError, "contents"):
                        release.unpack(archive, dest)
                else:
                    release.unpack(archive, dest)
                    self.assertEqual(dest.read_bytes(), b"x")
                    checksum.write_text("wrong")
                    with self.assertRaisesRegex(ValueError, "checksum"):
                        release.unpack(archive, dest)

    def test_wrong_architecture_commit_or_version(self):
        info = """packetd: go1.27.5
build	GOOS=linux
build	GOARCH=arm64
build	CGO_ENABLED=1
build	vcs.revision=abc
build	-ldflags="-X github.com/packetd/packetd/common.buildHash=abc -X github.com/packetd/packetd/common.buildVersion=v1"
"""
        expected = ["linux-arm64", "1.27.5", "abc", "v1"]
        release.check_build(info, *expected)
        for idx, wrong in enumerate(["linux-amd64", "1.27.4", "ab", "v2"]):
            args = expected.copy()
            args[idx] = wrong
            with self.assertRaises(ValueError):
                release.check_build(info, *args)

    def test_database_mismatch(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(vulndb, "fetch"):
            root = Path(tmp)
            (root / "official.json").write_text('{"modified":"2026-01-01T00:00:00Z"}')
            with zipfile.ZipFile(root / "vulndb.zip", "w") as db:
                db.writestr("index/db.json", '{"modified":"2025-01-01T00:00:00Z"}')
            with self.assertRaisesRegex(ValueError, "differs"):
                vulndb.snapshot(root)

    def test_missing_inventory(self):
        with self.assertRaisesRegex(ValueError, "inventory"):
            sbom.inventory({"bomFormat": "CycloneDX", "specVersion": "1.7", "components": []})
        info = "packetd: go1.27.5\n\tdep\texample.org/test\tv1.1.0"
        packages = {("stdlib", "v1.27.5"), ("example.org/test", "v1.0.0")}
        with self.assertRaisesRegex(ValueError, "dependencies"):
            sbom.check_modules(info, packages)
        packages.add(("example.org/test", "v1.1.0"))
        sbom.check_modules(info, packages)

    def test_image_coverage_and_fix_status(self):
        report = {"Metadata": {"ImageID": "abc", "OS": {"Family": "debian"}}, "Results": [
            {"Type": "debian", "Packages": [{"Name": "libpcap0.8"}], "Vulnerabilities": [
                {"Severity": "HIGH", "FixedVersion": "1.2"}, {"Severity": "CRITICAL"},
                {"Severity": "LOW", "FixedVersion": "1.2"}]},
            {"Type": "gobinary", "Target": "usr/local/bin/packetd", "Packages": [{"Name": "go"}]},
        ]}
        cmd = ["jq", "-e", "--arg", "id", "abc", "-f", "tests/image-policy.jq"]
        policy = json.loads(subprocess.check_output(cmd, input=json.dumps(report).encode()))
        self.assertEqual([item["Severity"] for item in policy["blocking"]], ["HIGH"])
        self.assertEqual([item["Severity"] for item in policy["no_fix"]], ["CRITICAL"])
        report["Results"].pop()
        result = subprocess.run(cmd, input=json.dumps(report).encode(), capture_output=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"packetd Go modules", result.stderr)


if __name__ == "__main__":
    unittest.main()
