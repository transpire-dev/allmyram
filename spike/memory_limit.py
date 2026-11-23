#!/usr/bin/env python3
"""Check that a container memory limit stops only the job that exceeds it.

Spike code for experiment 7. Runs a Python process that writes N MiB under
rootful containerd (via `sudo -n nerdctl`) with a memory limit and swap
disabled for the container, and reports the exit code and how long it took.
A separate long-running container shows the limit the host cgroup actually
carries, so we know the limit is the host's and not only gVisor's.

    memory_limit.py [--limit-mib 256] [--runs 3]

Run on the runner host (smaug). Needs passwordless sudo for nerdctl.
"""

import argparse
import json
import subprocess
import time

IMAGE = "docker.io/library/python:3.13-alpine"
RUNTIMES = {"runsc": "io.containerd.runsc.v1", "runc": "io.containerd.runc.v2"}


def nerdctl(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(["sudo", "-n", "nerdctl", *args], capture_output=True, text=True)


def allocate(runtime: str, limit_mib: int, alloc_mib: int) -> dict:
    # bytes * n writes every page, so the memory is really used, not just reserved.
    code = f"b = b'x' * ({alloc_mib} * 2**20); print('allocated', len(b) // 2**20, 'MiB')"
    t0 = time.monotonic()
    r = nerdctl(
        "run", "--rm", "--runtime", RUNTIMES[runtime],
        "--memory", f"{limit_mib}m", "--memory-swap", f"{limit_mib}m",
        IMAGE, "python3", "-c", code,
    )
    return {
        "runtime": runtime,
        "limit_mib": limit_mib,
        "alloc_mib": alloc_mib,
        "exit": r.returncode,
        "seconds": round(time.monotonic() - t0, 2),
        "stdout": r.stdout.strip()[-200:],
        "stderr": r.stderr.strip()[-300:],
    }


def host_cgroup_limit(runtime: str, limit_mib: int) -> dict:
    name = f"allmyram-exp7-{runtime}"
    nerdctl("rm", "-f", name)
    start = nerdctl(
        "run", "-d", "--name", name, "--runtime", RUNTIMES[runtime],
        "--memory", f"{limit_mib}m", "--memory-swap", f"{limit_mib}m",
        IMAGE, "sleep", "60",
    )
    if start.returncode != 0:
        return {"runtime": runtime, "error": start.stderr.strip()[-300:]}
    try:
        cid = start.stdout.strip()
        found = subprocess.run(
            ["find", "/sys/fs/cgroup", "-type", "d", "-name", f"*{cid}*"],
            capture_output=True, text=True,
        ).stdout.split()
        out = {"runtime": runtime, "cgroups": []}
        for path in found:
            entry = {"path": path}
            for f in ("memory.max", "memory.swap.max"):
                try:
                    with open(f"{path}/{f}") as fh:
                        entry[f] = fh.read().strip()
                except OSError as e:
                    entry[f] = f"unreadable: {e.strerror}"
            out["cgroups"].append(entry)
        return out
    finally:
        nerdctl("rm", "-f", name)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--limit-mib", type=int, default=256)
    parser.add_argument("--runs", type=int, default=3)
    args = parser.parse_args()
    for runtime in RUNTIMES:
        print(json.dumps(host_cgroup_limit(runtime, args.limit_mib)), flush=True)
    for _ in range(args.runs):
        for runtime in RUNTIMES:
            for alloc in (args.limit_mib // 2, args.limit_mib * 2):
                print(json.dumps(allocate(runtime, args.limit_mib, alloc)), flush=True)


if __name__ == "__main__":
    main()
