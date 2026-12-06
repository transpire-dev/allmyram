#!/usr/bin/env python3
"""Run a builder container in a job-shaped runsc pod, to try building an image under gVisor.

Spike code for experiment 33. Use it on smaug when you want to ask: can BuildKit
(or buildah) build a Dockerfile inside a gVisor sandbox shaped like an allmyram
job, and with what privileges? It creates one pod named exp33-<name> in
allmyram's own containerd (runsc handler, proxy env as podspec.go gives a job,
the jobs' CNI bridge, memory and CPU limits on the container) with one long-lived container, so
you can `exec` builder commands into it and read the results. It touches only
objects named exp33-*.

    build_image_pod.py up NAME IMAGE [--uid 1000] [--cap CAP ... [--drop-all]] [--ambient-cap CAP ...]
                       [--no-new-privs]
                       [--env K=V ...] [--mem-mib 3072] [--cpus 4] [--mount HOST:CTR]
    build_image_pod.py exec [--timeout 900] NAME -- COMMAND [ARG ...]   # stdout is binary-safe
    build_image_pod.py down NAME
    build_image_pod.py list          # everything named exp33-*, pods, containers

--uid 986 --no-new-privs with no --cap is today's job shape (the runner's uid, all
capabilities dropped). Without --drop-all, --cap adds to the runtime's default set. Needs
passwordless sudo for /home/gavin/allmyram-plan/crictl.
"""

import argparse
import json
import subprocess
import sys
import tempfile
import time

CRICTL = ["sudo", "-n", "/home/gavin/allmyram-plan/crictl", "--runtime-endpoint",
          "unix:///run/allmyram/containerd/containerd.sock", "--image-endpoint",
          "unix:///run/allmyram/containerd/containerd.sock"]
PROXY = "http://10.78.0.1:3128"
MIB = 2**20


def crictl(*args, timeout=None, check=True, text=True):
    r = subprocess.run([*CRICTL, *args], capture_output=True, text=text, timeout=timeout)
    if check and r.returncode != 0:
        sys.exit(f"crictl {' '.join(args[:2])} failed ({r.returncode}): {(r.stderr or r.stdout).strip()[-800:]}")
    return r


def find(kind, name):
    """The id of the pod ('pods') or container ('ps') named exp33-NAME, or None."""
    if kind == "pods":
        out = crictl("pods", "--name", f"^exp33-{name}$", "-q").stdout.split()
    else:
        pod = find("pods", name)
        out = crictl("ps", "-a", "--pod", pod, "-q").stdout.split() if pod else []
    return out[0] if out else None


def up(a):
    pod = f"exp33-{a.name}"
    if find("pods", a.name):
        sys.exit(f"{pod} already exists; run down first")
    proxy = {"HTTP_PROXY": PROXY, "HTTPS_PROXY": PROXY, "http_proxy": PROXY, "https_proxy": PROXY,
             "NO_PROXY": "localhost,127.0.0.1,::1", "HOME": "/tmp"}
    env = {**proxy, **dict(e.split("=", 1) for e in a.env)}
    ns = {"network": 0, "pid": 0, "ipc": 0}  # POD mode, as podspec.go
    sandbox = {
        "metadata": {"name": pod, "uid": pod, "namespace": "exp33"},
        "hostname": pod, "log_directory": "/tmp",
        "linux": {"cgroup_parent": "allmyram-jobs.slice",
                  "security_context": {"namespace_options": ns}},
    }
    sec = {"namespace_options": ns, "run_as_user": {"value": a.uid},
           "run_as_group": {"value": a.uid}, "no_new_privs": a.no_new_privs}
    if a.cap and a.drop_all:
        sec["capabilities"] = {"drop_capabilities": ["ALL"], "add_capabilities": a.cap}
    else:
        sec["capabilities"] = {"add_capabilities": a.cap} if a.cap else {"drop_capabilities": ["ALL"]}
    if a.ambient_cap:
        sec["capabilities"]["add_ambient_capabilities"] = a.ambient_cap
    if a.uid == 0:
        sec.pop("run_as_group")
    container = {
        "metadata": {"name": "main"}, "image": {"image": a.image},
        "command": ["sleep", "infinity"], "log_path": "main.log",
        "envs": [{"key": k, "value": v} for k, v in env.items()],
        "mounts": [{"container_path": m.split(":")[1], "host_path": m.split(":")[0]} for m in a.mount],
        "linux": {"security_context": sec, "resources": {
            "memory_limit_in_bytes": a.mem_mib * MIB, "cpu_period": 100000, "cpu_quota": int(a.cpus * 100000)}},
    }
    crictl("pull", a.image)
    with tempfile.TemporaryDirectory(prefix="exp33-") as d:
        for n, v in (("sandbox", sandbox), ("container", container)):
            open(f"{d}/{n}.json", "w").write(json.dumps(v))
        pid = crictl("runp", "--runtime", "runsc", f"{d}/sandbox.json").stdout.strip()
        try:
            cid = crictl("create", pid, f"{d}/container.json", f"{d}/sandbox.json").stdout.strip()
            crictl("start", cid)
        except SystemExit:
            crictl("stopp", pid, check=False)
            crictl("rmp", "-f", pid, check=False)  # removes its containers too
            raise
    print(f"{pod}: pod {pid[:12]} container {cid[:12]} running")


