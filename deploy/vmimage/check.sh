#!/usr/bin/env bash
# Boot a VM image from build.sh under Lima and check it does what the Mac
# runner needs. Run on an Apple-silicon Mac as the user, never as root:
#
#   deploy/vmimage/check.sh --image dist/vmimage/allmyram-vm-2150.15.0-1.raw
#
# It builds allmyram and allmyram-warden for linux/arm64 (as `just
# build-darwin` does) into a scratch share's bin/, writes the warden.json the
# runner gives the VM and a SHA256SUMS of the three, and creates a VM from
# check-vm.yaml in a scratch LIMA_HOME under $TMPDIR. Then:
#
#   first boot   /usr is mounted read-only; nftables.service is masked; no
#                unit failed and no start of allmyram-proxy failed;
#                allmyram-binaries.service ran; the warden's and the proxy's
#                ExecStart= are deploy/linux's units' own; and they run
#                /usr/local/bin's links to the copies in /var/lib/allmyram/bin
#   warm boot    the VM is stopped and started; its idle footprint 90 s after
#                `limactl start` returned is printed (`footprint` of its
#                Virtualization.framework process, as experiment 24 measured
#                it); then the first boot's checks again
#   tampered     one byte of the share's allmyram-warden is changed after
#                SHA256SUMS was written and the VM restarted:
#                allmyram-binaries.service fails, no copy is left in
#                /var/lib/allmyram/bin, and neither the warden nor the proxy
#                starts
#
# Every check prints ok or FAIL and the script goes on, so one run shows all
# that is wrong. The VM and the scratch directory are deleted at the end;
# nothing goes into Lima's download cache (the image is a local file).
#
# Flags:
#   --image FILE.raw  the raw disk image (build.sh unpacks it beside the
#                     .raw.zst)
#   -h, --help        this text
#
# Exit status 0 when every check passed, 1 otherwise.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/../.." && pwd)
instance=check
share_vm=/var/lib/allmyram/share
bin_vm=/var/lib/allmyram/bin

die() { echo "check.sh: $*" >&2; exit 1; }

