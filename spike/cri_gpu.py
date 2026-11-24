#!/usr/bin/env python3
"""Check whether a CRI pod under gVisor can use the desktop's NVIDIA GPU.

Spike code for experiment 19. For each runtime handler (runc as the control,
then the GPU handlers from install_bazzite_gpu.sh), starts a CRI pod with the
GPU attached through CDI and runs two jobs in a CUDA sample image:
`nvidia-smi`, then the image's own vectorAdd. Prints one JSON line per job
with the exit code, reason, time and the tail of the output.

    cri_gpu.py [--handlers runc,runsc-gpu-auto,runsc-gpu-pinned] [--runs 1]

Run on the Bazzite desktop. Needs passwordless sudo for crictl.
"""

import argparse
import json
import pathlib
import subprocess
import tempfile
import time

# The sample gVisor's GPU guide uses. Its default command runs vectorAdd.
IMAGE = "nvcr.io/nvidia/k8s/cuda-sample:vectoradd-cuda11.7.1-ubi8"
GPU = "nvidia.com/gpu=all"
JOBS = {"nvidia-smi": ["nvidia-smi"], "vectoradd": None}
TIMEOUT_S = 120


def crictl(*args: str) -> str:
    r = subprocess.run(["sudo", "-n", "crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-800:]}")
    return r.stdout.strip()


def write_json(directory: pathlib.Path, name: str, data: dict) -> str:
    path = directory / name
    path.write_text(json.dumps(data))
    return str(path)


def one_job(handler: str, job: str) -> dict:
    result = {"handler": handler, "job": job}
    with tempfile.TemporaryDirectory(prefix="allmyram-exp19-") as tmp:
        d = pathlib.Path(tmp)
        uid = f"exp19-{handler}-{job}-{time.monotonic_ns()}"
        pod_json = write_json(d, "pod.json", {
            "metadata": {"name": uid, "namespace": "allmyram", "uid": uid, "attempt": 1},
            "log_directory": f"/tmp/allmyram-exp19/{uid}",
            "linux": {},
        })
        ctr_cfg = {
            "metadata": {"name": "job"},
            "image": {"image": IMAGE},
            "log_path": "job.log",
            "CDI_devices": [{"name": GPU}],
        }
        if JOBS[job] is not None:
            ctr_cfg["command"] = JOBS[job]
        ctr_json = write_json(d, "ctr.json", ctr_cfg)
        t0 = time.monotonic()
        try:
            pod = crictl("runp", "--runtime", handler, pod_json)
        except RuntimeError as e:
            # A sandbox that refuses the driver fails here, before any container.
            return result | {"stage": "runp", "error": str(e), "seconds": round(time.monotonic() - t0, 2)}
        try:
            try:
                cid = crictl("create", pod, ctr_json, pod_json)
                crictl("start", cid)
            except RuntimeError as e:
                return result | {"stage": "create/start", "error": str(e), "seconds": round(time.monotonic() - t0, 2)}
            while True:
                status = json.loads(crictl("inspect", cid))["status"]
                if status["state"] == "CONTAINER_EXITED":
                    break
                if time.monotonic() - t0 > TIMEOUT_S:
                    return result | {"stage": "run", "error": f"still running after {TIMEOUT_S} s"}
                time.sleep(0.2)
            logs = subprocess.run(["sudo", "-n", "crictl", "logs", cid], capture_output=True, text=True)
            return result | {
                "stage": "exited",
                "exit": status["exitCode"],
                "reason": status.get("reason"),
                "seconds": round(time.monotonic() - t0, 2),
                "output": (logs.stdout + logs.stderr).strip()[-600:],
            }
        finally:
            subprocess.run(["sudo", "-n", "crictl", "stopp", pod], capture_output=True)
            subprocess.run(["sudo", "-n", "crictl", "rmp", pod], capture_output=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--handlers", default="runc,runsc-gpu-auto,runsc-gpu-pinned",
                        help="comma-separated CRI runtime handlers to try, in order")
    parser.add_argument("--runs", type=int, default=1)
    args = parser.parse_args()
    crictl("pull", IMAGE)
    for _ in range(args.runs):
        for handler in args.handlers.split(","):
            for job in JOBS:
                print(json.dumps(one_job(handler, job)), flush=True)


if __name__ == "__main__":
    main()
