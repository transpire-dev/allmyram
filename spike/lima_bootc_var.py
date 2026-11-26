#!/usr/bin/env python3
"""Check and time experiment 22's bootc VM, and throw away its /var disk.

Spike code for experiment 22. Works on the Lima instance from
spike/lima_bootc.yaml (default x22, LIMA_HOME from the environment, never
~/.lima), whose /var is the Lima disk <instance>-var. Subcommands, each
printing JSON lines:

  check      the VM as it is: SELinux mode, the root and /var mounts, the
             units, the share written from the VM, then one job through the
             warden's forwarded socket on the Mac (an alpine container in
             gVisor that writes into its workspace)
  warm       stop, start, then the warden job; timed (#17's cycle)
  blank-var  stop, delete and recreate the /var disk, start, then the
             warden job (its image pulled again); timed
  fresh      delete the instance and its /var disk, create both from the
             template, start, then the warden job; timed
  kill       (with --kill-after-boot S: first restart the VM and wait S
             seconds) start a warden job that sleeps, kill -9 the VM's process,
             unlock, delete and recreate the /var disk, start, then check
             the root and run the next job

    LIMA_HOME=/private/tmp/claude-501/v22 python3 spike/lima_bootc_var.py \\
        --image /private/tmp/claude-501/v22out/allmyram-vm.raw \\
        --share /private/tmp/claude-501/v22share kill

Run on the Mac, as the user.
"""

import argparse
import json
import os
import pathlib
import secrets
import signal
import socket
import subprocess
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent
VM_PROCESS = "com.apple.Virtualization.VirtualMachine"
UNITS = ["containerd", "allmyram-egress", "allmyram-warden", "allmyram-proxy", "cloud-final"]
IMAGE = "docker.io/library/alpine:3.20"


