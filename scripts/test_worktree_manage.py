# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import io
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import worktree_manage


def _git(cwd: Path, *args: str) -> str:
    proc = subprocess.run(
        ["git", *args],
        cwd=cwd,
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    return proc.stdout.strip()


def _make_repo(root: Path) -> Path:
    main = root / "repo"
    main.mkdir()
    _git(main, "init", "-b", "main")
    _git(main, "config", "user.name", "Test")
    _git(main, "config", "user.email", "test@example.com")
    (main / "README.md").write_text("hello\n", encoding="utf-8")
    _git(main, "add", "README.md")
    _git(main, "commit", "-m", "docs: init")
    return main


class TestWorktreeManage(unittest.TestCase):
    def test_init_symlinks_local_files_and_is_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            main = _make_repo(root)
            (main / ".kata.toml").write_text("version = 1\n", encoding="utf-8")
            (main / ".roborev.toml").write_text('review_reasoning = "high"\n', encoding="utf-8")
            # Leave CLAUDE.local.md absent to verify skipped-missing.

            wt = main / ".worktrees" / "wt1"
            _git(main, "worktree", "add", str(wt), "-b", "wip/wt1")

            res = worktree_manage.init_worktree(main, wt)
            self.assertEqual(
                res,
                [(".kata.toml", "linked"), (".roborev.toml", "linked"), ("CLAUDE.local.md", "skipped-missing")],
            )
            self.assertTrue((wt / ".kata.toml").is_symlink())
            self.assertEqual((wt / ".kata.toml").resolve(), (main / ".kata.toml").resolve())
            self.assertTrue((wt / ".roborev.toml").is_symlink())
            self.assertEqual((wt / ".roborev.toml").resolve(), (main / ".roborev.toml").resolve())

            # Second run is idempotent.
            res2 = worktree_manage.init_worktree(main, wt)
            self.assertEqual(
                res2,
                [
                    (".kata.toml", "already-linked"),
                    (".roborev.toml", "already-linked"),
                    ("CLAUDE.local.md", "skipped-missing"),
                ],
            )

            # Existing real file is never overwritten.
            (main / "CLAUDE.local.md").write_text("main\n", encoding="utf-8")
            (wt / "CLAUDE.local.md").write_text("custom\n", encoding="utf-8")
            res3 = worktree_manage.init_worktree(main, wt)
            self.assertEqual(
                res3,
                [
                    (".kata.toml", "already-linked"),
                    (".roborev.toml", "already-linked"),
                    ("CLAUDE.local.md", "skipped-exists"),
                ],
            )
            self.assertFalse((wt / "CLAUDE.local.md").is_symlink())
            self.assertEqual((wt / "CLAUDE.local.md").read_text(encoding="utf-8"), "custom\n")

            # Main checkout itself is a no-op.
            self.assertEqual(worktree_manage.init_worktree(main, main), [])

    def test_init_all_links_only_repo_local_worktrees(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            main = _make_repo(root)
            (main / ".kata.toml").write_text("version = 1\n", encoding="utf-8")

            wt_local = main / ".worktrees" / "local1"
            wt_claude = main / ".claude" / "worktrees" / "claude1"
            wt_external = root / "external-codex"
            _git(main, "worktree", "add", str(wt_local), "-b", "wip/local1")
            _git(main, "worktree", "add", str(wt_claude), "-b", "wip/claude1")
            _git(main, "worktree", "add", str(wt_external), "-b", "wip/external")

            out = io.StringIO()
            with redirect_stdout(out):
                rc = worktree_manage.main(["--cwd", str(main), "init", "--all"])
            self.assertEqual(rc, 0)
            self.assertTrue((wt_local / ".kata.toml").is_symlink())
            self.assertTrue((wt_claude / ".kata.toml").is_symlink())
            self.assertFalse((wt_external / ".kata.toml").exists())

    def test_classify_and_prune_respects_safety_boundaries(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            main = _make_repo(root)

            # 1. Clean merged repo-local worktree -> prunable
            wt_merged = main / ".worktrees" / "merged"
            _git(main, "worktree", "add", str(wt_merged), "-b", "wip/merged")

            # 2. Dirty merged repo-local worktree -> kept (dirty)
            wt_dirty = main / ".worktrees" / "dirty"
            _git(main, "worktree", "add", str(wt_dirty), "-b", "wip/dirty")
            (wt_dirty / "untracked.txt").write_text("wip\n", encoding="utf-8")

            # 3. Clean unmerged repo-local worktree -> kept (unmerged)
            wt_unmerged = main / ".worktrees" / "unmerged"
            _git(main, "worktree", "add", str(wt_unmerged), "-b", "wip/unmerged")
            (wt_unmerged / "feature.txt").write_text("new\n", encoding="utf-8")
            _git(wt_unmerged, "add", "feature.txt")
            _git(wt_unmerged, "commit", "-m", "app: unmerged work")

            # 4. Current checkout worktree -> current (never pruned)
            wt_current = main / ".worktrees" / "current"
            _git(main, "worktree", "add", str(wt_current), "-b", "wip/current")

            # 5. External clean merged worktree -> external (never pruned)
            wt_external = root / "codex-wt"
            _git(main, "worktree", "add", str(wt_external), "-b", "wip/external")

            # 6. Detached-HEAD clean merged repo-local worktree -> kept (detached) by default
            wt_detached = main / ".worktrees" / "docs-preview"
            _git(main, "worktree", "add", "--detach", str(wt_detached), "main")

            infos = {
                info.path: info
                for info in worktree_manage.classify_worktrees(main, wt_current, base_ref="main")
            }
            self.assertEqual(infos[wt_merged].category, "prunable")
            self.assertEqual(infos[wt_dirty].category, "kept")
            self.assertIn("dirty", infos[wt_dirty].reason)
            self.assertEqual(infos[wt_unmerged].category, "kept")
            self.assertIn("unmerged", infos[wt_unmerged].reason)
            self.assertEqual(infos[wt_current].category, "current")
            self.assertEqual(infos[wt_external].category, "external")
            self.assertEqual(infos[wt_detached].category, "kept")
            self.assertIn("detached", infos[wt_detached].reason)

            # With include_detached=True, detached becomes prunable.
            infos_det = {
                info.path: info
                for info in worktree_manage.classify_worktrees(
                    main, wt_current, base_ref="main", include_detached=True
                )
            }
            self.assertEqual(infos_det[wt_detached].category, "prunable")

            # Dry-run prune removes nothing and prints --yes hint.
            out = io.StringIO()
            with redirect_stdout(out):
                rc = worktree_manage.main(["--cwd", str(wt_current), "prune"])
            self.assertEqual(rc, 0)
            self.assertIn("--yes", out.getvalue())
            self.assertTrue(wt_merged.exists())

            # Real prune with --yes --delete-branches removes ONLY wt_merged and wip/merged.
            out = io.StringIO()
            with redirect_stdout(out):
                rc = worktree_manage.main(
                    ["--cwd", str(wt_current), "prune", "--yes", "--delete-branches"]
                )
            self.assertEqual(rc, 0)
            self.assertFalse(wt_merged.exists())
            self.assertTrue(wt_dirty.exists())
            self.assertTrue(wt_unmerged.exists())
            self.assertTrue(wt_current.exists())
            self.assertTrue(wt_external.exists())
            self.assertTrue(wt_detached.exists())

            branches = _git(main, "branch", "--format=%(refname:short)").splitlines()
            self.assertNotIn("wip/merged", branches)
            self.assertIn("wip/external", branches)
            self.assertIn("wip/dirty", branches)

    def test_locked_worktree_is_kept_and_not_pruned(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            main = _make_repo(root)

            wt_locked = main / ".worktrees" / "locked"
            wt_ok = main / ".worktrees" / "ok-merged"
            _git(main, "worktree", "add", str(wt_locked), "-b", "wip/locked")
            _git(main, "worktree", "lock", str(wt_locked))
            _git(main, "worktree", "add", str(wt_ok), "-b", "wip/ok-merged")

            infos = {
                info.path: info
                for info in worktree_manage.classify_worktrees(main, main, base_ref="main")
            }
            self.assertEqual(infos[wt_locked].category, "kept")
            self.assertIn("locked", infos[wt_locked].reason)
            self.assertEqual(infos[wt_ok].category, "prunable")

            out = io.StringIO()
            with redirect_stdout(out):
                rc = worktree_manage.main(["--cwd", str(main), "prune", "--yes"])
            self.assertEqual(rc, 0)
            self.assertTrue(wt_locked.exists())
            self.assertFalse(wt_ok.exists())


if __name__ == "__main__":
    unittest.main()
