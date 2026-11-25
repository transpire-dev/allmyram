#!/usr/bin/env python3
"""Check and time experiment 23's VM, and reset it by recreating the instance.

Spike code for experiments 23 and 24. Works on the Lima instance from
spike/lima_vmimage_min.yaml, or --template (experiment 24:
spike/gardenlinux/lima.yaml, now deploy/vmimage/check-vm.yaml) (default x23, LIMA_HOME from the environment,
never ~/.lima), whose /var is on its root disk. An unclean stop is answered
by deleting the instance and creating it again from the cached raw image.
Subcommands, each printing JSON lines:

  check   the VM as it is: SELinux mode, the root and /var mounts, the units
          and their failed starts this boot, the share written from the VM,
          then one job through the warden's forwarded socket on the Mac (an
          alpine container in gVisor that writes into its workspace)
  warm    stop, start, then the warden job; timed (#17's cycle)
  fresh   delete the instance, create it from the image, start, then the
          warden job (its image pulled again); timed
  kill    (with --kill-after-boot S: first restart the VM and wait S
          seconds) start a warden job that sleeps, kill -9 the VM's process,
          delete the instance, create it from the image, start, then check
          and run the next job

    LIMA_HOME=/private/tmp/claude-501/v23 python3 spike/lima_vm_reset.py \\
        --image /private/tmp/claude-501/v23out/allmyram-vm.raw \\
        --share /private/tmp/claude-501/v23share check

Run on the Mac, as the user.
"""

import argparse
import json
import os
import signal
import sys
import time

import lima_bootc_var as v22
from lima_bootc_var import emit, run, wait_socket

UNITS = ["containerd", "allmyram-egress", "allmyram-warden", "allmyram-proxy", "cloud-final", "lima-guestagent"]


class VM(v22.VM):
    def create(self) -> None:
        self.share.mkdir(parents=True, exist_ok=True)
        run("limactl", "create", "--tty=false", "--name", self.name,
            "--set", f'.images[0].location="{self.image}"',
            "--set", f'.mounts[0].location="{self.share}"',
            "--set", f'.portForwards[0].hostSocket="{self.socket}"',
            self.template)

    def recreate(self) -> None:
        run("limactl", "delete", "--force", self.name, check=False)
        self.create()

    def booted_digest(self) -> str:
        """bootc's image digest; on an image without bootc (Garden Linux),
        the image's own name and commit from /etc/os-release."""
        r = self.shell("command -v bootc >/dev/null || grep -E '^(GARDENLINUX_CNAME|GARDENLINUX_COMMIT_ID)=' /etc/os-release | tr '\\n' ' '", check=False)
        if r.stdout.strip():
            return r.stdout.strip()
        r = self.shell("bootc status --format json", check=False)
        try:
            return json.loads(r.stdout)["status"]["booted"]["image"]["imageDigest"]
        except (ValueError, KeyError, TypeError):
            return f"(bootc status: {r.stdout[-200:]}{r.stderr[-200:]})"


def check(vm: VM) -> None:
    r = vm.shell(f"""
echo "selinux enforce=$(cat /sys/fs/selinux/enforce)"
findmnt -no SOURCE,FSTYPE,OPTIONS / | cut -c1-120
findmnt -no SOURCE,FSTYPE,OPTIONS /var | cut -c1-120
findmnt -no SOURCE,FSTYPE,OPTIONS /var/lib/allmyram/share
for u in {' '.join(UNITS)}; do echo "$u $(systemctl is-active $u)"; done
systemctl --failed --no-legend --plain | awk '{{print "failed", $1}}'
# A unit that failed and was restarted is active again; its failures stay in
# the journal.
echo "proxy failed starts this boot: $(journalctl -b -u allmyram-proxy --no-pager -q | grep -c 'Failed with result')"
echo vm-root > /var/lib/allmyram/share/written-by-vm && echo share-write ok
touch /usr/bin/x 2>&1 | head -1
ls -Zd /var /var/lib/allmyram /var/lib/allmyram/share | cat
# sudo logs this script's own text, which holds the pattern.
echo "avc denials this boot: $(journalctl -b --grep 'avc:  denied' --no-pager -q | grep -vc ' sudo\\[')"
""", check=False)
    emit(check="vm", out=r.stdout.splitlines(), err=r.stderr[-400:])
    emit(check="booted image", digest=vm.booted_digest())
    emit(check="share seen on the Mac", content=(vm.share / "written-by-vm").read_text().strip())
    emit(check="warden socket on the Mac", mode=oct(vm.socket.stat().st_mode & 0o777))
    emit(check="job", **vm.job())


def warm(vm: VM) -> None:
    v22.timed("warm", vm, vm.stop)


def fresh(vm: VM) -> None:
    v22.timed("fresh", vm, vm.recreate)


def kill(vm: VM) -> None:
    if vm.after_boot:
        vm.stop()
        vm.start()
        time.sleep(vm.after_boot)
    before = {"digest": vm.booted_digest(),
              "machine_id": vm.shell("cat /etc/machine-id").stdout.strip()}
    run_id = vm.start_job(["sleep", "600"])
    time.sleep(3)
    st = vm.warden({"Status": {"RunID": run_id}})
    pid = vm.vm_pid()
    emit(step="job running", run=run_id, state=st.get("State"), vm_pid=pid)
    os.kill(int(pid), signal.SIGKILL)
    t0 = time.monotonic()
    while vm.vm_pid() == pid and time.monotonic() - t0 < 30:
        time.sleep(0.2)
    t_reset = time.monotonic()
    vm.recreate()
    t_start = time.monotonic()
    r = run("limactl", "start", "--tty=false", "--timeout", "90s", vm.name, check=False)
    if r.returncode != 0:
        emit(step="restart failed", rc=r.returncode, err=r.stderr.strip().splitlines()[-2:])
        return
    wait_socket(vm)
    emit(step="recreated and started", recreate_s=round(t_start - t_reset, 2),
         start_to_warden_s=round(time.monotonic() - t_start, 2))
    emit(step="root after", before=before, digest=vm.booted_digest(),
         machine_id=vm.shell("cat /etc/machine-id").stdout.strip())
    emit(step="next job", **vm.job())
    emit(step="old run's status", **vm.warden({"Status": {"RunID": run_id}}))


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("what", choices=["check", "warm", "fresh", "kill"])
    ap.add_argument("--instance", default="x23")
    ap.add_argument("--template", default=str(v22.HERE / "lima_vmimage_min.yaml"),
                    help="the Lima template to create the instance from")
    ap.add_argument("--image", required=True, help="the raw image from spike/vmimage/build.sh")
    ap.add_argument("--share", required=True, help="the share's Mac directory")
    ap.add_argument("--repeat", type=int, default=1)
    ap.add_argument("--kill-after-boot", type=float, default=0,
                    help="kill: first stop and start the VM, and kill this many seconds after the start")
    args = ap.parse_args()
    if "LIMA_HOME" not in os.environ or os.environ["LIMA_HOME"].rstrip("/") == os.path.expanduser("~/.lima"):
        sys.exit("set LIMA_HOME to a scratch directory")
    args.disk_size = "0"
    vm = VM(args)
    vm.template = args.template
    fn = {"check": check, "warm": warm, "fresh": fresh, "kill": kill}[args.what]
    for _ in range(args.repeat):
        fn(vm)


if __name__ == "__main__":
    main()
