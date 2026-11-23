#!/usr/bin/env python3
"""Check that a job and a service can share one sandbox as two containers in a CRI pod.

Spike code for experiment 8. For each runtime handler (runsc, runc), starts a
CRI pod in its own job cgroup (as experiment 7 established), runs the Cloud
Spanner emulator as the first container, then a probe container that reaches
it on localhost: it polls the REST liveness endpoint until 200, then creates
an instance and reads it back. Reports the probe's exit code and output, the
time from pod start to "usable", and the job cgroup's memory peak and current
usage, which is the whole sandbox's memory as the host sees it.

    cri_shared_sandbox.py [--runs 3] [--limit-mib 2048]

Run on the runner host (smaug). Needs passwordless sudo for crictl and the
delegated cgroup from install_cgroup_parent.sh.
"""

import argparse
import json
import pathlib
import subprocess
import tempfile
import time

EMULATOR = "gcr.io/cloud-spanner-emulator/emulator:latest"
PROBE_IMAGE = "docker.io/library/python:3.13-alpine"
JOB_CGROUP_ROOT = "/sys/fs/cgroup/allmyram"
MIB = 2**20
TIMEOUT_S = 120

# Runs inside the probe container; reaches the emulator over the pod's shared
# network namespace, so 127.0.0.1 is the emulator.
PROBE = r"""
import json, time, urllib.request, urllib.error
base = "http://127.0.0.1:9020/v1/projects/allmyram-spike"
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
        raise SystemExit("emulator not live on localhost after 90 s")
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


def crictl(*args: str) -> str:
    r = subprocess.run(["sudo", "-n", "crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-500:]}")
    return r.stdout.strip()


def write_json(directory: pathlib.Path, name: str, data: dict) -> str:
    path = directory / name
    path.write_text(json.dumps(data))
    return str(path)


def one_run(handler: str, limit_mib: int) -> dict:
    uid = f"exp8-{handler}-{time.monotonic_ns()}"
    job_cg = pathlib.Path(JOB_CGROUP_ROOT, uid)
    job_cg.mkdir()
    (job_cg / "memory.max").write_text(str(limit_mib * MIB))
    (job_cg / "memory.swap.max").write_text("0")
    pod = None
    try:
        with tempfile.TemporaryDirectory(prefix="allmyram-exp8-") as tmp:
            d = pathlib.Path(tmp)
            pod_cfg = {
                "metadata": {"name": uid, "namespace": "allmyram", "uid": uid, "attempt": 1},
                # containerd writes logs as root; read them back with `crictl logs`.
                "log_directory": f"/tmp/allmyram-exp8/{uid}",
                "linux": {"cgroup_parent": "/" + str(job_cg.relative_to("/sys/fs/cgroup"))},
            }
            service_cfg = {"metadata": {"name": "spanner-emulator"}, "image": {"image": EMULATOR},
                           "log_path": "service.log", "linux": {}}
            job_cfg = {"metadata": {"name": "job"}, "image": {"image": PROBE_IMAGE},
                       "command": ["python3", "-c", PROBE], "log_path": "job.log", "linux": {}}
            pod_json = write_json(d, "pod.json", pod_cfg)
            service_json = write_json(d, "service.json", service_cfg)
            job_json = write_json(d, "job.json", job_cfg)

            t0 = time.monotonic()
            pod = crictl("runp", "--runtime", handler, pod_json)
            service = crictl("create", pod, service_json, pod_json)
            crictl("start", service)
            job = crictl("create", pod, job_json, pod_json)
            crictl("start", job)
            while True:
                status = json.loads(crictl("inspect", job))["status"]
                if status["state"] == "CONTAINER_EXITED":
                    break
                if time.monotonic() - t0 > TIMEOUT_S:
                    raise RuntimeError(f"probe still running after {TIMEOUT_S} s")
                time.sleep(0.1)
            seconds = time.monotonic() - t0
            current = int((job_cg / "memory.current").read_text())
            peak = int((job_cg / "memory.peak").read_text())
            logs = subprocess.run(["sudo", "-n", "crictl", "logs", job], capture_output=True, text=True)
            service_state = json.loads(crictl("inspect", service))["status"]["state"]
            return {
                "handler": handler,
                "probe_exit": status["exitCode"],
                "probe_output": (logs.stdout + logs.stderr).strip()[-300:],
                "pod_start_to_probe_exit_s": round(seconds, 2),
                "service_state": service_state,
                "cgroup_current_mib": round(current / MIB, 1),
                "cgroup_peak_mib": round(peak / MIB, 1),
            }
    finally:
        if pod:
            subprocess.run(["sudo", "-n", "crictl", "stopp", pod], capture_output=True)
            subprocess.run(["sudo", "-n", "crictl", "rmp", pod], capture_output=True)
        job_cg.rmdir()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--limit-mib", type=int, default=2048)
    args = parser.parse_args()
    for img in (EMULATOR, PROBE_IMAGE):
        crictl("pull", img)
    for _ in range(args.runs):
        for handler in ("runsc", "runc"):
            print(json.dumps(one_run(handler, args.limit_mib)), flush=True)


if __name__ == "__main__":
    main()
