#!/usr/bin/env python3
"""Measure what it costs for an apple/container job to be its own tailcat endpoint.

Spike code for experiment 12. For each run, starts two identical containers:
one idle (`sleep`) as a baseline, one running `tailcat serve --key new --json`
from a mounted linux/arm64 tailcat binary. Reports how long tailcat takes to
print its listen address, tailcat's own memory inside the guest, and the host
footprint of both VMs, so the difference is tailcat's cost to the Mac.

    macos_tailcat_cost.py --tailcat-dir DIR [--runs 3] [--settle 10]

DIR holds the `tailcat` linux/arm64 binary (checked against the release's
checksums.txt). Run on the Mac, with `container system start` done.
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
    return {int(p) for p in run("pgrep", "-f", VM_PROCESS).stdout.split()}


def footprint_mb(pid: int) -> float | None:
    m = re.search(r"Footprint: ([\d.]+) (KB|MB|GB)", run("footprint", str(pid)).stdout)
    if not m:
        return None
    return round(float(m.group(1)) * {"KB": 1 / 1024, "MB": 1, "GB": 1024}[m.group(2)], 1)


def start(name: str, tailcat_dir: str, command: list[str]) -> tuple[int, float]:
    """Start a container and return its VM's host PID and the start time."""
    run("container", "rm", "-f", name)
    before = vm_pids()
    t0 = time.monotonic()
    r = run("container", "run", "-d", "--name", name, "-v", f"{tailcat_dir}:/tc", IMAGE, *command)
    if r.returncode != 0:
        raise RuntimeError(f"{name} failed to start: {r.stderr[-500:]}")
    new = vm_pids() - before
    if len(new) != 1:
        raise RuntimeError(f"{name}: expected one new VM process, found {sorted(new)}")
    return new.pop(), t0


def one_run(tailcat_dir: str, settle: float) -> dict:
    idle, tc = "allmyram-exp12-idle", "allmyram-exp12-tailcat"
    try:
        idle_pid, _ = start(idle, tailcat_dir, ["sleep", "600"])
        tc_pid, t0 = start(tc, tailcat_dir, ["/tc/tailcat", "serve", "--key", "new", "--json", "19999"])
        ready = None
        while time.monotonic() - t0 < 60:
            if "listenAddr" in run("container", "logs", tc).stdout:
                ready = round(time.monotonic() - t0, 2)
                break
            time.sleep(0.05)
        time.sleep(settle)
        status = run("container", "exec", tc, "sh", "-c", "grep -E 'VmRSS|Threads' /proc/$(pidof tailcat)/status").stdout
        rss = re.search(r"VmRSS:\s+(\d+)", status)
        return {
            "ready_s_from_container_start": ready,
            "tailcat_rss_mib_in_guest": round(int(rss.group(1)) / 1024, 1) if rss else None,
            "idle_vm_footprint_mb": footprint_mb(idle_pid),
            "tailcat_vm_footprint_mb": footprint_mb(tc_pid),
        }
    finally:
        run("container", "rm", "-f", idle)
        run("container", "rm", "-f", tc)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--tailcat-dir", required=True)
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--settle", type=float, default=10.0,
                        help="seconds to wait after tailcat is ready before measuring memory")
    args = parser.parse_args()
    for _ in range(args.runs):
        print(json.dumps(one_run(args.tailcat_dir, args.settle)), flush=True)


if __name__ == "__main__":
    main()
