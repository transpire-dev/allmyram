#!/usr/bin/env python3
"""Check what two sandboxes sharing one host directory see of each other.

Spike code for experiment 25 (scratch pads). For each runtime handler
(runsc, then runc as the baseline), starts two CRI pods, A and B, each in its
own sandbox, with the same fresh host directory mounted at /pad. They take
turns through marker files:

- A takes an exclusive flock() and an exclusive POSIX lockf() lock, writes
  shared.txt = "v1" and creates a-ready.
- B reads shared.txt, tries both locks without blocking, tries a flock() this
  script holds on the host, then creates b-ready.
- A, once it sees b-ready, overwrites shared.txt with "v2", holds its locks
  for 8 s more, then releases them.
- B polls shared.txt until it reads "v2", then takes the flock() blocking and
  reports how long it waited.

Every event is a JSON line with the wall-clock time, so the delays between
one sandbox writing and the other seeing it can be read off. A summary line
per handler follows.

    cri_shared_mount.py [--handlers runsc,runc]

Run on smaug as a developer set up by deploy/linux/dev-host.sh: it uses
containerd's socket through group allmyram-warden (no sudo), the delegated
cgroup /sys/fs/cgroup/allmyram-dev and /var/lib/allmyram-dev.
"""

import argparse
import fcntl
import json
import os
import pathlib
import subprocess
import tempfile
import time

IMAGE = "docker.io/library/python:3.13-alpine"
CGROUP_ROOT = pathlib.Path("/sys/fs/cgroup/allmyram-dev")
PAD_ROOT = pathlib.Path("/var/lib/allmyram-dev/exp25")
TIMEOUT_S = 90

# Runs in both pods; argv[1] is "a" or "b".
PROBE = r"""
import fcntl, json, os, signal, sys, time
role, d = sys.argv[1], "/pad"
def log(**k):
    print(json.dumps({"role": role, "t": round(time.time(), 3), **k}), flush=True)
def wait_for(name, limit=40):
    t0 = time.time()
    while not os.path.exists(f"{d}/{name}"):
        if time.time() - t0 > limit:
            log(ev=f"gave up waiting for {name}")
            sys.exit(1)
        time.sleep(0.01)
    log(ev=f"saw {name}", waited=round(time.time() - t0, 3))
def try_lock(name, how):
    f = open(f"{d}/{name}", "a")
    try:
        if how == "flock":
            fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        else:
            fcntl.lockf(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        log(ev=f"{how} {name}", result="acquired")
        f.close()
    except OSError as e:
        log(ev=f"{how} {name}", result="blocked", errno=e.errno)
if role == "a":
    lf = open(f"{d}/flock.lock", "a"); fcntl.flock(lf, fcntl.LOCK_EX)
    pf = open(f"{d}/posix.lock", "a"); fcntl.lockf(pf, fcntl.LOCK_EX)
    log(ev="holding flock and lockf")
    with open(f"{d}/shared.txt", "w") as s: s.write("v1")
    open(f"{d}/a-ready", "w").close()
    wait_for("b-ready")
    with open(f"{d}/shared.txt", "w") as s: s.write("v2")
    log(ev="wrote v2")
    time.sleep(8)
    fcntl.flock(lf, fcntl.LOCK_UN); fcntl.lockf(pf, fcntl.LOCK_UN)
    log(ev="released")
    time.sleep(3)
else:
    wait_for("a-ready")
    log(ev="read shared.txt", content=open(f"{d}/shared.txt").read())
    try_lock("flock.lock", "flock")
    try_lock("posix.lock", "lockf")
    try_lock("host.lock", "flock")
    open(f"{d}/b-ready", "w").close()
    t0 = time.time()
    while open(f"{d}/shared.txt").read() != "v2":
        if time.time() - t0 > 30:
            log(ev="never read v2"); sys.exit(1)
        time.sleep(0.01)
    log(ev="read v2", waited=round(time.time() - t0, 3))
    signal.alarm(20)
    t0 = time.time()
    f = open(f"{d}/flock.lock", "a"); fcntl.flock(f, fcntl.LOCK_EX)
    log(ev="blocking flock acquired", waited=round(time.time() - t0, 3))
"""


