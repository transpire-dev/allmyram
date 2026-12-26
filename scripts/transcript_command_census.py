#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Count the shell commands agent sessions keep retyping in allmyram.

Reads Claude Code JSONL transcripts under ~/.claude/projects/<checkout-slug>/
and reports:

  * named shapes: command families that already have a recipe or built-in flag,
    to see whether agents are discovering and using them;
  * top command prefixes: the most common `<program> <verb>` prefixes across
    sessions, to spot the next candidate for automation.

Usage:
    just transcript-census
    just transcript-census --since 14 --top 30
    just transcript-census --include-subagents
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import time
from collections import Counter, defaultdict
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path


@dataclass(frozen=True)
class Shape:
    label: str
    pattern: str
    remedy: str


@dataclass
class Tally:
    sessions: int = 0
    calls: int = 0
    _seen: set[str] = field(default_factory=set, repr=False)


SHAPES: list[Shape] = [
    Shape(
        "hand-rolled roborev polling loop",
        r"(?:for|while)[\s\S]*roborev[\s\S]*sleep|roborev[\s\S]*sleep",
        "roborev job wait --job <id>",
    ),
    Shape(
        "hand-rolled runner ssh loop",
        r"(?:for|while)[\s\S]*\bssh\b[\s\S]*allmyram",
        "just fleet-status",
    ),
    Shape(
        "manual git worktree remove",
        r"\bgit worktree remove\b",
        "just worktree-prune",
    ),
    Shape(
        "delete merged plan by hand",
        r"\bgit rm\b[^\n]*superpowers/plans",
        "just drop-merged-plans",
    ),
    Shape(
        "chained go vet + go test",
        r"\bgo vet\b[^\n]*(?:&&|;)[^\n]*\bgo test\b",
        "just check / just check-go",
    ),
]

_ENV_ASSIGN = re.compile(r"^(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)+")
_VERB_PROGRAMS = {
    "git",
    "just",
    "allmyram",
    "roborev",
    "go",
    "swift",
    "gh",
    "ssh",
    "kata",
    "python3",
    "python",
    "uv",
}


def project_transcript_dir(main_checkout_path: Path, home: Path | None = None) -> Path:
    home = home or Path.home()
    slug = "-" + str(main_checkout_path).strip("/").replace("/", "-")
    return home / ".claude" / "projects" / slug


def main_checkout() -> Path:
    common = subprocess.run(
        ["git", "rev-parse", "--git-common-dir"],
        capture_output=True,
        text=True,
        check=True,
    )
    return Path(common.stdout.strip()).resolve().parent


def bash_commands(path: Path) -> Iterator[str]:
    with path.open(errors="ignore") as fh:
        for line in fh:
            if '"Bash"' not in line:
                continue
            try:
                record = json.loads(line)
            except json.JSONDecodeError:
                continue
            message = record.get("message")
            content = message.get("content") if isinstance(message, dict) else None
            if not isinstance(content, list):
                continue
            for block in content:
                if isinstance(block, dict) and block.get("type") == "tool_use" and block.get("name") == "Bash":
                    cmd = block.get("input", {}).get("command")
                    if isinstance(cmd, str):
                        yield cmd


def census(files: Iterable[Path], shapes: list[Shape]) -> dict[str, Tally]:
    compiled = [(s.label, re.compile(s.pattern)) for s in shapes]
    result = {s.label: Tally() for s in shapes}
    for path in files:
        sid = str(path)
        for cmd in bash_commands(path):
            for label, rx in compiled:
                if rx.search(cmd):
                    tally = result[label]
                    tally.calls += 1
                    if sid not in tally._seen:
                        tally._seen.add(sid)
                        tally.sessions += 1
    return result


def normalize(cmd: str) -> str:
    first = cmd.strip().split("\n", 1)[0]
    first = re.split(r"\s*(?:&&|\|\||\||;)\s*", first, maxsplit=1)[0]
    first = _ENV_ASSIGN.sub("", first)
    parts = first.split()
    if not parts:
        return ""
    program = Path(parts[0]).name
    if program in _VERB_PROGRAMS and len(parts) > 1:
        verb = parts[1]
        if program == "uv" and verb == "run" and len(parts) > 2:
            return f"uv run {Path(parts[2]).name}"
        return f"{program} {verb}"
    return program


def top_commands(files: Iterable[Path], limit: int) -> list[tuple[str, int, int]]:
    sessions: dict[str, set[str]] = defaultdict(set)
    calls: Counter[str] = Counter()
    for path in files:
        sid = str(path)
        for cmd in bash_commands(path):
            key = normalize(cmd)
            if key:
                sessions[key].add(sid)
                calls[key] += 1
    ranked = sorted(sessions, key=lambda k: (-len(sessions[k]), -calls[k], k))
    return [(k, len(sessions[k]), calls[k]) for k in ranked[:limit]]


def print_report(
    result: dict[str, Tally],
    shapes: list[Shape],
    top: list[tuple[str, int, int]],
    total_sessions: int,
) -> None:
    print(f"Sessions scanned: {total_sessions}\n")
    print("Named shapes (sessions / calls) and the recipe that replaces them:")
    width = max(len(s.label) for s in shapes)
    for s in sorted(shapes, key=lambda s: (-result[s.label].sessions, -result[s.label].calls, s.label)):
        t = result[s.label]
        print(f"  {s.label:{width}s}  {t.sessions:4d} / {t.calls:<5d}  -> {s.remedy}")
    if top:
        print("\nMost common command prefixes (sessions / calls):")
        width = max(len(k) for k, _, _ in top)
        for key, n_sessions, n_calls in top:
            print(f"  {key:{width}s}  {n_sessions:4d} / {n_calls}")


def discover_transcripts(directory: Path, include_subagents: bool = False) -> list[Path]:
    files = list(directory.glob("*.jsonl"))
    if include_subagents:
        files.extend(directory.glob("*/subagents/*.jsonl"))
    return sorted(files)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--transcripts-dir", type=Path, help="default: derived from main checkout path")
    parser.add_argument("--top", type=int, default=25, help="how many generic command prefixes to list (0 to skip)")
    parser.add_argument("--since", type=int, help="only transcripts modified within this many days")
    parser.add_argument(
        "--include-subagents",
        action="store_true",
        help="also scan */subagents/*.jsonl transcripts",
    )
    args = parser.parse_args(argv)

    directory = args.transcripts_dir or project_transcript_dir(main_checkout())
    files = discover_transcripts(directory, include_subagents=args.include_subagents)
    if args.since is not None:
        cutoff = time.time() - args.since * 86400
        files = [f for f in files if f.stat().st_mtime >= cutoff]
    if not files:
        print(f"No transcripts found under {directory}", file=sys.stderr)
        return 1

    top = top_commands(files, args.top) if args.top > 0 else []
    print_report(census(files, SHAPES), SHAPES, top, total_sessions=len(files))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
