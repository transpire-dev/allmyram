#!/usr/bin/env python3
"""Time how long a service container takes to become usable, under a given OCI runtime.

Spike code for experiment 5. Starts the Cloud Spanner emulator with rootless
Podman, polls its REST liveness endpoint from the host until it answers 200,
then proves readiness by creating an instance and reading it back. Reports
time-to-live, time-to-usable and the resident memory of the container's
process tree, then removes the container.

    service_ready.py --runtime runsc|crun [--runs N] [--runsc-network host|sandbox]

Run on the runner host (smaug), not the laptop.
"""

import argparse
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request

IMAGE = "gcr.io/cloud-spanner-emulator/emulator:latest"
HOST_PORT = 19020
BASE = f"http://127.0.0.1:{HOST_PORT}/v1/projects/allmyram-spike"
RUNSC = os.path.expanduser("~/.local/opt/gvisor/runsc")
TIMEOUT_S = 120


def podman_args(runtime: str, runsc_network: str) -> list[str]:
    if runtime == "runsc":
        # Rootless gVisor can't get a cgroup on this host (experiment 2).
        # Published ports don't reach gVisor's own netstack under rootless
        # Podman's pasta networking; network=host is what works (experiment 5).
        return [
            "podman", "--runtime", RUNSC,
            "--runtime-flag", "ignore-cgroups",
            "--runtime-flag", f"network={runsc_network}",
        ]
    return ["podman"]


def http(method: str, url: str, body: dict | None = None) -> tuple[int, str]:
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=2) as resp:
            return resp.status, resp.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()
    except (urllib.error.URLError, ConnectionError, TimeoutError):
        return 0, ""


def tree_rss_mib(root_pid: int) -> float:
    """Sum VmRSS over root_pid and all its descendants."""
    children: dict[int, list[int]] = {}
    for entry in os.listdir("/proc"):
        if not entry.isdigit():
            continue
        try:
            with open(f"/proc/{entry}/stat") as f:
                ppid = int(f.read().rsplit(")", 1)[1].split()[1])
        except (OSError, IndexError, ValueError):
            continue
        children.setdefault(ppid, []).append(int(entry))
    total_kib, stack = 0, [root_pid]
    while stack:
        pid = stack.pop()
        stack.extend(children.get(pid, []))
        try:
            with open(f"/proc/{pid}/status") as f:
                for line in f:
                    if line.startswith("VmRSS:"):
                        total_kib += int(line.split()[1])
        except OSError:
            pass
    return total_kib / 1024


def one_run(runtime: str, runsc_network: str) -> dict:
    name = f"allmyram-exp5-{runtime}"
    subprocess.run(["podman", "rm", "-f", name], capture_output=True)
    t0 = time.monotonic()
    start = subprocess.run(
        [*podman_args(runtime, runsc_network), "run", "-d", "--name", name, "-p", f"127.0.0.1:{HOST_PORT}:9020", IMAGE],
        capture_output=True,
        text=True,
    )
    if start.returncode != 0:
        sys.exit(f"{runtime}: container failed to start:\n{start.stderr}")
    try:
        live = None
        while time.monotonic() - t0 < TIMEOUT_S:
            if http("GET", f"{BASE}/instances")[0] == 200:
                live = time.monotonic() - t0
                break
            time.sleep(0.05)
        if live is None:
            logs = subprocess.run(["podman", "logs", name], capture_output=True, text=True)
            sys.exit(f"{runtime}: not live after {TIMEOUT_S}s. Logs:\n{logs.stdout[-2000:]}{logs.stderr[-2000:]}")
        status, body = http(
            "POST",
            f"{BASE}/instances",
            {"instanceId": "probe", "instance": {"config": "emulator-config", "displayName": "probe", "nodeCount": 1}},
        )
        if status != 200:
            sys.exit(f"{runtime}: create instance returned {status}: {body[:500]}")
        status, body = http("GET", f"{BASE}/instances/probe")
        if status != 200 or "probe" not in body:
            sys.exit(f"{runtime}: read-back returned {status}: {body[:500]}")
        usable = time.monotonic() - t0
        pid = int(subprocess.run(["podman", "inspect", name, "--format", "{{.State.Pid}}"], capture_output=True, text=True).stdout.strip())
        label = f"runsc/network={runsc_network}" if runtime == "runsc" else runtime
        return {"runtime": label, "live_s": round(live, 2), "usable_s": round(usable, 2), "rss_mib": round(tree_rss_mib(pid), 1)}
    finally:
        subprocess.run(["podman", "rm", "-f", name], capture_output=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--runtime", choices=["runsc", "crun"], required=True)
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--runsc-network", choices=["sandbox", "host"], default="host",
                        help="gVisor network mode (default: host; sandbox can't be reached via published ports)")
    args = parser.parse_args()
    for _ in range(args.runs):
        print(json.dumps(one_run(args.runtime, args.runsc_network)), flush=True)


if __name__ == "__main__":
    main()
