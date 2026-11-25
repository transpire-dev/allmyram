#!/usr/bin/env python3
"""Measure what a Lima VM holds in the Mac's memory, and where it goes inside.

Spike code for experiment 23. The host footprint is `footprint <pid>` of the
instance's Virtualization.framework process, as #17, #18 and #22 read it.
Works on an instance that already exists, in the LIMA_HOME taken from the
environment (never ~/.lima). Subcommands, each printing JSON lines:

  idle     start the stopped instance, then read its footprint --at seconds
           (or --every S up to --until T) after `limactl start` returned (the
           VM ready). With --from-process the seconds count from the VM
           process's appearance instead, to follow the boot itself. With
           --no-ready (an image Lima can never reach, such as the floor image)
           the seconds count from the VM process too, and the instance is
           force-stopped afterwards.
  inside   in the running VM: /proc/meminfo, the kernel's boot memory lines,
           the LSMs and SELinux state, and each cgroup's memory
           (memory.current with its anon, file and kernel parts, and
           memory.peak). The script is PROBE below.
  probe    print a script running PROBE after --delay seconds with its output
           on the virtio console, which Lima logs to serialv.log: for an image
           Lima can't reach. spike/floor_probe.sh installs it in the floor
           image as /etc/amr-probe.sh, run by amr-probe.service.
  serial   parse the probe's output out of an instance's serialv.log.
  trace    summarise `idle` output files: the footprint over the boot.
  summary  a markdown table comparing runs (PREFIX-boot<N>.jsonl with
           PREFIX-inside<N>.jsonl, --at's first value as the footprint time).
  describe in the running VM, or on an image's root mounted at --root: the
           kernel package, its config file, and the initramfs (compressed
           size, unpacked size, files, kernel modules). Unpacks into /var/tmp.

    LIMA_HOME=/private/tmp/claude-501/v23c python3 spike/lima_footprint.py \\
        idle --instance debian --from-process --every 0.5 --until 90
    LIMA_HOME=/private/tmp/claude-501/v23c python3 spike/lima_footprint.py \\
        inside --instance debian
    LIMA_HOME=/private/tmp/claude-501/v23c python3 spike/lima_footprint.py \\
        serial --instance floor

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
BEGIN, END = "=== amr-probe begin", "=== amr-probe end"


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


def sample_times(args: argparse.Namespace) -> list[float]:
    if args.every:
        n = int(args.until / args.every)
        return [round(args.every * i, 2) for i in range(1, n + 1)]
    return args.at


def idle(args: argparse.Namespace) -> None:
    status = run("limactl", "list", "--format", "{{.Status}}", args.instance).stdout.strip()
    if status != "Stopped":
        raise SystemExit(f"{args.instance} is {status}; idle starts it, so stop it first")
    t_cmd = time.monotonic()
    proc = subprocess.Popen(["limactl", "start", "--tty=false", args.instance],
                            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        if args.no_ready or args.from_process:
            pid = None
            while pid is None and time.monotonic() - t_cmd < 60:
                time.sleep(0.1)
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
        for at in sample_times(args):
            time.sleep(max(0.0, t0 + at - time.monotonic()))
            if args.from_process and proc.poll() is not None and not hasattr(proc, "reported"):
                proc.reported = True
                emit(limactl_start_returned_s=round(time.monotonic() - t0, 1), exit=proc.returncode)
            emit(after_s=at, footprint_mb=footprint_mb(pid))
        if args.from_process and not args.no_ready:
            _, err = proc.communicate(timeout=300)
            if proc.returncode != 0:
                raise SystemExit(f"limactl start: exit {proc.returncode}\n{err[-1500:]}")
    finally:
        if args.no_ready:
            proc.kill()
            run("limactl", "stop", "--force", args.instance, check=False)


# Bash, cat and grep only (the floor image has no awk), so the same script
# runs over SSH and from a unit in an image Lima can't reach.
PROBE = r"""
echo '=== amr-probe begin'
echo '--- meminfo'
cat /proc/meminfo
echo '--- dmesg'
dmesg | grep -E 'Memory: |mem auto-init|Freeing initrd|Freeing unused kernel|software IO TLB|crashkernel|cma: |percpu: Embedded|Dentry cache|Inode-cache|SELinux: ' || true
echo '--- cmdline'
cat /proc/cmdline
echo '--- facts'
echo "kernel $(uname -r)"
echo "lsm $(cat /sys/kernel/security/lsm 2>/dev/null)"
echo "selinux_enforce $(cat /sys/fs/selinux/enforce 2>/dev/null || echo absent)"
echo "modules_loaded $(wc -l < /proc/modules)"
echo "uptime $(cat /proc/uptime)"
echo '--- cgroups'
cd /sys/fs/cgroup
grep -H -E '^(anon|file|kernel|shmem) ' */memory.stat */*/memory.stat 2>/dev/null
grep -H . */memory.current */*/memory.current */memory.peak */*/memory.peak 2>/dev/null
echo '=== amr-probe end'
"""


# With `probe --diag`: after the probe, which files hold the most page cache
# and what PID 1 maps. It walks /usr, /etc and /var, so it runs last. Under
# composefs, fincore through /usr reports nothing: the cache belongs to the
# objects in /sysroot/ostree/repo/objects (named by hash; match them by size).
DIAG = r"""echo '=== diag begin'
echo '--- pid1'
cat /proc/1/smaps_rollup
echo '--- fincore'
find /usr /etc /var $(test -d /sysroot/ostree/repo/objects && echo /sysroot/ostree/repo/objects) -xdev -type f -size +256k -print0 2>/dev/null | xargs -0 fincore -b -n -o RES,SIZE,FILE 2>/dev/null | sort -rn | head -40
echo '--- cached bytes by top directory'
for d in /usr /etc /var $(test -d /sysroot/ostree/repo/objects && echo /sysroot/ostree/repo/objects); do t=0; while read -r r; do t=$((t + r)); done < <(find $d -xdev -type f -print0 2>/dev/null | xargs -0 fincore -b -n -o RES 2>/dev/null); echo "$d $t"; done
echo '=== diag end'
"""


def parse_probe(text: str, top: int) -> None:
    text = text.replace("\r", "")
    if BEGIN not in text or END not in text:
        raise SystemExit("no complete probe output found")
    body = text.rsplit(BEGIN, 1)[1].split(END, 1)[0]
    sections: dict[str, list[str]] = {}
    current = None
    for line in body.splitlines():
        if line.startswith("--- "):
            current = line[4:].strip()
            sections[current] = []
        elif current and line.strip():
            sections[current].append(line)
    meminfo = {}
    for line in sections["meminfo"]:
        m = re.match(r"^([\w()]+):\s+(\d+)", line)
        if m:
            meminfo[m.group(1)] = int(m.group(2)) // 1024  # kB to MiB
    emit(meminfo_mib=meminfo)
    emit(guest_used_mib=meminfo["MemTotal"] - meminfo["MemFree"],
         cache_mib=meminfo["Cached"] + meminfo.get("Buffers", 0),
         anon_mib=meminfo["AnonPages"], slab_mib=meminfo["Slab"],
         memtotal_mib=meminfo["MemTotal"], outside_memtotal_mib=8192 - meminfo["MemTotal"])
    emit(dmesg=sections.get("dmesg", []), cmdline=" ".join(sections.get("cmdline", [])))
    emit(facts=dict(line.split(" ", 1) if " " in line else (line, "") for line in sections.get("facts", [])))
    groups: dict[str, dict[str, float]] = {}
    for line in sections.get("cgroups", []):
        m = re.match(r"^(.+)/memory\.(stat|current|peak):(\S+)(?: (\d+))?$", line)
        if not m:
            continue
        path, kind, key, val = m.groups()
        g = groups.setdefault(path, {})
        if kind == "stat":
            g[key] = int(val)
        elif key.isdigit():
            g[kind] = int(key)
    units = []
    for path, g in groups.items():
        if "current" not in g:
            continue
        mib = lambda k: round(g.get(k, 0) / 2**20, 1)  # noqa: E731
        units.append({"cgroup": path, "mib": mib("current"), "anon_mib": mib("anon"),
                      "file_mib": mib("file"), "kernel_mib": mib("kernel"),
                      "shmem_mib": mib("shmem"), "peak_mib": mib("peak")})
    units.sort(key=lambda u: -u["mib"])
    for u in units[:top]:
        emit(**u)


def inside(args: argparse.Namespace) -> None:
    out = run("limactl", "shell", args.instance, "sudo", "bash", "-c", PROBE).stdout
    parse_probe(out, args.top)


def serial(args: argparse.Namespace) -> None:
    log = pathlib.Path(os.environ["LIMA_HOME"]) / args.instance / "serialv.log"
    parse_probe(log.read_text(errors="replace"), args.top)


# Static facts about the kernel and its initramfs. ROOT is "" for the running
# VM, or an image's root mounted elsewhere (then KVER and INITRAMFS name the
# image's kernel and the initramfs its boot entry loads).
DESCRIBE = r"""
set -e
R=${ROOT:-}
KVER=${KVER:-$(uname -r)}
if [ -z "$INITRAMFS" ]; then
  for f in /boot/initrd.img-$KVER /boot/initramfs-$KVER.img; do [ -e "$f" ] && INITRAMFS=$f; done
fi
echo "kernel $KVER"
if [ -e "$R/usr/lib/sysimage/rpm" ] || [ -e "$R/var/lib/rpm" ]; then
  echo "kernel_package $(rpm --root=${R:-/} -qf /usr/lib/modules/$KVER/vmlinuz)"
else
  echo "kernel_package $(dpkg-query -S /boot/vmlinuz-$KVER | cut -d: -f1) $(dpkg-query -W -f='${Version}' $(dpkg-query -S /boot/vmlinuz-$KVER | cut -d: -f1))"
fi
CONFIG=$R/boot/config-$KVER
[ -e "$CONFIG" ] || CONFIG=$R/usr/lib/modules/$KVER/config
echo "config_file $CONFIG"
echo "config_builtin $(grep -c '=y$' $CONFIG)"
echo "config_modules $(grep -c '=m$' $CONFIG)"
echo "modules_shipped $(find $R/usr/lib/modules/$KVER -name '*.ko*' | wc -l)"
echo "initramfs $INITRAMFS $(stat -c %s $INITRAMFS)"
D=$(mktemp -d /var/tmp/amr-initramfs.XXXXXX)
if command -v unmkinitramfs >/dev/null; then
  unmkinitramfs $INITRAMFS $D
else
  (cd $D && /usr/lib/dracut/skipcpio $INITRAMFS | zstd -dc | cpio -idm --quiet)
fi
echo "initramfs_unpacked_bytes $(du -sb $D | cut -f1)"
echo "initramfs_files $(find $D -type f | wc -l)"
echo "initramfs_modules $(find $D -name '*.ko*' | wc -l)"
rm -rf $D
echo "=== config"
cat $CONFIG
"""


def describe(args: argparse.Namespace) -> None:
    env = f"ROOT={args.root} KVER={args.kver} INITRAMFS={args.initramfs} "
    out = run("limactl", "shell", args.instance, "sudo", "env", *env.split(),
              "bash", "-c", DESCRIBE).stdout
    facts, config = out.split("=== config\n", 1)
    if args.save_config:
        pathlib.Path(args.save_config).write_text(config)
    emit(facts=dict(line.split(" ", 1) for line in facts.splitlines() if " " in line))


def trace(args: argparse.Namespace) -> None:
    """One line per `idle` output file: the footprint each time it changed by
    at least --step MB, as seconds:MB."""
    for path in args.files:
        rows = [json.loads(line) for line in open(path)]
        points, last = [], None
        for r in rows:
            mb = r.get("footprint_mb")
            if mb is None or "after_s" not in r:
                continue
            if last is None or abs(mb - last) >= args.step:
                points.append(f"{r['after_s']:g}:{mb:g}")
                last = mb
        final = next((r["footprint_mb"] for r in reversed(rows) if r.get("footprint_mb")), None)
        print(f"{pathlib.Path(path).stem}: {' '.join(points)} (last {final:g})")


SUMMARY_LINES = ["MemTotal", "MemFree", "Cached", "Buffers", "Shmem", "AnonPages", "Slab",
                 "SReclaimable", "SUnreclaim", "KernelStack", "PageTables", "Percpu",
                 "VmallocUsed", "CmaFree"]


def summary(args: argparse.Namespace) -> None:
    """For each PREFIX, the runs PREFIX-boot<N>.jsonl with PREFIX-inside<N>.jsonl
    (N from --boots): min–max of the footprint at --at seconds, the guest's
    lines, and what the guest can't see (footprint − (MemTotal − MemFree) −
    memory outside MemTotal, in MB)."""
    def rng(vals: list[float]) -> str:
        lo, hi = min(vals), max(vals)
        return f"{lo:g}" if lo == hi else f"{lo:g}–{hi:g}"

    rows: dict[str, list[str]] = {}
    for prefix in args.files:
        cols: dict[str, list[float]] = {}
        for n in args.boots:
            boot = [json.loads(line) for line in open(f"{prefix}-boot{n}.jsonl")]
            fp = next(r["footprint_mb"] for r in boot if r.get("after_s") == args.at[0])
            inside = [json.loads(line) for line in open(f"{prefix}-inside{n}.jsonl")]
            mi = inside[0]["meminfo_mib"]
            used, outside = mi["MemTotal"] - mi["MemFree"], 8192 - mi["MemTotal"]
            vals = {"footprint MB": fp, "outside MemTotal MiB": outside, "guest used MiB": used,
                    **{f"{k} MiB": mi.get(k, 0) for k in SUMMARY_LINES},
                    "unseen MB": round(fp - (used + outside) * 1.048576)}
            for k, v in vals.items():
                cols.setdefault(k, []).append(v)
        for k, v in cols.items():
            rows.setdefault(k, []).append(rng(v))
    names = [pathlib.Path(p).name for p in args.files]
    print("| | " + " | ".join(names) + " |")
    print("|---|" + "---|" * len(names))
    for k, v in rows.items():
        print(f"| {k} | " + " | ".join(v) + " |")


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("what", choices=["idle", "inside", "probe", "serial", "describe", "trace", "summary"])
    ap.add_argument("files", nargs="*", help="trace: idle output files; summary: run prefixes")
    ap.add_argument("--boots", nargs="+", default=["1", "2", "3"], help="summary: boot numbers (default 1 2 3)")
    ap.add_argument("--step", type=float, default=20, help="trace: smallest change to show, MB (default 20)")
    ap.add_argument("--instance")
    ap.add_argument("--at", type=float, nargs="+", default=[30, 60, 90],
                    help="idle: seconds after the reference to read the footprint (default 30 60 90)")
    ap.add_argument("--every", type=float, help="idle: read the footprint every this many seconds")
    ap.add_argument("--until", type=float, default=90, help="idle: with --every, stop after this many seconds")
    ap.add_argument("--from-process", action="store_true",
                    help="idle: count from the VM process's appearance (follows the boot), still wait for Lima")
    ap.add_argument("--no-ready", action="store_true",
                    help="idle: don't wait for Lima to call the VM ready; count from the VM process")
    ap.add_argument("--top", type=int, default=25, help="inside, serial: how many cgroups to list")
    ap.add_argument("--delay", type=float, default=95,
                    help="probe: seconds after the unit starts to wait before probing (default 95)")
    ap.add_argument("--diag", action="store_true", help="probe: also list the files holding the most page cache")
    ap.add_argument("--root", default="", help="describe: an image's root mounted in the VM")
    ap.add_argument("--kver", default="", help="describe: the image's kernel version (with --root)")
    ap.add_argument("--initramfs", default="", help="describe: the initramfs to unpack (with --root)")
    ap.add_argument("--save-config", help="describe: write the kernel config here (on the Mac)")
    args = ap.parse_args()
    if args.what in ("trace", "summary"):
        {"trace": trace, "summary": summary}[args.what](args)
        return
    if args.what == "probe":
        print("#!/usr/bin/bash\n# Experiment 23's memory probe: let the boot settle, then write the\n"
              "# probe's output to the virtio console (Lima's serialv.log).\n"
              f"sleep {args.delay:g}\nexec >/dev/hvc0 2>&1{PROBE}", end="")
        if args.diag:
            print(DIAG, end="")
        return
    if not args.instance:
        sys.exit("--instance is required")
    if "LIMA_HOME" not in os.environ or os.environ["LIMA_HOME"].rstrip("/") == os.path.expanduser("~/.lima"):
        sys.exit("set LIMA_HOME to a scratch directory")
    {"idle": idle, "inside": inside, "serial": serial, "describe": describe}[args.what](args)


if __name__ == "__main__":
    main()
