#!/usr/bin/env python3
"""Make job-shaped runsc pods on smaug and write known amounts into them, for experiment 34.

Use it on smaug when you want to ask: where do a job's writes outside its workspace
and pads land (memory or disk), and which host-visible figure (crictl stats, the
snapshot, the cgroup) tracks them? It creates pods named exp34-<name> in allmyram's
own containerd, shaped as internal/warden/podspec.go shapes a job's main container
(handler runsc, pod-mode namespaces, all capabilities dropped, no_new_privs, the
runner's uid, HOME=/tmp, proxy variables, memory and CPU limits on the container),
with one `sleep infinity` container, so you can exec writers and probes into it.
It touches only objects named exp34-*.

    discarded_writes_pod.py up NAME [--image IMG (default alpine:3.22)] [--uid 986] [--mem-mib 2048] [--cpus 2] [--mount HOST:CTR]
                            [--sh SCRIPT]   # run `sh -c SCRIPT` as the container's command instead of sleeping forever
                            [--sidecar]     # add a second container, svc, that sleeps (a job's service)
                            [--ro-mount HOST:CTR]  # a read-only bind mount
    discarded_writes_pod.py exec [--timeout 300] NAME -- COMMAND [ARG ...]
    discarded_writes_pod.py stats NAME      # crictl stats for NAME's container, one line
    discarded_writes_pod.py inspect NAME    # pod and container ids, sandbox pid, cgroup path
    discarded_writes_pod.py down NAME
    discarded_writes_pod.py list            # everything named exp34-*
    discarded_writes_pod.py cleanup         # down every exp34-* pod

Needs passwordless sudo for /home/gavin/allmyram-plan/crictl. `up` runs `crictl pull`
of the image first; with the default image already present that changes nothing.
"""

import argparse
import json
import re
import subprocess
import sys
import tempfile
import time

CRICTL = ["sudo", "-n", "/home/gavin/allmyram-plan/crictl", "--runtime-endpoint",
          "unix:///run/allmyram/containerd/containerd.sock"]
PROXY = "http://10.78.0.1:3128"
MIB = 2**20


def crictl(*args, timeout=None, check=True):
    r = subprocess.run([*CRICTL, *args], capture_output=True, text=True, timeout=timeout)
    if check and r.returncode != 0:
        sys.exit(f"crictl {' '.join(args[:2])} failed ({r.returncode}): {(r.stderr or r.stdout).strip()[-800:]}")
    return r


def find(kind, name):
    """The id of the pod ('pods') or container ('ps') named exp34-NAME, or None."""
    if not re.fullmatch(r"[a-z0-9]+", name):
        sys.exit(f"NAME must be lowercase letters and digits, got {name!r}")
    if kind == "pods":
        out = crictl("pods", "--name", f"^exp34-{name}$", "-q").stdout.split()
    else:
        pod = find("pods", name)
        out = crictl("ps", "-a", "--pod", pod, "--name", "^main$", "-q").stdout.split() if pod else []
    return out[0] if out else None


def up(a):
    pod = f"exp34-{a.name}"
    if find("pods", a.name):
        sys.exit(f"{pod} already exists; run down first")
    env = {"HTTP_PROXY": PROXY, "HTTPS_PROXY": PROXY, "NO_PROXY": "localhost,127.0.0.1,::1", "HOME": "/tmp"}
    ns = {"network": 0, "pid": 0, "ipc": 0}  # POD mode, as podspec.go
    sandbox = {
        "metadata": {"name": pod, "uid": pod, "namespace": "exp34"},
        "hostname": pod, "log_directory": "/tmp",
        "linux": {"cgroup_parent": "allmyram-jobs.slice", "security_context": {"namespace_options": ns}},
    }
    container = {
        "metadata": {"name": "main"}, "image": {"image": a.image},
        "command": ["sh", "-c", a.sh] if a.sh else ["sleep", "infinity"], "log_path": "main.log",
        "envs": [{"key": k, "value": v} for k, v in env.items()],
        "mounts": [{"container_path": m.split(":")[1], "host_path": m.split(":")[0]} for m in a.mount]
                  + [{"container_path": m.split(":")[1], "host_path": m.split(":")[0], "readonly": True}
                     for m in a.ro_mount],
        "linux": {"security_context": {
            "namespace_options": ns, "run_as_user": {"value": a.uid}, "run_as_group": {"value": a.uid},
            "no_new_privs": True, "capabilities": {"drop_capabilities": ["ALL"]}},
            "resources": {"memory_limit_in_bytes": a.mem_mib * MIB, "cpu_period": 100000,
                          "cpu_quota": int(a.cpus * 100000)}},
    }
    # CreateContainer answered "failed to resolve image" for an image that
    # `crictl images` listed, until a pull: a pull of an up-to-date image changes nothing.
    crictl("pull", a.image)
    with tempfile.TemporaryDirectory(prefix="exp34-") as d:
        for n, v in (("sandbox", sandbox), ("container", container)):
            open(f"{d}/{n}.json", "w").write(json.dumps(v))
        pid = crictl("runp", "--runtime", "runsc", f"{d}/sandbox.json").stdout.strip()
        try:
            cid = crictl("create", pid, f"{d}/container.json", f"{d}/sandbox.json").stdout.strip()
            crictl("start", cid)
            if a.sidecar:
                svc = {**container, "metadata": {"name": "svc"}, "command": ["sleep", "infinity"],
                       "log_path": "svc.log", "mounts": []}
                open(f"{d}/svc.json", "w").write(json.dumps(svc))
                crictl("start", crictl("create", pid, f"{d}/svc.json", f"{d}/sandbox.json").stdout.strip())
        except SystemExit:
            crictl("stopp", pid, check=False)
            crictl("rmp", "-f", pid, check=False)
            raise
    print(f"{pod}: pod {pid} container {cid} running")


