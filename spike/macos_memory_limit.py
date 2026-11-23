#!/usr/bin/env python3
"""Check that an apple/container memory limit stops only the job that exceeds it.

Spike code for experiment 10, the macOS twin of experiment 7. Runs a Python
process that writes N MiB inside a container started with `--memory`, and
reports the exit code, output and wall time. Each container is its own VM,
so the limit is the VM's memory size and the kernel inside the VM enforces it.

    macos_memory_limit.py [--limit 256M] [--runs 3]

Run on the Mac, with `container system start` done.
"""

import argparse
import json
import subprocess
import time

IMAGE = "docker.io/library/python:3.13-alpine"


def allocate(limit: str, alloc_mib: int) -> dict:
    # bytes * n writes every page, so the memory is really used, not just reserved.
    code = f"b = b'x' * ({alloc_mib} * 2**20); print('allocated', len(b) // 2**20, 'MiB', flush=True)"
    t0 = time.monotonic()
    r = subprocess.run(
        ["container", "run", "--rm", "--memory", limit, IMAGE, "python3", "-c", code],
        capture_output=True, text=True,
    )
    return {
        "limit": limit,
        "alloc_mib": alloc_mib,
        "exit": r.returncode,
        "seconds": round(time.monotonic() - t0, 2),
        "stdout": r.stdout.strip()[-200:],
        "stderr": r.stderr.strip()[-300:],
    }


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--limit", default="256M")
    parser.add_argument("--runs", type=int, default=3)
    args = parser.parse_args()
    limit_mib = int(args.limit.rstrip("M"))
    for _ in range(args.runs):
        for alloc in (limit_mib // 2, limit_mib * 2):
            print(json.dumps(allocate(args.limit, alloc)), flush=True)


if __name__ == "__main__":
    main()