def run(*args: str, check: bool = True) -> subprocess.CompletedProcess:
    r = subprocess.run(args, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise SystemExit(f"{' '.join(args)}: exit {r.returncode}\n{r.stdout[-800:]}{r.stderr[-1500:]}")
    return r


def emit(**kw) -> None:
    print(json.dumps(kw), flush=True)


class VM:
    def __init__(self, args: argparse.Namespace):
        self.name = args.instance
        self.disk = f"{args.instance}-var"
        self.image = args.image
        self.share = pathlib.Path(args.share)
        self.home = pathlib.Path(os.environ["LIMA_HOME"])
        self.socket = self.home / "warden.sock"
        self.disk_size = args.disk_size
        self.after_boot = args.kill_after_boot

    def shell(self, script: str, check: bool = True) -> subprocess.CompletedProcess:
        return run("limactl", "shell", self.name, "sudo", "bash", "-c", script, check=check)

    def start(self) -> None:
        run("limactl", "start", "--tty=false", self.name)

    def stop(self) -> None:
        run("limactl", "stop", self.name)

    def recreate_disk(self) -> None:
        run("limactl", "disk", "delete", "--force", self.disk, check=False)
        run("limactl", "disk", "create", self.disk, "--size", self.disk_size, "--format", "raw")

    def create(self) -> None:
        self.share.mkdir(parents=True, exist_ok=True)
        run("limactl", "create", "--tty=false", "--name", self.name,
            "--set", f'.images[0].location="{self.image}"',
            "--set", f'.mounts[0].location="{self.share}"',
            "--set", f'.portForwards[0].hostSocket="{self.socket}"',
            "--set", f'.additionalDisks[0].name="{self.disk}"',
            str(HERE / "lima_bootc.yaml"))

    def vm_pid(self) -> str | None:
        """The instance's Virtualization.framework process: launchd starts it,
        so it is the first VM process started after the host agent."""
        try:
            agent = (self.home / self.name / "vz.pid").read_text().strip()
        except OSError:
            return None
        t0 = started(agent)
        pids = run("pgrep", "-f", VM_PROCESS, check=False).stdout.split()
        after = sorted((started(p) - t0, p) for p in pids if t0 and started(p) >= t0)
        return after[0][1] if after else None

    def warden(self, req: dict) -> dict:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
            s.settimeout(300)
            s.connect(str(self.socket))
            s.sendall(json.dumps(req).encode() + b"\n")
            buf = b""
            while True:
                chunk = s.recv(65536)
                if not chunk:
                    break
                buf += chunk
                try:
                    return json.loads(buf)
                except json.JSONDecodeError:
                    continue
        raise SystemExit(f"warden closed the connection after {buf!r}")

    def start_job(self, command: list[str]) -> str:
        """Stage a workspace on the share and Create a run; returns its ID."""
        run_id = "r-" + secrets.token_hex(8)
        for d in ("staging", "logs", "pods"):
            (self.share / d).mkdir(parents=True, exist_ok=True)
        ws = self.share / "staging" / run_id
        ws.mkdir()
        (ws / "in.txt").write_text("from the Mac\n")
        job = {"image": IMAGE, "command": command,
               "limits": {"memory_bytes": 256 << 20, "cpu_millis": 1000, "pids": 128}}
        resp = self.warden({"Create": {"RunID": run_id, "Job": job}})
        if resp.get("Error"):
            raise SystemExit(f"warden Create {run_id}: {resp}")
        return run_id

    def job(self) -> dict:
        """One job through the warden, until it has exited; then Stop."""
        run_id = self.start_job(["sh", "-c", "cat in.txt && echo from-gvisor > out.txt && id -u && dmesg | head -1"])
        while True:
            st = self.warden({"Status": {"RunID": run_id}})
            if st.get("State") == "exited" or st.get("Error"):
                break
            time.sleep(0.1)
        log = ""
        if st.get("LogPath"):
            mac_log = self.share / os.path.relpath(st["LogPath"], "/var/lib/allmyram/share")
            log = mac_log.read_text() if mac_log.exists() else f"(no {mac_log})"
        stop = self.warden({"Stop": {"RunID": run_id}})
        return {"run": run_id, "exit": st.get("ExitCode"), "reason": st.get("Reason"),
                "error": st.get("Error"), "log": log[-300:], "stop_error": stop.get("Error")}


def started(pid: str) -> float:
    out = run("ps", "-o", "lstart=", "-p", pid, check=False).stdout.strip()
    return time.mktime(time.strptime(out, "%a %b %d %H:%M:%S %Y")) if out else 0.0


def wait_socket(vm: VM, limit: float = 120) -> None:
    """Until the warden answers through the forwarded socket."""
    deadline = time.monotonic() + limit
    while True:
        try:
            vm.warden({"Status": {"RunID": "r-0000000000000000"}})
            return
        except (OSError, SystemExit):
            if time.monotonic() > deadline:
                raise
            time.sleep(0.1)


def check(vm: VM) -> None:
    r = vm.shell(f"""
getenforce
findmnt -no SOURCE,FSTYPE,OPTIONS / | cut -c1-120
findmnt -no SOURCE,FSTYPE,OPTIONS /var
findmnt -no SOURCE,FSTYPE,OPTIONS /var/lib/allmyram/share
for u in {' '.join(UNITS)}; do echo "$u $(systemctl is-active $u)"; done
systemctl --failed --no-legend --plain | awk '{{print "failed", $1}}'
echo vm-root > /var/lib/allmyram/share/written-by-vm && echo share-write ok
touch /usr/bin/x 2>&1 | head -1
ls -Zd /var /var/lib/allmyram /var/lib/allmyram/share | cat
# No auditd in the image: AVC records go to the journal.
echo "avc denials this boot: $(journalctl -b --grep 'avc:  denied' --no-pager -q | wc -l)"
""", check=False)
    emit(check="vm", out=r.stdout.splitlines(), err=r.stderr[-400:])
    emit(check="share seen on the Mac", content=(vm.share / "written-by-vm").read_text().strip())
    emit(check="warden socket on the Mac", mode=oct(vm.socket.stat().st_mode & 0o777))
    emit(check="job", **vm.job())


def timed(label: str, vm: VM, before) -> None:
    t0 = time.monotonic()
    before()
    t_start = time.monotonic()
    vm.start()
    started_s = time.monotonic() - t_start
    wait_socket(vm)
    socket_s = time.monotonic() - t_start
    job = vm.job()
    emit(case=label, prepare_s=round(t_start - t0, 2), start_s=round(started_s, 2),
         start_to_warden_s=round(socket_s, 2), start_to_job_exited_s=round(time.monotonic() - t_start, 2),
         job_exit=job["exit"], job_error=job["error"])


def warm(vm: VM) -> None:
    timed("warm", vm, vm.stop)


def blank_var(vm: VM) -> None:
    def prepare():
        vm.stop()
        vm.recreate_disk()
    timed("blank-var", vm, prepare)


def fresh(vm: VM) -> None:
    def prepare():
        run("limactl", "delete", "--force", vm.name, check=False)
        vm.recreate_disk()
        vm.create()
    timed("fresh", vm, prepare)


def kill(vm: VM) -> None:
    if vm.after_boot:
        # A fresh boot, then wait: how long after boot the kill comes decides
        # whether the root disk's /etc has been flushed (see docs/experiments/22-immutable-vm-os-lima.md).
        vm.stop()
        vm.start()
        time.sleep(vm.after_boot)
    before = vm.shell("bootc status --format json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"][\"booted\"]; print(s[\"image\"][\"imageDigest\"])'; "
                      "cat /etc/machine-id; echo marker > /etc/x22-etc-marker; echo marker > /var/x22-var-marker").stdout.split()
    run_id = vm.start_job(["sleep", "600"])
    time.sleep(3)
    st = vm.warden({"Status": {"RunID": run_id}})
    pid = vm.vm_pid()
    emit(step="job running", run=run_id, state=st.get("State"), vm_pid=pid)
    os.kill(int(pid), signal.SIGKILL)
    t0 = time.monotonic()
    while vm.vm_pid() == pid and time.monotonic() - t0 < 30:
        time.sleep(0.2)
    status = run("limactl", "list", "--format", "{{.Status}}", vm.name, check=False).stdout.strip()
    emit(step="killed", instance_status=status)
    # The host agent may still be up after its VM died; stop it as Lima would.
    r = run("limactl", "stop", "--force", vm.name, check=False)
    emit(step="limactl stop --force", rc=r.returncode, err=r.stderr.strip().splitlines()[-1:] if r.stderr else [])
    r = run("limactl", "disk", "unlock", vm.disk, check=False)
    emit(step="disk unlock", rc=r.returncode, err=r.stderr.strip().splitlines()[-1:] if r.stderr else [])
    vm.recreate_disk()
    t_start = time.monotonic()
    r = run("limactl", "start", "--tty=false", "--timeout", "90s", vm.name, check=False)
    if r.returncode != 0:
        emit(step="restart failed", rc=r.returncode, err=r.stderr.strip().splitlines()[-2:])
        return
    wait_socket(vm)
    emit(step="restarted", start_to_warden_s=round(time.monotonic() - t_start, 2))
    after = vm.shell("bootc status --format json | python3 -c 'import json,sys; s=json.load(sys.stdin)[\"status\"][\"booted\"]; print(s[\"image\"][\"imageDigest\"])'; "
                     "cat /etc/machine-id; cat /etc/x22-etc-marker; cat /var/x22-var-marker 2>&1 | head -1; "
                     "ostree fsck 2>&1 | tail -1", check=False).stdout.strip().splitlines()
    emit(step="root after", before=before, after=after)
    emit(step="next job", **vm.job())
    emit(step="old run's status", **vm.warden({"Status": {"RunID": run_id}}))


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("what", choices=["check", "warm", "blank-var", "fresh", "kill"])
    ap.add_argument("--instance", default="x22")
    ap.add_argument("--image", required=True, help="the raw image from spike/vmimage/build.sh")
    ap.add_argument("--share", required=True, help="the share's Mac directory")
    ap.add_argument("--disk-size", default="20GiB", help="size of a recreated /var disk")
    ap.add_argument("--repeat", type=int, default=1)
    ap.add_argument("--kill-after-boot", type=float, default=0,
                    help="kill: first stop and start the VM, and kill this many seconds after the start")
    args = ap.parse_args()
    if "LIMA_HOME" not in os.environ or os.environ["LIMA_HOME"].rstrip("/") == os.path.expanduser("~/.lima"):
        sys.exit("set LIMA_HOME to a scratch directory")
    vm = VM(args)
    fn = {"check": check, "warm": warm, "blank-var": blank_var, "fresh": fresh, "kill": kill}[args.what]
    for _ in range(args.repeat):
        fn(vm)


if __name__ == "__main__":
    main()