def crictl(*args: str) -> str:
    r = subprocess.run(["crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-500:]}")
    return r.stdout.strip()


def start_pod(handler: str, role: str, pad: pathlib.Path, tmp: pathlib.Path) -> tuple[str, str, pathlib.Path]:
    uid = f"exp25-{handler}-{role}-{time.monotonic_ns()}"
    cg = CGROUP_ROOT / uid
    cg.mkdir()
    (cg / "memory.max").write_text(str(256 * 2**20))
    pod_cfg = {
        "metadata": {"name": uid, "namespace": "allmyram-exp25", "uid": uid, "attempt": 1},
        "log_directory": f"/var/lib/allmyram-dev/logs/{uid}",  # its ACL lets crictl logs read them
        "linux": {"cgroup_parent": "/" + str(cg.relative_to("/sys/fs/cgroup"))},
    }
    ctr_cfg = {
        "metadata": {"name": "probe"},
        "image": {"image": IMAGE},
        "command": ["python3", "-c", PROBE, role],
        "mounts": [{"container_path": "/pad", "host_path": str(pad)}],
        "log_path": "probe.log",
        "linux": {"security_context": {"run_as_user": {"value": os.getuid()}}},
    }
    (tmp / f"{role}-pod.json").write_text(json.dumps(pod_cfg))
    (tmp / f"{role}-ctr.json").write_text(json.dumps(ctr_cfg))
    pod = crictl("runp", "--runtime", handler, str(tmp / f"{role}-pod.json"))
    ctr = crictl("create", pod, str(tmp / f"{role}-ctr.json"), str(tmp / f"{role}-pod.json"))
    crictl("start", ctr)
    return pod, ctr, cg


def one_handler(handler: str) -> None:
    pad = PAD_ROOT / f"{handler}-{time.monotonic_ns()}"
    pad.mkdir(parents=True)
    pads = []
    host_lock = open(pad / "host.lock", "a")
    fcntl.flock(host_lock, fcntl.LOCK_EX)
    try:
        with tempfile.TemporaryDirectory(prefix="allmyram-exp25-") as t:
            tmp = pathlib.Path(t)
            for role in ("a", "b"):
                pads.append(start_pod(handler, role, pad, tmp))
            t0 = time.monotonic()
            exits = {}
            while len(exits) < 2:
                for role, (_, ctr, _) in zip(("a", "b"), pads):
                    st = json.loads(crictl("inspect", ctr))["status"]
                    if st["state"] == "CONTAINER_EXITED":
                        exits[role] = st["exitCode"]
                if time.monotonic() - t0 > TIMEOUT_S:
                    raise RuntimeError(f"{handler}: probes still running after {TIMEOUT_S} s")
                time.sleep(0.2)
            events = []
            for role, (_, ctr, _) in zip(("a", "b"), pads):
                for line in crictl("logs", ctr).splitlines():
                    try:
                        events.append(json.loads(line))
                    except json.JSONDecodeError:
                        events.append({"role": role, "raw": line})
            events.sort(key=lambda e: e.get("t", 0))
            for e in events:
                print(json.dumps({"handler": handler, **e}), flush=True)
            by = {e.get("ev"): e for e in events if "ev" in e}
            v2_delay = None
            if "wrote v2" in by and "read v2" in by:
                v2_delay = round(by["read v2"]["t"] - by["wrote v2"]["t"], 3)
            print(json.dumps({
                "handler": handler, "summary": True, "exits": exits,
                "b_flock_while_a_holds": by.get("flock flock.lock", {}).get("result"),
                "b_lockf_while_a_holds": by.get("lockf posix.lock", {}).get("result"),
                "b_flock_while_host_holds": by.get("flock host.lock", {}).get("result"),
                "a_saw_b_ready_after_s": by.get("saw b-ready", {}).get("waited"),
                "b_saw_a_ready_after_s": by.get("saw a-ready", {}).get("waited"),
                "v2_write_to_read_s": v2_delay,
                "b_blocking_flock_waited_s": by.get("blocking flock acquired", {}).get("waited"),
            }), flush=True)
    finally:
        for pod, _, cg in pads:
            subprocess.run(["crictl", "stopp", pod], capture_output=True)
            subprocess.run(["crictl", "rmp", pod], capture_output=True)
            cg.rmdir()
        host_lock.close()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--handlers", default="runsc,runc")
    args = parser.parse_args()
    crictl("pull", IMAGE)
    for handler in args.handlers.split(","):
        one_handler(handler)


if __name__ == "__main__":
    main()
