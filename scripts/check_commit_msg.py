#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Validate a commit message against allmyram's commit conventions.

Installed by `just install-hooks` as the `commit-msg` git hook. Enforces the
unambiguous structural rules while leaving soft style choices (such as keeping
subjects around 50-72 characters) to review and the `commit-messages` skill:

  * Reject Conventional Commits (`type(scope):`, `type!:`, or bare
    `feat|fix|chore|refactor|perf|style|revert|wip:`). Real subsystem prefixes
    such as `docs:`, `build:`, `ci:`, `app:` are allowed.
  * Reject empty messages and subjects ending in a period.
  * Require a blank second line when a body is present.
"""

from __future__ import annotations

import argparse
import re
import sys

# Bare Conventional-Commits types that are not real subsystems in allmyram.
# `docs`, `build`, and `ci` are real subsystem prefixes here and stay allowed.
_CC_BARE_TYPES = (
    "feat",
    "fix",
    "chore",
    "refactor",
    "perf",
    "style",
    "revert",
    "wip",
)

_CC_PARENS = re.compile(r"^[a-z][a-z0-9-]*\([^)]*\)!?:", re.IGNORECASE)
_CC_BANG = re.compile(r"^[a-z][a-z0-9-]*!:", re.IGNORECASE)
_CC_BARE = re.compile(r"^(?:" + "|".join(_CC_BARE_TYPES) + r"):", re.IGNORECASE)
_SKIP_SUBJECT = re.compile(r"^(Merge |Revert |fixup! |squash! |amend! )")
_SCISSORS = "# ------------------------ >8 ------------------------"


def _strip(raw: str) -> list[str]:
    lines: list[str] = []
    for line in raw.splitlines():
        if line.startswith(_SCISSORS):
            break
        if line.startswith("#"):
            continue
        lines.append(line)
    while lines and not lines[-1].strip():
        lines.pop()
    return lines


def check_message(raw: str) -> list[str]:
    lines = _strip(raw)
    if not lines or not lines[0].strip():
        return ["commit message is empty"]

    subject = lines[0]
    if _SKIP_SUBJECT.match(subject):
        return []

    errors: list[str] = []

    if _CC_PARENS.match(subject) or _CC_BANG.match(subject) or _CC_BARE.match(subject):
        errors.append(
            "subject uses Conventional Commits (type-first); use "
            "`subsystem: imperative summary` (for example `app: renew day key`, "
            "not `feat(app): renew day key`)"
        )

    if subject.rstrip().endswith("."):
        errors.append("subject must not end with a period")

    if len(lines) > 1 and lines[1].strip():
        errors.append("leave the second line blank (subject, blank line, then body)")

    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("commit_msg_file", nargs="?", help="path to the commit message file")
    args = parser.parse_args(argv)
    if not args.commit_msg_file:
        parser.print_usage(sys.stderr)
        return 2

    with open(args.commit_msg_file, encoding="utf-8") as fh:
        raw = fh.read()

    errors = check_message(raw)
    if not errors:
        return 0

    print("\nCommit message rejected (see CLAUDE.md and .agents/skills/commit-messages/SKILL.md):\n", file=sys.stderr)
    for err in errors:
        print(f"  - {err}", file=sys.stderr)
    print("", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
