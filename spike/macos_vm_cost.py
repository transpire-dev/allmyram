#!/usr/bin/env python3
"""Measure what one apple/container VM per container costs to start and to keep.

Spike code for experiment 9. Times `container run --rm <image> true` (warm:
image, kernel and init image already present), then starts an idle container
at each requested memory size and reads the host-side physical footprint of
its Virtualization.framework VM process with `footprint`, alongside the
memory the guest itself reports through `container stats`.

    macos_vm_cost.py [--runs 5] [--memory default 256M 2G]

Run on the Mac, with `container system start` done.
"""

import argparse
import json
import re
import subprocess
import time

IMAGE = "docker.io/library/alpine:3.20"
VM_PROCESS = "com.apple.Virtualization.VirtualMachine"


def run(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(list(args), capture_output=True, text=True)


def vm_pids() -> set[int]:
    out = run("pgrep", "-f", VM_PROCESS).stdout.split()
    return {int(p) for p in out}


def footprint_mb(pid: int) -> float | None:
    m = re.search(r"Footprint: ([\d.]+) (KB|MB|GB)", run("footprint", str(pid)).stdout)
    if not m:
        return None
    scale = {"KB": 1 / 1024, "MB": 1, "GB": 1024}[m.group(2)]
    return round(float(m.group(1)) * scale, 1)


def warm_start(runs: int) -> list[float]:
    times = []
    for _ in range(runs):
        t0 = time.monotonic()
        r = run("container", "run", "--rm", IMAGE, "true")
        if r.returncode != 0:
            raise RuntimeError(f"container run failed: {r.stderr[-500:]}")
        times.append(round(time.monotonic() - t0, 2))
    return times


def idle_footprint(memory: str) -> dict:
    name = f"allmyram-exp9-{memory.lower()}"
    run("container", "rm", "-f", name)
    before = vm_pids()
    args = ["container", "run", "-d", "--name", name]
    if memory != "default":
        args += ["--memory", memory]
    r = run(*args, IMAGE, "sleep", "300")
    if r.returncode != 0:
        raise RuntimeError(f"container run -d failed: {r.stderr[-500:]}")
    try:
        time.sleep(3)
        new = vm_pids() - before
        stats = json.loads(run("container", "stats", "--no-stream", "--format", "json", name).stdout or "[]")
        return {
            "memory": memory,
            "vm_pids": sorted(new),
            "host_footprint_mb": [footprint_mb(p) for p in sorted(new)],
            "guest_stats": stats,
        }
    finally:
        run("container", "rm", "-f", name)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--runs", type=int, default=5)
    parser.add_argument("--memory", nargs="+", default=["default", "256M", "2G"])
    args = parser.parse_args()
    print(json.dumps({"warm_start_s": warm_start(args.runs)}), flush=True)
    for memory in args.memory:
        print(json.dumps(idle_footprint(memory)), flush=True)


if __name__ == "__main__":
    main()
