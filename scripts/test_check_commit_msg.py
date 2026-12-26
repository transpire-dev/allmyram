# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import io
import os
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_commit_msg


class TestCheckCommitMsg(unittest.TestCase):
    def test_accepts_valid_subsystem_subjects(self):
        subjects = [
            "app: renew day key from Hoard",
            "docs: wait a minute in check 18, and read liveness beside Runners",
            "build: build the app's allmyram for the Mac before replacing the app",
            "ci: add script unit tests",
            "cmd/allmyram: report day key expiry",
            "docs: make the acceptance staging fail safe and the checks separate their observations",
        ]
        for subject in subjects:
            with self.subTest(subject=subject):
                self.assertEqual(check_commit_msg.check_message(subject + "\n"), [])

    def test_accepts_multiline_with_blank_line_and_strips_comments_and_scissors(self):
        raw = (
            "# leading comment\n"
            "serve: report day_key_ended on run errors\n"
            "\n"
            "Explain why this matters.\n"
            "# normal comment\n"
            "# ------------------------ >8 ------------------------\n"
            "feat: ignored diff content below scissors.\n"
        )
        self.assertEqual(check_commit_msg.check_message(raw), [])

    def test_skips_git_generated_subjects(self):
        for subject in (
            "Merge branch 'wip/foo'",
            'Revert "app: foo"',
            "fixup! app: foo",
            "squash! app: foo",
            "amend! app: foo",
        ):
            with self.subTest(subject=subject):
                self.assertEqual(check_commit_msg.check_message(subject), [])

    def test_rejects_empty_and_comment_only_messages(self):
        for raw in ("", "   \n\n", "# only comments\n# here\n"):
            with self.subTest(raw=raw):
                errors = check_commit_msg.check_message(raw)
                self.assertTrue(errors)
                self.assertIn("empty", errors[0].lower())

    def test_rejects_conventional_commits(self):
        bad = [
            "feat: add picker",
            "fix: handle nil",
            "chore: bump deps",
            "refactor: clean up",
            "perf: cache lookup",
            "style: format",
            "revert: undo",
            "wip: saving",
            "FEAT: shouting",
            "fix(app): handle nil",
            "docs(hoard): parenthesized scope",
            "app!: breaking",
            "ci(go)!: breaking ci",
        ]
        for subject in bad:
            with self.subTest(subject=subject):
                errors = check_commit_msg.check_message(subject)
                self.assertTrue(errors)
                self.assertIn("Conventional Commits", errors[0])

    def test_rejects_trailing_period(self):
        errors = check_commit_msg.check_message("app: add trailing period.")
        self.assertEqual(len(errors), 1)
        self.assertIn("period", errors[0])

    def test_rejects_non_blank_second_line(self):
        errors = check_commit_msg.check_message("app: subject\nbody on line 2\n")
        self.assertEqual(len(errors), 1)
        self.assertIn("second line", errors[0])

    def test_cli_exit_codes_and_stderr(self):
        with tempfile.TemporaryDirectory() as tmp:
            msg_file = Path(tmp) / "COMMIT_EDITMSG"
            msg_file.write_text("app: clean subject\n", encoding="utf-8")
            err = io.StringIO()
            with redirect_stderr(err):
                rc = check_commit_msg.main([str(msg_file)])
            self.assertEqual(rc, 0)
            self.assertEqual(err.getvalue(), "")

            msg_file.write_text("feat: bad subject.\n", encoding="utf-8")
            err = io.StringIO()
            with redirect_stderr(err):
                rc = check_commit_msg.main([str(msg_file)])
            self.assertEqual(rc, 1)
            self.assertIn("Conventional Commits", err.getvalue())
            self.assertIn("period", err.getvalue())

        err = io.StringIO()
        with redirect_stderr(err):
            rc = check_commit_msg.main([])
        self.assertEqual(rc, 2)
        self.assertIn("usage", err.getvalue().lower())


if __name__ == "__main__":
    unittest.main()