def exec_(a):
    cid = find("ps", a.name)
    if not cid:
        sys.exit(f"no container for exp34-{a.name}")
    t0 = time.monotonic()
    sys.stdout.flush()
    r = subprocess.run([*CRICTL, "exec", "--timeout", str(a.timeout), cid, *a.command],
                       stderr=subprocess.PIPE, timeout=a.timeout + 30)
    sys.stderr.buffer.write(r.stderr)
    print(f"[exit {r.returncode} after {time.monotonic() - t0:.1f}s]", file=sys.stderr)
    return r.returncode


def stats(a):
    cid = find("ps", a.name)
    if not cid:
        sys.exit(f"no container for exp34-{a.name}")
    print(crictl("stats", "-o", "json", "--id", cid).stdout)


def inspect(a):
    cid, pid = find("ps", a.name), find("pods", a.name)
    print(f"pod {pid}\ncontainer {cid}")
    p = json.loads(crictl("inspectp", pid).stdout)
    print("sandbox pid", p["info"]["pid"], "cgroupsPath", p["info"]["runtimeSpec"].get("linux", {}).get("cgroupsPath"))


def down(a):
    cid, pid = find("ps", a.name), find("pods", a.name)
    if cid:
        crictl("stop", "--timeout", "5", cid, check=False)
        crictl("rm", "-f", cid, check=False)
    if pid:
        crictl("stopp", pid, check=False)
        crictl("rmp", "-f", pid, check=False)
    if find("pods", a.name):
        sys.exit(f"exp34-{a.name}: still there after removal; look at `list`")
    print(f"exp34-{a.name}: removed")


def list_(_):
    print(crictl("pods", "--name", "^exp34-").stdout.rstrip())
    for pod in crictl("pods", "--name", "^exp34-", "-q").stdout.split():
        print(crictl("ps", "-a", "--pod", pod).stdout.rstrip())


def cleanup(_):
    for pod in crictl("pods", "--name", "^exp34-", "-q").stdout.split():
        for c in crictl("ps", "-a", "--pod", pod, "-q").stdout.split():
            crictl("stop", "--timeout", "5", c, check=False)
            crictl("rm", "-f", c, check=False)
        crictl("stopp", pod, check=False)
        crictl("rmp", "-f", pod, check=False)
    list_(None)


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    s = p.add_subparsers(dest="cmd", required=True)
    u = s.add_parser("up")
    u.add_argument("name")
    u.add_argument("--image", default="docker.io/library/alpine:3.22")
    u.add_argument("--uid", type=int, default=986)
    u.add_argument("--mount", action="append", default=[])
    u.add_argument("--sh", default="")
    u.add_argument("--sidecar", action="store_true")
    u.add_argument("--ro-mount", action="append", default=[])
    u.add_argument("--mem-mib", type=int, default=2048)
    u.add_argument("--cpus", type=float, default=2)
    u.set_defaults(f=up)
    e = s.add_parser("exec")
    e.add_argument("name")
    e.add_argument("--timeout", type=int, default=300)
    e.add_argument("command", nargs=argparse.REMAINDER)
    e.set_defaults(f=lambda a: sys.exit(exec_(a)))
    for n, f in (("stats", stats), ("inspect", inspect), ("down", down)):
        x = s.add_parser(n)
        x.add_argument("name")
        x.set_defaults(f=f)
    s.add_parser("list").set_defaults(f=list_)
    s.add_parser("cleanup").set_defaults(f=cleanup)
    a = p.parse_args()
    if a.cmd == "exec" and a.command[:1] == ["--"]:
        a.command = a.command[1:]
    a.f(a)


if __name__ == "__main__":
    main()
