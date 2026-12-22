# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Tests for deploy/release/check-inputs.sh, the release workflow's check of its inputs."""

import os
import subprocess
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent.parent / "deploy" / "release" / "check-inputs.sh"
SHA = "0123456789abcdef0123456789abcdef01234567"
OTHER = "89abcdef0123456789abcdef0123456789abcdef"


def check(version, commit, github_sha=SHA):
    env = {"PATH": os.environ["PATH"], "GITHUB_SHA": github_sha}
    if version is not None:
        env["VERSION"] = version
    if commit is not None:
        env["COMMIT"] = commit
    return subprocess.run(["bash", str(SCRIPT)], env=env, capture_output=True, text=True)


class TestReleaseCheckInputs(unittest.TestCase):
    def assert_refused(self, result, wanted):
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertTrue(result.stdout.startswith("::error::"), result.stdout)
        self.assertIn(wanted, result.stdout)
        self.assertEqual(result.stderr, "")

    def test_accepts_a_version_and_the_runs_commit(self):
        for version in ("v0.1.5", "v0.0.0", "v1.20.300"):
            with self.subTest(version=version):
                result = check(version, SHA)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(result.stdout, f"inputs: version {version}, commit {SHA}\n")
                self.assertEqual(result.stderr, "")

    def test_refuses_a_commit_other_than_the_runs(self):
        result = check("v0.1.5", OTHER)
        self.assert_refused(result, f"this run checked out {SHA}, but its commit input is {OTHER}")

    def test_refuses_a_commit_that_is_not_a_full_lowercase_sha(self):
        for commit in ("", SHA[:12], SHA.upper(), SHA + "0", "g" * 40, SHA + "; echo pwned"):
            with self.subTest(commit=commit):
                self.assert_refused(check("v0.1.5", commit), f"commit '{commit}' is not a full 40-digit lowercase hex SHA")

    def test_refuses_a_missing_commit(self):
        self.assert_refused(check("v0.1.5", None), "commit '' is not a full 40-digit lowercase hex SHA")

    def test_refuses_a_version_not_vxyz(self):
        for version in ("", "0.1.5", "v0.01.5", "v0.1", "v0.1.5-rc1", "V0.1.5", 'v1.2.3"; echo pwned; "'):
            with self.subTest(version=version):
                self.assert_refused(check(version, SHA), f"version '{version}' is not vX.Y.Z")

    def test_refuses_a_missing_version(self):
        self.assert_refused(check(None, SHA), "version '' is not vX.Y.Z")


if __name__ == "__main__":
    unittest.main()
