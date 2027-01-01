# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Tests for deploy/release/check-inputs.sh, the release workflow's check of its inputs."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
SCRIPT = REPO / "deploy" / "release" / "check-inputs.sh"
SHA = "0123456789abcdef0123456789abcdef01234567"
OTHER = "89abcdef0123456789abcdef0123456789abcdef"
UNSET = object()


def check(version, commit, github_sha=SHA, github_ref="refs/heads/main", output=None):
    """Run the script as the workflow does: the file itself, with the inputs in env."""
    env = {"PATH": os.environ["PATH"]}
    if output:
        env["GITHUB_OUTPUT"] = str(output)
    for name, value in (("VERSION", version), ("COMMIT", commit), ("GITHUB_SHA", github_sha), ("GITHUB_REF", github_ref)):
        if value is not UNSET:
            env[name] = value
    return subprocess.run([str(SCRIPT)], env=env, capture_output=True, text=True)


class TestReleaseCheckInputs(unittest.TestCase):
    def assert_refused(self, result, wanted):
        """One output line, an ::error:: command, so no input can add a workflow command of its own."""
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(result.stderr, "")
        lines = result.stdout.splitlines()
        self.assertEqual(len(lines), 1, result.stdout)
        self.assertTrue(lines[0].startswith("::error::"), result.stdout)
        self.assertIn(wanted, lines[0])

    def test_is_executable_in_git(self):
        # The workflow runs the file directly, so git must keep its executable bit.
        out = subprocess.run(
            ["git", "ls-files", "-s", "deploy/release/check-inputs.sh"],
            cwd=REPO, capture_output=True, text=True, check=True,
        ).stdout
        self.assertTrue(out.startswith("100755 "), out)

    def test_accepts_a_version_and_the_runs_commit(self):
        for version in ("v0.1.5", "v0.0.0", "v1.20.300"):
            with self.subTest(version=version):
                result = check(version, SHA)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(result.stdout, f"inputs: version {version}, commit {SHA}\n")
                self.assertEqual(result.stderr, "")

    def test_only_stable_versions_become_latest(self):
        for version, beta, latest in (("v0.2.0-beta.1", "true", "false"), ("v0.2.0", "false", "true")):
            with self.subTest(version=version), tempfile.TemporaryDirectory() as tmp:
                output = Path(tmp) / "outputs"
                output.touch()
                result = check(version, SHA, output=output)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(output.read_text(), f"prerelease={beta}\nlatest={latest}\n")

    def test_refuses_invalid_betas(self):
        for suffix in ("-beta", "-beta.0", "-beta.01", "-beta.-1", "-beta.1.extra", "-beta.1+build"):
            with self.subTest(suffix=suffix):
                self.assert_refused(check("v0.2.0" + suffix, SHA), "is not vX.Y.Z")

    def test_refuses_a_commit_other_than_the_runs(self):
        result = check("v0.1.5", OTHER)
        self.assert_refused(result, f"this run checked out {SHA}, the tip of refs/heads/main when GitHub took the dispatch, but its commit input is {OTHER}")
        self.assertIn("git rev-parse github/main", result.stdout)

    def test_names_the_ref_a_mismatched_run_was_started_on(self):
        # A run started on another branch builds that branch's tip, so the message must not call it main's.
        result = check("v0.1.5", OTHER, github_ref="refs/heads/feature")
        self.assert_refused(result, f"this run checked out {SHA}, the tip of refs/heads/feature when GitHub took the dispatch")
        self.assertIn("started on main", result.stdout)

    def test_refuses_a_commit_that_is_not_a_full_lowercase_sha(self):
        for commit in ("", SHA[:12], SHA.upper(), SHA + "0", "g" * 40, SHA + "; echo pwned"):
            with self.subTest(commit=commit):
                self.assert_refused(check("v0.1.5", commit), "is not a full 40-digit lowercase hex SHA")

    def test_refuses_a_missing_commit(self):
        self.assert_refused(check("v0.1.5", UNSET), "commit '' is not a full 40-digit lowercase hex SHA")

    def test_refuses_a_version_not_vxyz(self):
        for version in ("", "0.1.5", "v0.01.5", "v0.1", "v0.1.5-rc1", "V0.1.5", 'v1.2.3"; echo pwned; "'):
            with self.subTest(version=version):
                self.assert_refused(check(version, SHA), "is not vX.Y.Z")

    def test_refuses_a_missing_version(self):
        self.assert_refused(check(UNSET, SHA), "version '' is not vX.Y.Z")

    def test_never_prints_an_input_with_a_control_character(self):
        for name, version, commit in (
            ("version", "v0.1.5\n::warning::x", SHA),
            ("commit", "v0.1.5", SHA + "\n::warning::x"),
            ("version", "v0.1.5\r::warning::x", SHA),
            ("version", "v0.1.5\x1b[31m", SHA),
        ):
            with self.subTest(name=name, version=version, commit=commit):
                result = check(version, commit)
                self.assert_refused(result, f"{name} holds a control character, so it is not shown")
                self.assertNotIn("::warning::", result.stdout)

    def test_refuses_an_unset_or_empty_github_sha(self):
        for github_sha in (UNSET, ""):
            with self.subTest(github_sha=github_sha):
                self.assert_refused(check("v0.1.5", SHA, github_sha), "GITHUB_SHA is unset or not a full SHA")


if __name__ == "__main__":
    unittest.main()