image=""
while [[ $# -gt 0 ]]; do
  case $1 in
    --image) image=${2:?--image needs a file}; shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

[[ $EUID -ne 0 ]] || die "run as the Mac user, not root"
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die "needs an Apple-silicon Mac"
[[ -n $image ]] || die "--image is required (see --help)"
[[ -f $image ]] || die "--image $image: no such file"
[[ $image == *.raw ]] || die "--image $image: give the unpacked .raw, not the .raw.zst"
image=$(cd "$(dirname "$image")" && pwd)/$(basename "$image")
for tool in limactl go shasum footprint; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done

# A short path: Lima's sockets live under LIMA_HOME, and a Unix socket's path
# is at most 104 bytes on macOS.
tmp=$(mktemp -d "${TMPDIR:-/tmp}/vmc.XXXXXX")
tmp=$(cd "$tmp" && pwd -P)
export LIMA_HOME=$tmp/lima
share=$tmp/share
log=$tmp/check.log
mkdir -p "$LIMA_HOME" "$share/bin" "$share/staging" "$share/logs" "$share/pods"
: > "$log"

cleanup() {
  local rc=$?
  if [[ $rc -ne 0 && $checked == no ]]; then
    echo "check.sh: last lines of the log:" >&2
    tail -n 25 "$log" >&2
  fi
  limactl delete --force "$instance" >/dev/null 2>&1 || true
  rm -rf "$tmp"
  exit "$rc"
}
checked=no
trap cleanup EXIT

run() { "$@" >>"$log" 2>&1; }
vm() { limactl shell --workdir / "$instance" -- "$@" 2>>"$log"; }

failures=0
ok() { echo "  ok    $1"; }
fail() { echo "  FAIL  $1"; failures=$((failures + 1)); }
# expect NAME WANT GOT
expect() {
  if [[ $3 == "$2" ]]; then ok "$1"; else fail "$1: want $2, got ${3:-nothing}"; fi
}

echo "== share: linux/arm64 allmyram and allmyram-warden, warden.json, SHA256SUMS"
(cd "$repo" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 run go build -trimpath -ldflags='-s -w' -o "$share/bin/" ./cmd/allmyram ./cmd/allmyram-warden)
# The shape deploy/linux/install.sh --vm writes, without registries: the
# guest agent (root) is the warden's only caller, jobs run as allmyram-job.
cat > "$share/bin/warden.json" <<'EOF'
{
  "socket": "/run/allmyram-warden/warden.sock",
  "cri_socket": "/run/containerd/containerd.sock",
  "cgroup_root": "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service/jobs",
  "self_cgroup": "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service/warden",
  "staging_root": "/var/lib/allmyram/share/staging",
  "workspace_root": "/var/lib/allmyram/warden/workspaces",
  "log_root": "/var/lib/allmyram/share/logs",
  "allowed_uid": 0,
  "runner_uid": 882,
  "runner_gid": 882,
  "in_runner_vm": true
}
EOF
(cd "$share/bin" && shasum -a 256 allmyram allmyram-warden warden.json > SHA256SUMS)

echo "== create and start a VM from $(basename "$image")"
run limactl create --tty=false --name "$instance" \
  --set ".images[0].location=\"$image\"" \
  --set ".mounts[0].location=\"$share\"" \
  --set ".portForwards[0].hostSocket=\"$LIMA_HOME/warden.sock\"" \
  "$here/check-vm.yaml"
run limactl start --tty=false "$instance"

# boot_checks: the checks every good boot passes.
boot_checks() {
  local state
  # Wait for the boot to finish; is-system-running exits non-zero when
  # degraded, which the failed-units check reports.
  state=$(vm systemctl is-system-running --wait || true)
  echo "  (system $state)"
  expect "/usr is mounted read-only" ro "$(vm findmnt -n -o OPTIONS /usr | cut -d, -f1)"
  expect "nftables.service is masked" masked "$(vm systemctl is-enabled nftables.service || true)"
  expect "no failed units" "" "$(vm systemctl --failed --no-legend --plain | awk '{print $1}' | tr '\n' ' ' | sed 's/ $//')"
  # A unit that failed and was restarted is active again; its failures stay
  # in the journal.
  expect "no failed start of allmyram-proxy this boot" 0 \
    "$(vm journalctl -b -u allmyram-proxy --no-pager -q | grep -c 'Failed with result' || true)"
  expect "allmyram-binaries.service ran" active "$(vm systemctl is-active allmyram-binaries.service || true)"
  expect "the warden's ExecStart= is deploy/linux's" "$(unit_exec_start allmyram-warden)" "$(vm_exec_start allmyram-warden)"
  expect "the proxy's ExecStart= is deploy/linux's" "$(unit_exec_start allmyram-proxy)" "$(vm_exec_start allmyram-proxy)"
  expect "the warden runs $bin_vm's copy" "$bin_vm/allmyram-warden" \
    "$(vm sudo sh -c 'readlink /proc/$(systemctl show -P MainPID allmyram-warden)/exe' || true)"
  expect "the proxy runs $bin_vm's copy" "$bin_vm/allmyram" \
    "$(vm sudo sh -c 'readlink /proc/$(systemctl show -P MainPID allmyram-proxy)/exe' || true)"
}

# unit_exec_start UNIT prints deploy/linux's UNIT.service's ExecStart= command
# line as build.sh stages it (the proxy's @SHARE@ substituted).
unit_exec_start() {
  sed -n 's/^ExecStart=//p' "$repo/deploy/linux/$1.service" | sed "s|@SHARE@|$share_vm|"
}
# vm_exec_start UNIT prints each command line systemd runs for UNIT's
# ExecStart= in the VM, drop-ins included, one per line.
vm_exec_start() {
  vm systemctl show -P ExecStart "$1.service" | sed -n 's/.*argv\[\]=\([^;]*\) ;.*/\1/p'
}

echo "== first boot"
boot_checks

# vm_pid prints the instance's Virtualization.framework process: launchd
# starts it for Lima's host agent (whose pid is in vz.pid), so it is the
# first such process started no earlier than the host agent.
lstart() { LC_ALL=C date -j -f '%a %b %d %T %Y' "$(LC_ALL=C ps -o lstart= -p "$1" | sed 's/  */ /g; s/ $//')" +%s; }
vm_pid() {
  local agent t0 p t best="" best_t=""
  agent=$(cat "$LIMA_HOME/$instance/vz.pid")
  t0=$(lstart "$agent")
  for p in $(pgrep -f com.apple.Virtualization.VirtualMachine); do
    t=$(lstart "$p" 2>/dev/null) || continue
    if (( t >= t0 )) && [[ -z $best_t || $t -lt $best_t ]]; then best=$p best_t=$t; fi
  done
  [[ -n $best ]] || die "no Virtualization.framework process started after the host agent ($agent)"
  echo "$best"
}

echo "== warm boot"
run limactl stop "$instance"
run limactl start --tty=false "$instance"
started=$SECONDS
pid=$(vm_pid)
(( SECONDS - started >= 90 )) || sleep $((90 - (SECONDS - started)))
fp=$(footprint "$pid" | sed -n 's/.*Footprint: \([0-9.]*\) \([KMG]B\).*/\1 \2/p' | head -1)
echo "  idle footprint 90 s after start: ${fp:-unknown} (pid $pid)"
boot_checks

echo "== tampered allmyram-warden"
# Change one byte after SHA256SUMS was written.
f=$share/bin/allmyram-warden
off=4096
b=$(od -An -tu1 -j "$off" -N1 "$f" | tr -d ' ')
printf "\\$(printf %03o $(((b + 1) % 256)))" | dd of="$f" bs=1 seek="$off" conv=notrunc 2>>"$log"
run limactl stop "$instance"
run limactl start --tty=false "$instance"
vm systemctl is-system-running --wait >/dev/null || true
expect "allmyram-binaries.service failed" failed "$(vm systemctl is-failed allmyram-binaries.service || true)"
expect "no copy left in $bin_vm" absent "$(vm sudo sh -c "test -e $bin_vm/allmyram-warden && echo present || echo absent")"
expect "the warden did not start" "inactive 0" \
  "$(vm systemctl is-active allmyram-warden.service || true) $(vm systemctl show -P ExecMainStartTimestampMonotonic allmyram-warden.service)"
expect "the proxy did not start" "inactive 0" \
  "$(vm systemctl is-active allmyram-proxy.service || true) $(vm systemctl show -P ExecMainStartTimestampMonotonic allmyram-proxy.service)"

echo "== deleting the VM"
checked=yes
if [[ $failures -gt 0 ]]; then
  echo "check.sh: $failures check(s) failed" >&2
  exit 1
fi
echo "check.sh: every check passed"
