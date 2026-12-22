#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Install allmyram's managed git hooks without touching existing post-commit hooks.

Writes thin wrappers for `pre-commit`, `commit-msg`, and `post-checkout` into
`<common-git-dir>/hooks` (works from both the main checkout and worktrees):

  * pre-commit    Runs scripts/pre_commit_check.py on staged Go/Swift files.
  * commit-msg    Runs scripts/check_commit_msg.py on the commit message.
  * post-checkout Runs scripts/worktree_manage.py init --quiet when a new
                  worktree is created (`git worktree add`), linking local-only
                  files (.kata.toml, CLAUDE.local.md) from the main checkout.

Leaves `post-commit`, `post-rewrite`, and `pre-push` (e.g. roborev) untouched.
Refuses to overwrite an unmanaged existing hook unless --force is given.
"""

from __future__ import annotations

import argparse
import subprocess
import sys
from pathlib import Path

MARKER = "# allmyram-managed-hook"

HOOK_TEMPLATES: dict[str, str] = {
    "pre-commit": f"""#!/bin/sh
{MARKER}
set -eu
root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0
[ -f "$root/scripts/pre_commit_check.py" ] || exit 0
exec python3 "$root/scripts/pre_commit_check.py"
""",
    "commit-msg": f"""#!/bin/sh
{MARKER}
set -eu
root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0
[ -f "$root/scripts/check_commit_msg.py" ] || exit 0
exec python3 "$root/scripts/check_commit_msg.py" "$1"
""",
    "post-checkout": f"""#!/bin/sh
{MARKER}
set -eu
prev=${{1:-}}
flag=${{3:-}}
# Only run on fresh checkouts such as `git worktree add` (null prev ref, branch checkout flag=1).
[ "$flag" = "1" ] || exit 0
case "$prev" in
    0000000000000000000000000000000000000000|0000000000000000000000000000000000000000000000000000000000000000) ;;
    *) exit 0 ;;
esac
root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0
[ -f "$root/scripts/worktree_manage.py" ] || exit 0
python3 "$root/scripts/worktree_manage.py" init --quiet
""",
}


class HookConflictError(RuntimeError):
    """Raised when an unmanaged hook already exists and --force was not set."""


def _hooks_dir(repo_root: Path) -> Path:
    proc = subprocess.run(
        ["git", "rev-parse", "--git-common-dir"],
        cwd=repo_root,
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    common = Path(proc.stdout.strip())
    if not common.is_absolute():
        common = (repo_root / common).resolve()
    else:
        common = common.resolve()
    return common / "hooks"


def install_hooks(repo_root: Path, force: bool = False) -> list[tuple[str, str]]:
    hooks = _hooks_dir(repo_root)
    hooks.mkdir(parents=True, exist_ok=True)

    # Check all target hooks first so a refusal leaves the directory unchanged.
    conflicts: list[Path] = []
    for name in HOOK_TEMPLATES:
        dst = hooks / name
        if (dst.exists() or dst.is_symlink()) and not force:
            if dst.is_symlink() and not dst.exists():
                conflicts.append(dst)
                continue
            text = dst.read_text(encoding="utf-8", errors="replace")
            if MARKER not in text:
                conflicts.append(dst)

    if conflicts:
        joined = ", ".join(str(p) for p in conflicts)
        raise HookConflictError(
            f"refusing to overwrite unmanaged git hook(s): {joined} (pass --force to replace)"
        )

    results: list[tuple[str, str]] = []
    for name, body in HOOK_TEMPLATES.items():
        dst = hooks / name
        existed = dst.exists() or dst.is_symlink()
        if dst.is_symlink():
            dst.unlink()
        action = "updated" if existed else "installed"
        dst.write_text(body, encoding="utf-8")
        dst.chmod(0o755)
        results.append((name, action))
    return results


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--force", action="store_true", help="overwrite existing unmanaged hooks")
    parser.add_argument("--repo", help="repository or worktree path (default: current directory)")
    args = parser.parse_args(argv)

    repo = Path(args.repo).resolve() if args.repo else Path.cwd().resolve()
    try:
        results = install_hooks(repo, force=args.force)
    except HookConflictError as exc:
        print(f"install-hooks: {exc}", file=sys.stderr)
        return 1

    summary = ", ".join(f"{name} ({action})" for name, action in results)
    print(f"install-hooks: {summary}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
