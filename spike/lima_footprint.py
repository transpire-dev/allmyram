#!/usr/bin/env python3
"""Measure what a Lima VM holds in the Mac's memory, and where it goes inside.

Spike code for experiment 23. The host footprint is `footprint <pid>` of the
instance's Virtualization.framework process, as #17, #18 and #22 read it.
Works on an instance that already exists, in the LIMA_HOME taken from the
environment (never ~/.lima). Subcommands, each printing JSON lines:

  idle     start the stopped instance, then read its footprint --at seconds
           after `limactl start` returned (the VM ready). With --no-ready
           (an image Lima can never reach, such as the floor image) the
           seconds count from the VM process's appearance instead, and the
           instance is force-stopped afterwards.
  inside   in the running VM: /proc/meminfo, the kernel's boot memory line
           and memory auto-init, and each systemd unit's memory (cgroup
           memory.current with its anon and file parts)

    LIMA_HOME=/private/tmp/claude-501/v23 python3 spike/lima_footprint.py \\
        idle --instance x23
    LIMA_HOME=/private/tmp/claude-501/v23 python3 spike/lima_footprint.py \\
        inside --instance x23

Run on the Mac, as the user.
"""

import argparse
import json
import os
import pathlib
import re
import subprocess
import sys
import time

VM_PROCESS = "com.apple.Virtualization.VirtualMachine"


def run(*args: str, check: bool = True) -> subprocess.CompletedProcess:
    r = subprocess.run(args, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise SystemExit(f"{' '.join(args)}: exit {r.returncode}\n{r.stderr[-1500:]}")
    return r


def emit(**kw) -> None:
    print(json.dumps(kw), flush=True)


def started(pid: str) -> float:
    out = run("ps", "-o", "lstart=", "-p", pid, check=False).stdout.strip()
    return time.mktime(time.strptime(out, "%a %b %d %H:%M:%S %Y")) if out else 0.0


def vm_pid(instance: str) -> str | None:
    """The instance's Virtualization.framework process: launchd starts it,
    so it is the first VM process started no earlier than the host agent."""
    home = pathlib.Path(os.environ["LIMA_HOME"])
    try:
        agent = (home / instance / "vz.pid").read_text().strip()
    except OSError:
        return None
    t0 = started(agent)
    if not t0:
        return None
    pids = run("pgrep", "-f", VM_PROCESS, check=False).stdout.split()
    after = sorted((started(p) - t0, p) for p in pids if started(p) >= t0)
    return after[0][1] if after else None


def footprint_mb(pid: str) -> float | None:
    m = re.search(r"Footprint: ([\d.]+) (KB|MB|GB)", run("footprint", pid, check=False).stdout)
    if not m:
        return None
    return round(float(m.group(1)) * {"KB": 1 / 1024, "MB": 1, "GB": 1024}[m.group(2)], 1)


def idle(args: argparse.Namespace) -> None:
    status = run("limactl", "list", "--format", "{{.Status}}", args.instance).stdout.strip()
    if status != "Stopped":
        raise SystemExit(f"{args.instance} is {status}; idle starts it, so stop it first")
    t_cmd = time.monotonic()
    proc = subprocess.Popen(["limactl", "start", "--tty=false", args.instance],
                            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        if args.no_ready:
            pid = None
            while pid is None and time.monotonic() - t_cmd < 60:
                time.sleep(0.2)
                pid = vm_pid(args.instance)
            if pid is None:
                raise SystemExit("no VM process appeared within 60 s")
            t0 = time.monotonic()
            ref = "VM process appeared"
        else:
            _, err = proc.communicate(timeout=300)
            if proc.returncode != 0:
                raise SystemExit(f"limactl start: exit {proc.returncode}\n{err[-1500:]}")
            t0 = time.monotonic()
            pid = vm_pid(args.instance)
            ref = "limactl start returned"
        emit(instance=args.instance, ref=ref, ref_after_start_s=round(t0 - t_cmd, 2), vm_pid=pid)
        for at in args.at:
            time.sleep(max(0.0, t0 + at - time.monotonic()))
            emit(after_s=at, footprint_mb=footprint_mb(pid))
    finally:
        if args.no_ready:
            proc.kill()
            run("limactl", "stop", "--force", args.instance, check=False)


INSIDE = r"""
cat /proc/meminfo
echo '--- dmesg'
dmesg | grep -E 'Memory: |mem auto-init|Freeing initrd|Freeing unused kernel' || true
echo '--- cmdline'
cat /proc/cmdline
echo '--- units'
cd /sys/fs/cgroup
for f in */memory.current */*/memory.current; do
  d=${f%/memory.current}
  anon=$(awk '$1 == "anon" {print $2}' "$d/memory.stat")
  file=$(awk '$1 == "file" {print $2}' "$d/memory.stat")
  kernel=$(awk '$1 == "kernel" {print $2}' "$d/memory.stat")
  echo "$d $(cat "$f") $anon $file $kernel"
done
"""


def inside(args: argparse.Namespace) -> None:
    out = run("limactl", "shell", args.instance, "sudo", "bash", "-c", INSIDE).stdout
    meminfo_txt, rest = out.split("--- dmesg\n", 1)
    dmesg, rest = rest.split("--- cmdline\n", 1)
    cmdline, units_txt = rest.split("--- units\n", 1)
    meminfo = {}
    for line in meminfo_txt.splitlines():
        k, v = line.split(":", 1)
        meminfo[k] = int(v.split()[0]) // 1024  # kB to MiB
    emit(meminfo_mib=meminfo)
    emit(guest_used_mib=meminfo["MemTotal"] - meminfo["MemFree"],
         cache_mib=meminfo["Cached"] + meminfo.get("Buffers", 0),
         anon_mib=meminfo["AnonPages"], slab_mib=meminfo["Slab"],
         memtotal_mib=meminfo["MemTotal"])
    emit(dmesg=dmesg.strip().splitlines(), cmdline=cmdline.strip())
    units = []
    for line in units_txt.splitlines():
        parts = line.split()
        if len(parts) != 5:
            continue
        path, cur, anon, file, kernel = parts
        units.append({"cgroup": path, "mib": round(int(cur) / 2**20, 1),
                      "anon_mib": round(int(anon or 0) / 2**20, 1),
                      "file_mib": round(int(file or 0) / 2**20, 1),
                      "kernel_mib": round(int(kernel or 0) / 2**20, 1)})
    units.sort(key=lambda u: -u["mib"])
    for u in units[:args.top]:
        emit(**u)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("what", choices=["idle", "inside"])
    ap.add_argument("--instance", required=True)
    ap.add_argument("--at", type=float, nargs="+", default=[30, 60, 90],
                    help="idle: seconds after the reference to read the footprint (default 30 60 90)")
    ap.add_argument("--no-ready", action="store_true",
                    help="idle: don't wait for Lima to call the VM ready; count from the VM process")
    ap.add_argument("--top", type=int, default=25, help="inside: how many cgroups to list")
    args = ap.parse_args()
    if "LIMA_HOME" not in os.environ or os.environ["LIMA_HOME"].rstrip("/") == os.path.expanduser("~/.lima"):
        sys.exit("set LIMA_HOME to a scratch directory")
    {"idle": idle, "inside": inside}[args.what](args)


if __name__ == "__main__":
    main()
