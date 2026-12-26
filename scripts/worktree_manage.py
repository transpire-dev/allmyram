#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Manage git worktrees for allmyram: link local-only files, inspect, and safely prune.

Subcommands:
  init    Symlink existing local-only files (.kata.toml, .roborev.toml,
          CLAUDE.local.md) from the main checkout into the current worktree (or
          all repo-local worktrees with --all).
  status  Show repo-local worktrees grouped by prune safety (clean + merged vs
          kept) and list external tool-managed worktrees separately.
  prune   Dry-run by default; pass --yes to remove clean, merged, repo-local
          worktrees (under .worktrees/ and .claude/worktrees/) without touching
          dirty, unmerged, external, detached (unless --detached), current, or
          main checkouts.
"""

from __future__ import annotations

import argparse
import os
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

LOCAL_FILES: tuple[str, ...] = (".kata.toml", ".roborev.toml", "CLAUDE.local.md")


@dataclass(frozen=True)
class RawWorktree:
    path: Path
    head: str
    branch: str | None
    detached: bool
    bare: bool
    locked: bool = False


@dataclass(frozen=True)
class WorktreeInfo:
    path: Path
    head: str
    branch: str | None
    detached: bool
    category: str  # "prunable", "kept", "current", "external"
    reason: str
    size_bytes: int | None = None


def _git(cwd: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", *args],
        cwd=cwd,
        check=check,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )


def main_checkout(cwd: Path) -> Path:
    common = _git(cwd, "rev-parse", "--git-common-dir").stdout.strip()
    common_path = Path(common)
    if not common_path.is_absolute():
        common_path = (cwd / common_path).resolve()
    else:
        common_path = common_path.resolve()
    return common_path.parent


def current_checkout(cwd: Path) -> Path:
    top = _git(cwd, "rev-parse", "--show-toplevel").stdout.strip()
    return Path(top).resolve()


def is_repo_local(main_root: Path, path: Path) -> bool:
    resolved = path.resolve()
    main_res = main_root.resolve()
    for base in (main_res / ".worktrees", main_res / ".claude" / "worktrees"):
        try:
            resolved.relative_to(base)
            return True
        except ValueError:
            continue
    return False


def parse_porcelain(text: str) -> list[RawWorktree]:
    entries: list[RawWorktree] = []
    block: dict[str, object] = {}

    def flush() -> None:
        if "path" not in block:
            return
        entries.append(
            RawWorktree(
                path=Path(str(block["path"])).resolve(),
                head=str(block.get("head", "")),
                branch=block.get("branch") if isinstance(block.get("branch"), str) else None,
                detached=bool(block.get("detached", False)),
                bare=bool(block.get("bare", False)),
                locked=bool(block.get("locked", False)),
            )
        )
        block.clear()

    for line in text.splitlines():
        if not line.strip():
            flush()
            continue
        if line.startswith("worktree "):
            block["path"] = line[len("worktree ") :]
        elif line.startswith("HEAD "):
            block["head"] = line[len("HEAD ") :]
        elif line.startswith("branch "):
            ref = line[len("branch ") :]
            prefix = "refs/heads/"
            block["branch"] = ref[len(prefix) :] if ref.startswith(prefix) else ref
        elif line == "detached":
            block["detached"] = True
        elif line == "bare":
            block["bare"] = True
        elif line == "locked" or line.startswith("locked "):
            block["locked"] = True
    flush()
    return entries


def list_raw_worktrees(cwd: Path) -> list[RawWorktree]:
    out = _git(cwd, "worktree", "list", "--porcelain").stdout
    return parse_porcelain(out)


def init_worktree(main_root: Path, target: Path) -> list[tuple[str, str]]:
    main_res = main_root.resolve()
    target_res = target.resolve()
    if main_res == target_res:
        return []

    results: list[tuple[str, str]] = []
    for name in LOCAL_FILES:
        src = main_res / name
        dst = target_res / name
        if not src.exists():
            results.append((name, "skipped-missing"))
            continue
        if dst.is_symlink():
            if dst.resolve() == src.resolve():
                results.append((name, "already-linked"))
            else:
                results.append((name, "skipped-exists"))
            continue
        if dst.exists():
            results.append((name, "skipped-exists"))
            continue
        dst.symlink_to(src)
        results.append((name, "linked"))
    return results


def _is_dirty(wt_path: Path) -> bool:
    proc = _git(wt_path, "status", "--porcelain", check=False)
    if proc.returncode != 0:
        return True
    return bool(proc.stdout.strip())


def _is_merged(main_root: Path, head_sha: str, base_ref: str) -> bool:
    if not head_sha:
        return False
    proc = _git(main_root, "merge-base", "--is-ancestor", head_sha, base_ref, check=False)
    return proc.returncode == 0


def _dir_size_bytes(path: Path) -> int | None:
    if not path.exists():
        return None
    proc = subprocess.run(
        ["du", "-sk", str(path)],
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        text=True,
    )
    if proc.returncode == 0 and proc.stdout.strip():
        try:
            return int(proc.stdout.split()[0]) * 1024
        except ValueError:
            pass
    total = 0
    for root, _, files in os.walk(path):
        for fname in files:
            try:
                total += (Path(root) / fname).lstat().st_size
            except OSError:
                continue
    return total


def _format_size(n: int | None) -> str:
    if n is None:
        return "-"
    units = ("B", "KiB", "MiB", "GiB", "TiB")
    val = float(n)
    for unit in units:
        if val < 1024.0 or unit == units[-1]:
            return f"{val:.1f} {unit}" if unit != "B" else f"{int(val)} B"
        val /= 1024.0
    return f"{n} B"


def classify_worktrees(
    main_root: Path,
    current_root: Path,
    base_ref: str = "main",
    include_detached: bool = False,
    measure_size: bool = False,
) -> list[WorktreeInfo]:
    main_res = main_root.resolve()
    curr_res = current_root.resolve()
    infos: list[WorktreeInfo] = []

    for wt in list_raw_worktrees(main_res):
        if wt.path == main_res or wt.bare:
            continue
        size = _dir_size_bytes(wt.path) if measure_size else None
        if wt.path == curr_res:
            infos.append(WorktreeInfo(wt.path, wt.head, wt.branch, wt.detached, "current", "current checkout", size))
            continue
        if not is_repo_local(main_res, wt.path):
            infos.append(WorktreeInfo(wt.path, wt.head, wt.branch, wt.detached, "external", "outside repo", size))
            continue

        reasons: list[str] = []
        if wt.locked:
            reasons.append("locked")
        if not wt.path.exists():
            reasons.append("missing directory")
        else:
            if _is_dirty(wt.path):
                reasons.append("dirty")
            if not _is_merged(main_res, wt.head, base_ref):
                reasons.append(f"unmerged vs {base_ref}")
            if wt.detached and not include_detached:
                reasons.append("detached HEAD")

        if reasons:
            infos.append(WorktreeInfo(wt.path, wt.head, wt.branch, wt.detached, "kept", ", ".join(reasons), size))
        else:
            note = f"clean, merged into {base_ref}" + (" (detached)" if wt.detached else "")
            infos.append(WorktreeInfo(wt.path, wt.head, wt.branch, wt.detached, "prunable", note, size))
    return infos


def _rel_display(main_root: Path, path: Path) -> str:
    try:
        return str(path.relative_to(main_root))
    except ValueError:
        return str(path)


def _cmd_init(main_root: Path, curr_root: Path, args: argparse.Namespace) -> int:
    targets: list[Path]
    if args.all:
        targets = [
            wt.path
            for wt in list_raw_worktrees(main_root)
            if wt.path != main_root and is_repo_local(main_root, wt.path) and wt.path.exists()
        ]
    else:
        targets = [curr_root]

    for target in targets:
        results = init_worktree(main_root, target)
        if not args.quiet:
            if not results:
                print(f"worktree-init: {_rel_display(main_root, target)} is the main checkout (nothing to link)")
            else:
                summary = ", ".join(f"{name}={status}" for name, status in results)
                print(f"worktree-init: {_rel_display(main_root, target)}: {summary}")
    return 0


def _cmd_status(main_root: Path, curr_root: Path, args: argparse.Namespace) -> int:
    infos = classify_worktrees(
        main_root,
        curr_root,
        base_ref=args.base,
        include_detached=args.detached,
        measure_size=not args.no_size,
    )
    prunable = [i for i in infos if i.category == "prunable"]
    kept = [i for i in infos if i.category in ("kept", "current")]
    external = [i for i in infos if i.category == "external"]

    def label(i: WorktreeInfo) -> str:
        return i.branch if i.branch else f"detached@{i.head[:8]}"

    print(f"Safe to prune ({len(prunable)}):")
    for i in prunable:
        print(f"  {_rel_display(main_root, i.path)}  [{label(i)}]  {_format_size(i.size_bytes)}  ({i.reason})")

    print(f"\nKept ({len(kept)}):")
    for i in kept:
        print(f"  {_rel_display(main_root, i.path)}  [{label(i)}]  {_format_size(i.size_bytes)}  ({i.reason})")

    if external:
        print(f"\nExternal (untouched, {len(external)}):")
        for i in external:
            print(f"  {i.path}  [{label(i)}]  {_format_size(i.size_bytes)}")

    reclaimable = sum(i.size_bytes or 0 for i in prunable)
    if prunable and not args.no_size:
        print(f"\nReclaimable: {_format_size(reclaimable)} across {len(prunable)} worktree(s)")
        print("Run `just worktree-prune --yes` to remove them (add `--delete-branches` to delete merged branches).")
    return 0


def _cmd_prune(main_root: Path, curr_root: Path, args: argparse.Namespace) -> int:
    infos = classify_worktrees(
        main_root,
        curr_root,
        base_ref=args.base,
        include_detached=args.detached,
        measure_size=False,
    )
    prunable = [i for i in infos if i.category == "prunable"]
    if not prunable:
        print("worktree-prune: no clean, merged repo-local worktrees to remove")
        return 0

    if not args.yes:
        print(f"Dry run — would remove {len(prunable)} repo-local worktree(s):")
        for i in prunable:
            branch_note = f" (branch {i.branch})" if i.branch else " (detached)"
            print(f"  {_rel_display(main_root, i.path)}{branch_note}")
        extra = ""
        if args.detached:
            extra += " --detached"
        if args.delete_branches:
            extra += " --delete-branches"
        print(f"Re-run with: just worktree-prune --yes{extra}")
        return 0

    removed = 0
    failed = 0
    for i in prunable:
        proc = _git(main_root, "worktree", "remove", str(i.path), check=False)
        if proc.returncode != 0:
            print(f"worktree-prune: failed to remove {i.path}: {proc.stderr.strip()}", file=sys.stderr)
            failed += 1
            continue
        removed += 1
        print(f"removed {_rel_display(main_root, i.path)}")
        if args.delete_branches and i.branch:
            bproc = _git(main_root, "branch", "-d", i.branch, check=False)
            if bproc.returncode == 0:
                print(f"deleted branch {i.branch}")
            else:
                print(
                    f"kept branch {i.branch}: {bproc.stderr.strip()}",
                    file=sys.stderr,
                )
    print(f"worktree-prune: removed {removed} worktree(s)")
    return 1 if failed else 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--cwd", help="working directory inside the repository (default: current directory)")
    sub = parser.add_subparsers(dest="command", required=True)

    p_init = sub.add_parser("init", help="symlink local-only files from main checkout into worktree(s)")
    p_init.add_argument("--all", action="store_true", help="initialize all repo-local worktrees")
    p_init.add_argument("--quiet", action="store_true", help="suppress normal output")

    p_status = sub.add_parser("status", help="show worktrees grouped by prune safety")
    p_status.add_argument("--base", default="main", help="base ref for merge check (default: main)")
    p_status.add_argument("--detached", action="store_true", help="treat clean merged detached worktrees as prunable")
    p_status.add_argument("--no-size", action="store_true", help="skip measuring worktree disk sizes")

    p_prune = sub.add_parser("prune", help="remove clean, merged repo-local worktrees (dry-run unless --yes)")
    p_prune.add_argument("--yes", action="store_true", help="actually remove prunable worktrees")
    p_prune.add_argument("--detached", action="store_true", help="also prune clean merged detached-HEAD worktrees")
    p_prune.add_argument("--delete-branches", action="store_true", help="also delete merged branches with git branch -d")
    p_prune.add_argument("--base", default="main", help="base ref for merge check (default: main)")

    args = parser.parse_args(argv)
    cwd = Path(args.cwd).resolve() if args.cwd else Path.cwd().resolve()
    main_root = main_checkout(cwd)
    curr_root = current_checkout(cwd)

    if args.command == "init":
        return _cmd_init(main_root, curr_root, args)
    if args.command == "status":
        return _cmd_status(main_root, curr_root, args)
    if args.command == "prune":
        return _cmd_prune(main_root, curr_root, args)
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
