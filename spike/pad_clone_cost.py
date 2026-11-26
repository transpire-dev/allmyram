#!/usr/bin/env python3
"""Time what an eager copy-on-write pad costs per job, on a real filesystem.

Spike code for experiment 26 (scratch pads). For each source directory, makes
a plain copy inside DIR (the "published version"), then times, per run:

- clone: `cp -a --reflink=always` of the version (one FICLONE per file, as
  the runner's clone would make);
- walk: a stat of every entry in the clone (what measuring a pad's size
  costs);
- syncfs: `sync -f` on the filesystem after the clone;
- delete: `rm -rf` of the clone.

It also prints the pool's block-clone counters (`zpool get bcloneused,
bclonesaved`) before and after a clone when DIR is on ZFS, to show the clone
shared blocks rather than copying them.

    pad_clone_cost.py DIR SOURCE... [--runs 3]
    pad_clone_cost.py DIR --make-cargo-target [--runs 3]

--make-cargo-target builds a small Rust project with common heavy
dependencies (tokio, serde, reqwest, clap, regex, sqlx) into DIR/cargo-target
first and uses that target directory as a source. Needs cargo and network.

Prints one JSON line per measurement, then one summary line per source.
"""

import argparse
import json
import os
import pathlib
import shutil
import statistics
import subprocess
import time

CARGO_TOML = """[package]
name = "padprobe"
version = "0.1.0"
edition = "2021"

[dependencies]
tokio = { version = "1", features = ["full"] }
serde = { version = "1", features = ["derive"] }
serde_json = "1"
reqwest = { version = "0.12", features = ["json"] }
clap = { version = "4", features = ["derive"] }
regex = "1"
sqlx = { version = "0.8", features = ["runtime-tokio", "sqlite"] }
"""


def run(*cmd: str, cwd: pathlib.Path | None = None) -> float:
    t0 = time.monotonic()
    subprocess.run(cmd, cwd=cwd, check=True)
    return time.monotonic() - t0


def tree_stats(root: pathlib.Path) -> tuple[int, int]:
    """Entries and apparent bytes (hard links counted once)."""
    entries, size, seen = 0, 0, set()
    for dirpath, dirnames, filenames in os.walk(root):
        for name in dirnames + filenames:
            st = os.lstat(os.path.join(dirpath, name))
            entries += 1
            if (st.st_dev, st.st_ino) not in seen:
                seen.add((st.st_dev, st.st_ino))
                size += st.st_size
    return entries, size


def zpool_counters(path: pathlib.Path) -> dict | None:
    src = subprocess.run(["findmnt", "-no", "SOURCE,FSTYPE", "--target", str(path)],
                         capture_output=True, text=True).stdout.split()
    if len(src) != 2 or src[1] != "zfs":
        return None
    pool = src[0].split("/")[0]
    out = subprocess.run(["zpool", "get", "-Hp", "-o", "property,value", "bcloneused,bclonesaved", pool],
                         capture_output=True, text=True).stdout
    return {k: int(v) for k, v in (line.split("\t") for line in out.splitlines())}


def make_cargo_target(dir: pathlib.Path) -> pathlib.Path:
    proj = dir / "cargo-project"
    target = dir / "cargo-target"
    (proj / "src").mkdir(parents=True, exist_ok=True)
    (proj / "Cargo.toml").write_text(CARGO_TOML)
    (proj / "src" / "main.rs").write_text("fn main() { println!(\"padprobe\"); }\n")
    seconds = run("cargo", "build", "--quiet", "--target-dir", str(target), cwd=proj)
    print(json.dumps({"setup": "cargo build", "seconds": round(seconds, 1)}), flush=True)
    return target


def measure(dir: pathlib.Path, source: pathlib.Path, runs: int) -> None:
    name = source.name
    version = dir / f"version-{name}"
    if version.exists():
        shutil.rmtree(version)
    copy_s = run("cp", "-a", str(source), str(version))
    entries, size = tree_stats(version)
    print(json.dumps({"source": str(source), "entries": entries, "apparent_bytes": size,
                      "plain_copy_s": round(copy_s, 2)}), flush=True)
    results: dict[str, list[float]] = {"clone": [], "walk": [], "syncfs": [], "delete": []}
    for i in range(runs):
        clone = dir / f"clone-{name}-{i}"
        before = zpool_counters(dir)
        results["clone"].append(run("cp", "-a", "--reflink=always", str(version), str(clone)))
        after = zpool_counters(dir)
        t0 = time.monotonic()
        tree_stats(clone)
        results["walk"].append(time.monotonic() - t0)
        results["syncfs"].append(run("sync", "-f", str(clone)))
        results["delete"].append(run("rm", "-rf", str(clone)))
        line = {"source": name, "run": i, **{k: round(v[-1], 3) for k, v in results.items()}}
        if before and after:
            line["bcloneused_delta"] = after["bcloneused"] - before["bcloneused"]
        print(json.dumps(line), flush=True)
    print(json.dumps({"source": name, "summary": True, "entries": entries, "apparent_bytes": size,
                      **{f"{k}_median_s": round(statistics.median(v), 3) for k, v in results.items()}}),
          flush=True)
    shutil.rmtree(version)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("dir", type=pathlib.Path, help="where versions and clones go (the filesystem under test)")
    parser.add_argument("sources", nargs="*", type=pathlib.Path)
    parser.add_argument("--make-cargo-target", action="store_true")
    parser.add_argument("--runs", type=int, default=3)
    args = parser.parse_args()
    args.dir.mkdir(parents=True, exist_ok=True)
    sources = list(args.sources)
    if args.make_cargo_target:
        sources.insert(0, make_cargo_target(args.dir))
    if not sources:
        parser.error("give at least one SOURCE or --make-cargo-target")
    for s in sources:
        measure(args.dir, s, args.runs)


if __name__ == "__main__":
    main()
