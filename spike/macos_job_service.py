#!/usr/bin/env python3
"""Check that a job can reach a service running in another apple/container VM.

Spike code for experiment 11, the macOS twin of experiment 8. Starts the Cloud
Spanner emulator in one container, reads its address from `container inspect`,
then runs a probe container that polls the emulator's REST liveness endpoint at
that address until 200, creates an instance and reads it back. Reports the
probe's exit code and output, the time from starting the emulator to the probe
exiting, and the host footprint of both VMs.

    macos_job_service.py [--runs 3] [--memory 1G]

Run on the Mac, with `container system start` done.
"""

import argparse
import json
import re
import subprocess
import time

EMULATOR = "gcr.io/cloud-spanner-emulator/emulator:latest"
PROBE_IMAGE = "docker.io/library/python:3.13-alpine"
VM_PROCESS = "com.apple.Virtualization.VirtualMachine"

# Runs inside the probe container; BASE is filled in with the emulator's address.
PROBE = r"""
import json, sys, time, urllib.request, urllib.error
base = sys.argv[1]
def http(method, url, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=2) as r:
            return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()
    except Exception:
        return 0, ""
t0 = time.monotonic()
while http("GET", base + "/instances")[0] != 200:
    if time.monotonic() - t0 > 90:
        raise SystemExit("emulator not live after 90 s")
    time.sleep(0.05)
live = time.monotonic() - t0
s, b = http("POST", base + "/instances", {"instanceId": "probe", "instance": {"config": "emulator-config", "displayName": "probe", "nodeCount": 1}})
if s != 200:
    raise SystemExit(f"create instance returned {s}: {b[:300]}")
s, b = http("GET", base + "/instances/probe")
if s != 200 or "probe" not in b:
    raise SystemExit(f"read-back returned {s}: {b[:300]}")
print(json.dumps({"probe_live_s": round(live, 2), "probe_usable_s": round(time.monotonic() - t0, 2)}), flush=True)
"""


def run(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(list(args), capture_output=True, text=True)


def vm_pids() -> set[int]:
    return {int(p) for p in run("pgrep", "-f", VM_PROCESS).stdout.split()}


def footprint_mb(pid: int) -> float | None:
    m = re.search(r"Footprint: ([\d.]+) (KB|MB|GB)", run("footprint", str(pid)).stdout)
    if not m:
        return None
    return round(float(m.group(1)) * {"KB": 1 / 1024, "MB": 1, "GB": 1024}[m.group(2)], 1)


def container_ip(name: str) -> str:
    info = json.loads(run("container", "inspect", name).stdout)[0]
    text = json.dumps(info)
    m = re.search(r'"(?:address|ipv4Address)": "(\d+\.\d+\.\d+\.\d+)', text)
    if not m:
        raise RuntimeError(f"no IPv4 address in container inspect output: {text[:800]}")
    return m.group(1)


def one_run(memory: str) -> dict:
    name = "allmyram-exp11-emulator"
    run("container", "rm", "-f", name)
    before = vm_pids()
    t0 = time.monotonic()
    r = run("container", "run", "-d", "--name", name, "--memory", memory, EMULATOR)
    if r.returncode != 0:
        raise RuntimeError(f"emulator failed to start: {r.stderr[-500:]}")
    try:
        ip = container_ip(name)
        base = f"http://{ip}:9020/v1/projects/allmyram-spike"
        probe = subprocess.Popen(
            ["container", "run", "--rm", "--memory", memory, PROBE_IMAGE, "python3", "-c", PROBE, base],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        # Measure both VMs while the probe is still running.
        time.sleep(1.0)
        footprints = {pid: footprint_mb(pid) for pid in sorted(vm_pids() - before)}
        out, err = probe.communicate(timeout=180)
        return {
            "emulator_ip": ip,
            "probe_exit": probe.returncode,
            "probe_output": out.strip()[-300:],
            "probe_error": "" if probe.returncode == 0 else err.strip()[-300:],
            "emulator_start_to_probe_exit_s": round(time.monotonic() - t0, 2),
            "vm_footprints_mb": footprints,
        }
    finally:
        run("container", "rm", "-f", name)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--memory", default="1G")
    args = parser.parse_args()
    for img in (EMULATOR, PROBE_IMAGE):
        r = run("container", "image", "pull", img)
        if r.returncode != 0:
            raise SystemExit(f"pull {img} failed: {r.stderr[-500:]}")
    for _ in range(args.runs):
        print(json.dumps(one_run(args.memory)), flush=True)


if __name__ == "__main__":
    main()