def exec_(a):
    cid = find("ps", a.name)
    if not cid:
        sys.exit(f"no container for exp33-{a.name}")
    t0 = time.monotonic()
    try:
        # stdout goes straight through (bytes, unbuffered by us), so that an OCI
        # archive can be read out of the container without being held in memory.
        sys.stdout.flush()
        r = subprocess.run([*CRICTL, "exec", "--timeout", str(a.timeout), cid, *a.command],
                           stdout=None, stderr=subprocess.PIPE, timeout=a.timeout + 30)
    except subprocess.TimeoutExpired:
        sys.exit("exec timed out")
    sys.stderr.buffer.write(r.stderr)
    print(f"[exit {r.returncode} after {time.monotonic() - t0:.1f}s]", file=sys.stderr)
    return r.returncode


def down(a):
    cid, pid = find("ps", a.name), find("pods", a.name)
    if cid:
        crictl("stop", "--timeout", "5", cid, check=False)
        crictl("rm", "-f", cid, check=False)
    if pid:
        crictl("stopp", pid, check=False)
        crictl("rmp", "-f", pid, check=False)
    if find("pods", a.name):
        sys.exit(f"exp33-{a.name}: still there after removal; look at `list`")
    print(f"exp33-{a.name}: removed")


def list_(a):
    print(crictl("pods", "--name", "^exp33-").stdout.rstrip())
    for pod in crictl("pods", "--name", "^exp33-", "-q").stdout.split():
        print(crictl("ps", "-a", "--pod", pod).stdout.rstrip())


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    s = p.add_subparsers(dest="cmd", required=True)
    u = s.add_parser("up")
    u.add_argument("name"); u.add_argument("image")
    u.add_argument("--uid", type=int, default=1000)
    u.add_argument("--cap", action="append", default=[])
    u.add_argument("--drop-all", action="store_true", help="with --cap: drop ALL first, so only the --cap ones remain")
    u.add_argument("--ambient-cap", action="append", default=[])
    u.add_argument("--no-new-privs", action="store_true")
    u.add_argument("--env", action="append", default=[])
    u.add_argument("--mount", action="append", default=[])
    u.add_argument("--mem-mib", type=int, default=3072)
    u.add_argument("--cpus", type=float, default=4)
    u.set_defaults(f=up)
    e = s.add_parser("exec")
    e.add_argument("name"); e.add_argument("--timeout", type=int, default=900)
    e.add_argument("command", nargs=argparse.REMAINDER)
    e.set_defaults(f=lambda a: sys.exit(exec_(a)))
    for n, f in (("down", down), ("logs", None)):
        if f:
            x = s.add_parser(n); x.add_argument("name"); x.set_defaults(f=f)
    s.add_parser("list").set_defaults(f=list_)
    a = p.parse_args()
    if a.cmd == "exec" and a.command[:1] == ["--"]:
        a.command = a.command[1:]
    a.f(a)


if __name__ == "__main__":
    main()
