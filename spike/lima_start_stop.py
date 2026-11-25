#!/usr/bin/env python3
"""Time a Lima VM's stop and start, and what it holds in the Mac's memory.

Spike code for experiment 17. Needs the `allmyram` Lima instance from
spike/lima_allmyram.yaml, created and started once. Each cycle stops the VM,
starts it, then runs a gVisor pod (alpine `true`, image cached) through
crictl, timing each step. Then, with the VM running, it reads the VM
process's host footprint idle, during a job holding 2 GiB, and 60 s after
the job ends; and times a fresh pull of a large image against a cached one.
One JSON line per measurement.

    python3 spike/lima_start_stop.py --cycles 5

--instance names another instance (experiment 22's x22), in the LIMA_HOME
taken from the environment.

Run on the Mac, as the user. With other Virtualization.framework VMs
running, the instance's own is the first one started after its host agent.
"""

import argparse
import json
import os
import re
import subprocess
import time

INSTANCE = "allmyram"
VM_PROCESS = "com.apple.Virtualization.VirtualMachine"
SMALL = "docker.io/library/alpine:3.20"
BIG = "ghcr.io/astral-sh/uv:0.12.0-python3.14-trixie-slim"

POD = '{"metadata":{"name":"%(name)s","namespace":"allmyram","uid":"%(name)s"},"log_directory":"/tmp/%(name)s"}'
CTR = '{"metadata":{"name":"main"},"image":{"image":"%(image)s"},"command":%(command)s,"log_path":"main.log"}'


def run(*args: str, check: bool = True) -> subprocess.CompletedProcess:
    return subprocess.run(args, capture_output=True, text=True, check=check)


def vm(script: str, check: bool = True) -> subprocess.CompletedProcess:
    return run("limactl", "shell", INSTANCE, "sudo", "bash", "-c", script, check=check)


def started(pid: str) -> float:
    out = run("ps", "-o", "lstart=", "-p", pid, check=False).stdout.strip()
    return time.mktime(time.strptime(out, "%a %b %d %H:%M:%S %Y")) if out else 0.0


def instance_vm_pid() -> str | None:
    """The instance's Virtualization.framework process.

    launchd starts it, not Lima's host agent, so it is the first VM process
    that started no earlier than the instance's host agent (vz.pid). None
    when the instance is not running.
    """
    pids = run("pgrep", "-f", VM_PROCESS, check=False).stdout.split()
    home = os.environ.get("LIMA_HOME", os.path.expanduser("~/.lima"))
    try:
        agent = open(os.path.join(home, INSTANCE, "vz.pid")).read().strip()
    except OSError:
        return None
    t0 = started(agent)
    if not t0:
        return None
    after = sorted((started(p) - t0, p) for p in pids if started(p) >= t0)
    return after[0][1] if after else None


def footprint_mb() -> float | None:
    pid = instance_vm_pid()
    if pid is None:
        return None
    m = re.search(r"Footprint: ([\d.]+) (KB|MB|GB)", run("footprint", pid, check=False).stdout)
    if not m:
        return None
    return float(m.group(1)) * {"KB": 1 / 1024, "MB": 1, "GB": 1024}[m.group(2)]


def gvisor_pod(name: str, image: str, command: list[str], wait: bool = True) -> None:
    """Run one container in a runsc pod; with wait, until it has exited, then remove the pod."""
    pod = POD % {"name": name}
    ctr = CTR % {"image": image, "command": json.dumps(command)}
    script = f"""set -e
cd /tmp && echo '{pod}' > {name}-pod.json && echo '{ctr}' > {name}-ctr.json
cid=$(crictl run --runtime runsc {name}-ctr.json {name}-pod.json)
"""
    if wait:
        script += f"""until crictl inspect "$cid" | grep -q '"state": "CONTAINER_EXITED"'; do sleep 0.05; done
crictl rmp -f $(crictl pods -q --name {name}) >/dev/null
"""
    vm(script)


def cycle(i: int) -> dict:
    t0 = time.monotonic()
    run("limactl", "stop", INSTANCE)
    stop = time.monotonic() - t0
    stopped_fp = footprint_mb()
    t0 = time.monotonic()
    run("limactl", "start", "--tty=false", INSTANCE)
    start = time.monotonic() - t0
    gvisor_pod(f"cycle{i}", SMALL, ["true"])
    to_pod = time.monotonic() - t0
    return {"cycle": i, "stop_s": round(stop, 2), "footprint_when_stopped_mb": stopped_fp,
            "start_s": round(start, 2), "start_to_pod_exited_s": round(to_pod, 2)}


def memory() -> list[dict]:
    out = [{"phase": "idle after start", "footprint_mb": footprint_mb()}]
    gvisor_pod("hold", "docker.io/library/python:3.13-alpine",
               ["python3", "-c", "import time; b = bytearray(2 << 30); b[::4096] = b'x' * len(b[::4096]); time.sleep(30)"],
               wait=False)
    time.sleep(20)
    out.append({"phase": "during 2 GiB job", "footprint_mb": footprint_mb()})
    vm("until crictl ps -a --name main -q | xargs -r crictl inspect | grep -q CONTAINER_EXITED; do sleep 0.5; done; "
       "crictl rmp -f $(crictl pods -q --name hold) >/dev/null")
    out.append({"phase": "job ended, pod removed", "footprint_mb": footprint_mb()})
    time.sleep(60)
    out.append({"phase": "60 s after job", "footprint_mb": footprint_mb()})
    return out


def pulls() -> list[dict]:
    vm(f"crictl rmi {BIG} >/dev/null 2>&1 || true")
    out = []
    for label in ("fresh", "cached"):
        t0 = time.monotonic()
        vm(f"crictl pull {BIG} >/dev/null")
        out.append({"pull": label, "image": BIG, "seconds": round(time.monotonic() - t0, 2)})
    return out


def main() -> None:
    global INSTANCE
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--cycles", type=int, default=5)
    parser.add_argument("--instance", default=INSTANCE)
    args = parser.parse_args()
    INSTANCE = args.instance
    vm(f"crictl pull {SMALL} >/dev/null && crictl pull docker.io/library/python:3.13-alpine >/dev/null")
    for i in range(args.cycles):
        print(json.dumps(cycle(i)), flush=True)
    for m in memory():
        print(json.dumps(m), flush=True)
    for p in pulls():
        print(json.dumps(p), flush=True)


if __name__ == "__main__":
    main()
