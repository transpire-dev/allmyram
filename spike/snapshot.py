#!/usr/bin/env python3
"""Snapshot a git working tree as a commit, without touching the user's state.

Spike code for experiment 3. Captures tracked changes and untracked files that
.gitignore doesn't exclude, using a throwaway index so the user's index, HEAD,
branches and stash are never modified. Prints the snapshot commit SHA.

    snapshot.py [--repo PATH] [--message MSG]

Writes new blob/tree/commit objects into the repo's object store (harmless and
garbage-collectable) and nothing else.
"""

import argparse
import os
import shutil
import subprocess
import sys
import tempfile


def git(repo: str, *args: str, env: dict[str, str] | None = None) -> str:
    result = subprocess.run(
        ["git", "-C", repo, *args],
        capture_output=True,
        text=True,
        env=env,
    )
    if result.returncode != 0:
        sys.exit(f"git {' '.join(args)} failed ({result.returncode}):\n{result.stderr}")
    return result.stdout.strip()


def snapshot(repo: str, message: str) -> str:
    real_index = git(repo, "rev-parse", "--path-format=absolute", "--git-path", "index")
    head = git(repo, "rev-parse", "--verify", "HEAD")
    with tempfile.TemporaryDirectory(prefix="allmyram-snapshot-") as tmp:
        temp_index = os.path.join(tmp, "index")
        # Starting from a copy of the real index lets git reuse its cached
        # file stats, so unchanged files aren't re-hashed.
        if os.path.exists(real_index):
            shutil.copyfile(real_index, temp_index)
        env = {**os.environ, "GIT_INDEX_FILE": temp_index}
        git(repo, "add", "--all", env=env)
        tree = git(repo, "write-tree", env=env)
    return git(repo, "commit-tree", tree, "-p", head, "-m", message)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--repo", default=".", help="working tree to snapshot (default: .)")
    parser.add_argument("--message", default="allmyram snapshot", help="snapshot commit message")
    args = parser.parse_args()
    print(snapshot(args.repo, args.message))


if __name__ == "__main__":
    main()
