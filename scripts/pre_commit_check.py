#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Check staged Go and Swift files for SPDX headers and Go formatting.

Installed by `just install-hooks` as the `pre-commit` git hook. Inspects the
staged blob (`git show :<path>`) rather than the working tree, so partially
staged files are verified accurately without modifying unstaged edits.
"""

from __future__ import annotations

import argparse
import subprocess
import sys
from pathlib import Path

SPDX_MARKER = "// SPDX-License-Identifier: Apache-2.0"


def _staged_files(repo_root: Path) -> list[str]:
    proc = subprocess.run(
        ["git", "diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR"],
        cwd=repo_root,
        check=True,
        stdout=subprocess.PIPE,
    )
    return [p for p in proc.stdout.decode("utf-8", errors="surrogateescape").split("\0") if p]


def _staged_bytes(repo_root: Path, rel_path: str) -> bytes:
    proc = subprocess.run(
        ["git", "show", f":{rel_path}"],
        cwd=repo_root,
        check=True,
        stdout=subprocess.PIPE,
    )
    return proc.stdout


def _has_spdx_header(content: bytes) -> bool:
    head = content.decode("utf-8", errors="replace").splitlines()[:2]
    return any(SPDX_MARKER in line for line in head)


def check_staged(repo_root: Path) -> list[str]:
    missing_spdx: list[str] = []
    unformatted: list[str] = []
    syntax_errors: list[str] = []

    for rel in _staged_files(repo_root):
        if not (rel.endswith(".go") or rel.endswith(".swift")):
            continue
        blob = _staged_bytes(repo_root, rel)
        if not _has_spdx_header(blob):
            missing_spdx.append(rel)
        if rel.endswith(".go"):
            proc = subprocess.run(
                ["gofmt"],
                input=blob,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )
            if proc.returncode != 0:
                detail = proc.stderr.decode("utf-8", errors="replace").strip()
                syntax_errors.append(f"{rel}: gofmt failed: {detail}")
            elif proc.stdout != blob:
                unformatted.append(rel)

    errors: list[str] = []
    if missing_spdx:
        files = ", ".join(missing_spdx)
        errors.append(f"missing SPDX Apache-2.0 header (run `just license-add` and re-stage): {files}")
    if unformatted:
        files = ", ".join(unformatted)
        errors.append(f"unformatted Go file(s) (run `just check-fix` and re-stage): {files}")
    errors.extend(syntax_errors)
    return errors


def _repo_root(given: str | None) -> Path:
    if given:
        return Path(given).resolve()
    proc = subprocess.run(
        ["git", "rev-parse", "--show-toplevel"],
        check=True,
        stdout=subprocess.PIPE,
        text=True,
    )
    return Path(proc.stdout.strip())


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--repo", help="repository root (default: git rev-parse --show-toplevel)")
    args = parser.parse_args(argv)

    errors = check_staged(_repo_root(args.repo))
    if not errors:
        return 0

    print("\npre-commit check failed:\n", file=sys.stderr)
    for err in errors:
        print(f"  - {err}", file=sys.stderr)
    print("", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
