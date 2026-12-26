# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import io
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import pre_commit_check


GOOD_GO = (
    "// Copyright 2026 Gavin Carothers\n"
    "// SPDX-License-Identifier: Apache-2.0\n"
    "\n"
    "package demo\n"
    "\n"
    "func Add(a, b int) int {\n"
    "\treturn a + b\n"
    "}\n"
)

BAD_FMT_GO = (
    "// Copyright 2026 Gavin Carothers\n"
    "// SPDX-License-Identifier: Apache-2.0\n"
    "\n"
    "package demo\n"
    "func Add(a,b int) int {return a+b}\n"
)

NO_SPDX_GO = (
    "package demo\n"
    "\n"
    "func Add(a, b int) int {\n"
    "\treturn a + b\n"
    "}\n"
)

GOOD_SWIFT_MANIFEST = (
    "// swift-tools-version: 6.2\n"
    "// SPDX-License-Identifier: Apache-2.0\n"
    "// Copyright 2026 Gavin Carothers\n"
    "let x = 1\n"
)

NO_SPDX_SWIFT = "let x = 1\n"


def _git(repo: Path, *args: str) -> None:
    subprocess.run(
        ["git", *args],
        cwd=repo,
        check=True,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )


def _init_repo(repo: Path) -> None:
    _git(repo, "init", "-b", "main")
    _git(repo, "config", "user.name", "Test")
    _git(repo, "config", "user.email", "test@example.com")


class TestPreCommitCheck(unittest.TestCase):
    def test_accepts_formatted_spdx_go_and_swift(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            (repo / "a.go").write_text(GOOD_GO, encoding="utf-8")
            (repo / "Package.swift").write_text(GOOD_SWIFT_MANIFEST, encoding="utf-8")
            _git(repo, "add", "a.go", "Package.swift")
            self.assertEqual(pre_commit_check.check_staged(repo), [])

    def test_rejects_missing_spdx_in_go_and_swift(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            (repo / "no_spdx.go").write_text(NO_SPDX_GO, encoding="utf-8")
            (repo / "NoSpdx.swift").write_text(NO_SPDX_SWIFT, encoding="utf-8")
            _git(repo, "add", "no_spdx.go", "NoSpdx.swift")
            errors = pre_commit_check.check_staged(repo)
            joined = "\n".join(errors)
            self.assertIn("no_spdx.go", joined)
            self.assertIn("NoSpdx.swift", joined)
            self.assertIn("just license-add", joined)

    def test_rejects_unformatted_staged_go(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            (repo / "bad.go").write_text(BAD_FMT_GO, encoding="utf-8")
            _git(repo, "add", "bad.go")
            errors = pre_commit_check.check_staged(repo)
            self.assertEqual(len(errors), 1)
            self.assertIn("bad.go", errors[0])
            self.assertIn("just check-fix", errors[0])

    def test_checks_staged_blob_not_working_tree(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            f = repo / "partial.go"

            # Stage unformatted blob, then format only in working tree.
            f.write_text(BAD_FMT_GO, encoding="utf-8")
            _git(repo, "add", "partial.go")
            f.write_text(GOOD_GO, encoding="utf-8")
            errors = pre_commit_check.check_staged(repo)
            self.assertEqual(len(errors), 1)
            self.assertIn("partial.go", errors[0])

            # Stage formatted blob, then break formatting only in working tree.
            _git(repo, "add", "partial.go")
            f.write_text(BAD_FMT_GO, encoding="utf-8")
            self.assertEqual(pre_commit_check.check_staged(repo), [])
            # Working tree must not be mutated.
            self.assertEqual(f.read_text(encoding="utf-8"), BAD_FMT_GO)

    def test_ignores_staged_deleted_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            f = repo / "old.go"
            f.write_text(NO_SPDX_GO, encoding="utf-8")
            _git(repo, "add", "old.go")
            _git(repo, "commit", "-m", "init")
            _git(repo, "rm", "old.go")
            self.assertEqual(pre_commit_check.check_staged(repo), [])

    def test_checks_renamed_and_edited_go_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            (repo / "orig.go").write_text(GOOD_GO, encoding="utf-8")
            _git(repo, "add", "orig.go")
            _git(repo, "commit", "-m", "app: initial")
            _git(repo, "mv", "orig.go", "renamed.go")
            # Edit slightly so git still detects rename (R), breaking gofmt.
            (repo / "renamed.go").write_text(BAD_FMT_GO, encoding="utf-8")
            _git(repo, "add", "renamed.go")
            errors = pre_commit_check.check_staged(repo)
            self.assertEqual(len(errors), 1)
            self.assertIn("renamed.go", errors[0])

    def test_cli_returns_nonzero_and_prints_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            _init_repo(repo)
            (repo / "bad.go").write_text(BAD_FMT_GO, encoding="utf-8")
            _git(repo, "add", "bad.go")
            err = io.StringIO()
            with redirect_stderr(err):
                rc = pre_commit_check.main(["--repo", str(repo)])
            self.assertEqual(rc, 1)
            self.assertIn("bad.go", err.getvalue())


if __name__ == "__main__":
    unittest.main()
