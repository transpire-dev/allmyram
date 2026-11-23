#!/usr/bin/env python3
"""Check that a memory limit set through containerd's CRI stops only the job that exceeds it.

Spike code for experiment 7. For each runtime handler (runsc, runc), starts a
CRI pod sandbox, then a container in it with a memory limit (swap disabled)
that writes N MiB. Reports the container's exit code, reason and output, and
the memory.max/memory.swap.max of every host cgroup belonging to the pod, so
we can see where the limit actually lands.

    cri_memory_limit.py [--limit-mib 256] [--runs 3]

Run on the runner host (smaug). Needs passwordless sudo for crictl.
"""

import argparse
import json
import pathlib
import subprocess
import tempfile
import time

IMAGE = "docker.io/library/python:3.13-alpine"
MIB = 2**20
# Delegated to the spike user by install_cgroup_parent.sh.
JOB_CGROUP_ROOT = "/sys/fs/cgroup/allmyram"


def crictl(*args: str) -> str:
    r = subprocess.run(["sudo", "-n", "crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-500:]}")
    return r.stdout.strip()


def write_json(directory: pathlib.Path, name: str, data: dict) -> str:
    path = directory / name
    path.write_text(json.dumps(data))
    return str(path)


def host_cgroups(pod_id: str, container_id: str) -> list[dict]:
    found = subprocess.run(
        ["find", "/sys/fs/cgroup", "-type", "d", "(", "-name", f"*{pod_id}*", "-o", "-name", f"*{container_id}*",
         "-o", "-path", f"{JOB_CGROUP_ROOT}/*", ")"],
        capture_output=True, text=True,
    ).stdout.split()
    out = []
    for path in found:
        entry = {"path": path.removeprefix("/sys/fs/cgroup")}
        for f in ("memory.max", "memory.swap.max", "memory.peak"):
            try:
                entry[f] = pathlib.Path(path, f).read_text().strip()
            except OSError as e:
                entry[f] = f"unreadable: {e.strerror}"
        out.append(entry)
    return out


def one_run(handler: str, limit_mib: int, alloc_mib: int, show_cgroups: bool, pod_limit: bool, job_cgroup: bool) -> dict:
    with tempfile.TemporaryDirectory(prefix="allmyram-exp7-") as tmp:
        d = pathlib.Path(tmp)
        uid = f"exp7-{handler}-{alloc_mib}-{time.monotonic_ns()}"
        pod_cfg = {
            "metadata": {"name": uid, "namespace": "allmyram", "uid": uid, "attempt": 1},
            # containerd writes logs as root; read them back with `crictl logs`.
            "log_directory": f"/tmp/allmyram-exp7/{uid}",
            "linux": {},
        }
        if pod_limit:
            # CRI's pod-level resources: what Kubernetes sets from the sum of a
            # pod's container limits. gVisor runs the whole pod in one sandbox.
            pod_cfg["linux"]["resources"] = {
                "memory_limit_in_bytes": limit_mib * MIB,
                "memory_swap_limit_in_bytes": limit_mib * MIB,
            }
        job_cg = pathlib.Path(JOB_CGROUP_ROOT, uid)
        if job_cgroup:
            # What the kubelet does for a pod: a cgroup holding the limits, given
            # to containerd as the pod's parent, so the sandbox lands inside it.
            job_cg.mkdir()
            (job_cg / "memory.max").write_text(str(limit_mib * MIB))
            (job_cg / "memory.swap.max").write_text("0")
            pod_cfg["linux"]["cgroup_parent"] = "/" + str(job_cg.relative_to("/sys/fs/cgroup"))
        # bytes * n writes every page, so the memory is really used, not just reserved.
        code = f"b = b'x' * ({alloc_mib} * {MIB}); print('allocated', len(b) // {MIB}, 'MiB', flush=True)"
        if show_cgroups:
            code += "; import time; time.sleep(3)"
        ctr_cfg = {
            "metadata": {"name": "job"},
            "image": {"image": IMAGE},
            "command": ["python3", "-c", code],
            "log_path": "job.log",
            "linux": {
                "resources": {
                    "memory_limit_in_bytes": limit_mib * MIB,
                    "memory_swap_limit_in_bytes": limit_mib * MIB,
                }
            },
        }
        pod_json = write_json(d, "pod.json", pod_cfg)
        ctr_json = write_json(d, "ctr.json", ctr_cfg)
        t0 = time.monotonic()
        pod = crictl("runp", "--runtime", handler, pod_json)
        try:
            cid = crictl("create", pod, ctr_json, pod_json)
            crictl("start", cid)
            cgroups = None
            if show_cgroups:
                time.sleep(1.5)
                cgroups = host_cgroups(pod, cid)
            while True:
                status = json.loads(crictl("inspect", cid))["status"]
                if status["state"] == "CONTAINER_EXITED":
                    break
                if time.monotonic() - t0 > 120:
                    raise RuntimeError("container still running after 120 s")
                time.sleep(0.1)
            seconds = time.monotonic() - t0
            logs = subprocess.run(["sudo", "-n", "crictl", "logs", cid], capture_output=True, text=True)
            result = {
                "handler": handler,
                "pod_limit": pod_limit,
                "job_cgroup": job_cgroup,
                "limit_mib": limit_mib,
                "alloc_mib": alloc_mib,
                "exit": status["exitCode"],
                "reason": status.get("reason"),
                "seconds": round(seconds, 2),
                "output": (logs.stdout + logs.stderr).strip()[-200:],
            }
            if cgroups is not None:
                result["cgroups"] = cgroups
            return result
        finally:
            subprocess.run(["sudo", "-n", "crictl", "stopp", pod], capture_output=True)
            subprocess.run(["sudo", "-n", "crictl", "rmp", pod], capture_output=True)
            if job_cgroup:
                job_cg.rmdir()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--limit-mib", type=int, default=256)
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--pod-limit", action="store_true",
                        help="also set the limit on the pod sandbox, not only the container")
    parser.add_argument("--job-cgroup", action="store_true",
                        help="also put the pod in a per-job cgroup under %s carrying the limit" % JOB_CGROUP_ROOT)
    args = parser.parse_args()
    crictl("pull", IMAGE)
    for handler in ("runsc", "runc"):
        print(json.dumps(one_run(handler, args.limit_mib, args.limit_mib // 2, show_cgroups=True, pod_limit=args.pod_limit, job_cgroup=args.job_cgroup)), flush=True)
    for _ in range(args.runs):
        for handler in ("runsc", "runc"):
            for alloc in (args.limit_mib // 2, args.limit_mib * 2):
                print(json.dumps(one_run(handler, args.limit_mib, alloc, show_cgroups=False, pod_limit=args.pod_limit, job_cgroup=args.job_cgroup)), flush=True)


if __name__ == "__main__":
    main()
