# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPTS_DIR))
import install_hooks


GOOD_GO = (
    "// Copyright 2026 Gavin Carothers\n"
    "// SPDX-License-Identifier: Apache-2.0\n"
    "\n"
    "package demo\n"
    "\n"
    "func One() int {\n"
    "\treturn 1\n"
    "}\n"
)

BAD_GO = (
    "// Copyright 2026 Gavin Carothers\n"
    "// SPDX-License-Identifier: Apache-2.0\n"
    "\n"
    "package demo\n"
    "func One() int {return 1}\n"
)


def _git(cwd: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", *args],
        cwd=cwd,
        check=check,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )


def _setup_repo_with_scripts(root: Path) -> Path:
    repo = root / "repo"
    repo.mkdir()
    _git(repo, "init", "-b", "main")
    _git(repo, "config", "user.name", "Test")
    _git(repo, "config", "user.email", "test@example.com")

    # Initial commit without scripts/ (to test checking out an older commit).
    (repo / "README.md").write_text("hi\n", encoding="utf-8")
    _git(repo, "add", "README.md")
    _git(repo, "commit", "-m", "docs: initial")
    _git(repo, "tag", "before-scripts")

    # Copy real hook target scripts into repo/scripts/.
    dst_scripts = repo / "scripts"
    dst_scripts.mkdir()
    for name in ("check_commit_msg.py", "pre_commit_check.py", "worktree_manage.py"):
        shutil.copy2(SCRIPTS_DIR / name, dst_scripts / name)
    _git(repo, "add", "scripts")
    _git(repo, "commit", "-m", "scripts: add hook targets")
    return repo


class TestInstallHooks(unittest.TestCase):
    def test_installs_managed_hooks_and_preserves_roborev_hooks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            repo = _setup_repo_with_scripts(root)
            hooks = repo / ".git" / "hooks"

            preserved = {
                "post-commit": "#!/bin/sh\n# roborev post-commit hook\nexit 0\n",
                "post-rewrite": "#!/bin/sh\n# roborev post-rewrite hook\nexit 0\n",
                "pre-push": "#!/bin/sh\n# roborev pre-push hook\nexit 0\n",
            }
            for name, content in preserved.items():
                p = hooks / name
                p.write_text(content, encoding="utf-8")
                p.chmod(0o755)

            res = install_hooks.install_hooks(repo)
            self.assertEqual(
                [name for name, _ in res],
                ["pre-commit", "commit-msg", "post-checkout"],
            )
            for name in ("pre-commit", "commit-msg", "post-checkout"):
                p = hooks / name
                self.assertTrue(p.exists())
                self.assertTrue(p.stat().st_mode & stat.S_IXUSR)
                self.assertIn(install_hooks.MARKER, p.read_text(encoding="utf-8"))

            # Idempotent re-run.
            res2 = install_hooks.install_hooks(repo)
            self.assertEqual(len(res2), 3)

            # Roborev hooks untouched byte-for-byte.
            for name, content in preserved.items():
                self.assertEqual((hooks / name).read_text(encoding="utf-8"), content)

    def test_refuses_to_overwrite_unmanaged_hook_without_force(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            repo = _setup_repo_with_scripts(root)
            hooks = repo / ".git" / "hooks"
            custom = hooks / "commit-msg"
            custom.write_text("#!/bin/sh\necho custom\n", encoding="utf-8")
            custom.chmod(0o755)

            with self.assertRaises(install_hooks.HookConflictError):
                install_hooks.install_hooks(repo, force=False)
            # Atomic refusal: none of the three hooks should be written.
            self.assertFalse((hooks / "pre-commit").exists())
            self.assertFalse((hooks / "post-checkout").exists())
            self.assertEqual(custom.read_text(encoding="utf-8"), "#!/bin/sh\necho custom\n")

            # With force=True, replaces it cleanly.
            install_hooks.install_hooks(repo, force=True)
            self.assertIn(install_hooks.MARKER, custom.read_text(encoding="utf-8"))
            self.assertTrue((hooks / "pre-commit").exists())
            self.assertTrue((hooks / "post-checkout").exists())

    def test_dangling_symlink_triggers_conflict_and_force_replaces_without_writing_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            repo = _setup_repo_with_scripts(root)
            hooks = repo / ".git" / "hooks"
            outside = root / "outside-target"
            dangling = hooks / "pre-commit"
            dangling.symlink_to(outside)

            with self.assertRaises(install_hooks.HookConflictError):
                install_hooks.install_hooks(repo, force=False)
            self.assertFalse(outside.exists())
            self.assertTrue(dangling.is_symlink())

            install_hooks.install_hooks(repo, force=True)
            self.assertFalse(outside.exists())
            self.assertFalse(dangling.is_symlink())
            self.assertIn(install_hooks.MARKER, dangling.read_text(encoding="utf-8"))

    def test_install_from_worktree_targets_common_hooks_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            repo = _setup_repo_with_scripts(root)
            wt = repo / ".worktrees" / "wt1"
            _git(repo, "worktree", "add", str(wt), "-b", "wip/wt1")

            install_hooks.install_hooks(wt)
            hooks = repo / ".git" / "hooks"
            for name in ("pre-commit", "commit-msg", "post-checkout"):
                self.assertTrue((hooks / name).exists())

    def test_end_to_end_commit_and_worktree_post_checkout_hooks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            repo = _setup_repo_with_scripts(root)
            install_hooks.install_hooks(repo)

            # Unformatted Go rejected by pre-commit hook.
            (repo / "demo.go").write_text(BAD_GO, encoding="utf-8")
            _git(repo, "add", "demo.go")
            proc = _git(repo, "commit", "-m", "app: valid subject", check=False)
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("just check-fix", proc.stderr)

            # Formatted Go with Conventional Commits subject rejected by commit-msg hook.
            (repo / "demo.go").write_text(GOOD_GO, encoding="utf-8")
            _git(repo, "add", "demo.go")
            proc = _git(repo, "commit", "-m", "feat: bad subject", check=False)
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("Conventional Commits", proc.stderr)

            # Clean Go + valid subject passes both hooks.
            proc = _git(repo, "commit", "-m", "app: valid subject", check=False)
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)

            # Local-only files in main checkout are auto-symlinked into new worktree by post-checkout.
            (repo / ".kata.toml").write_text("version = 1\n", encoding="utf-8")
            (repo / "CLAUDE.local.md").write_text("# local\n", encoding="utf-8")
            wt_new = repo / ".worktrees" / "auto-wt"
            proc = _git(repo, "worktree", "add", str(wt_new), "-b", "wip/auto-wt", check=False)
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)
            self.assertTrue((wt_new / ".kata.toml").is_symlink())
            self.assertEqual((wt_new / ".kata.toml").resolve(), (repo / ".kata.toml").resolve())
            self.assertTrue((wt_new / "CLAUDE.local.md").is_symlink())
            self.assertEqual((wt_new / "CLAUDE.local.md").resolve(), (repo / "CLAUDE.local.md").resolve())

            # Checking out an older commit before scripts/ existed must still succeed cleanly.
            wt_old = repo / ".worktrees" / "old-wt"
            proc = _git(repo, "worktree", "add", "--detach", str(wt_old), "before-scripts", check=False)
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)
            self.assertTrue(wt_old.exists())


if __name__ == "__main__":
    unittest.main()
