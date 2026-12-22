# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import io
import json
import os
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import transcript_command_census as tcc


def _write_transcript(path: Path, commands: list[str]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    lines = []
    for cmd in commands:
        lines.append(
            json.dumps(
                {
                    "message": {
                        "content": [
                            {"type": "tool_use", "name": "Bash", "input": {"command": cmd}}
                        ]
                    }
                }
            )
        )
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")


class TestTranscriptCommandCensus(unittest.TestCase):
    def test_counts_all_allmyram_named_shapes_and_top_prefixes(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            _write_transcript(
                d / "s1.jsonl",
                [
                    "for i in $(seq 1 20); do s=$(roborev job list | awk '$1==6019{print $5}'); sleep 5; done",
                    "for h in alpha bravo; do ssh -o ConnectTimeout=8 $h 'allmyram version'; done",
                    "git worktree remove .worktrees/old-branch",
                    "git rm docs/superpowers/plans/2026-12-10-foo.md",
                    "go vet ./... && go test ./...",
                    "ALLMYRAM_CONFIG=/tmp/c.json allmyram runs --since 7d",
                ],
            )
            files = [d / "s1.jsonl"]
            tallies = tcc.census(files, tcc.SHAPES)
            for shape in tcc.SHAPES:
                with self.subTest(shape=shape.label):
                    self.assertEqual(tallies[shape.label].sessions, 1)
                    self.assertEqual(tallies[shape.label].calls, 1)

            top = dict((k, (s, c)) for k, s, c in tcc.top_commands(files, limit=20))
            self.assertIn("allmyram runs", top)
            self.assertIn("git worktree", top)
            self.assertIn("go vet", top)

    def test_include_subagents_and_since_filtering(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            main_t = d / "sess1.jsonl"
            sub_t = d / "sess1" / "subagents" / "agent-1.jsonl"
            old_t = d / "old.jsonl"
            _write_transcript(main_t, ["just test"])
            _write_transcript(sub_t, ["swift test"])
            _write_transcript(old_t, ["git status"])

            old_time = time.time() - 30 * 86400
            os.utime(old_t, (old_time, old_time))

            out = io.StringIO()
            with redirect_stdout(out):
                rc = tcc.main(["--transcripts-dir", str(d), "--since", "7"])
            self.assertEqual(rc, 0)
            self.assertIn("Sessions scanned: 1", out.getvalue())
            self.assertNotIn("swift test", out.getvalue())

            out_sub = io.StringIO()
            with redirect_stdout(out_sub):
                rc2 = tcc.main(["--transcripts-dir", str(d), "--since", "7", "--include-subagents"])
            self.assertEqual(rc2, 0)
            self.assertIn("Sessions scanned: 2", out_sub.getvalue())
            self.assertIn("swift test", out_sub.getvalue())

    def test_empty_directory_exits_nonzero(self):
        with tempfile.TemporaryDirectory() as tmp:
            err = io.StringIO()
            with redirect_stderr(err):
                rc = tcc.main(["--transcripts-dir", tmp])
            self.assertEqual(rc, 1)
            self.assertIn("No transcripts found", err.getvalue())


if __name__ == "__main__":
    unittest.main()
