#!/usr/bin/env bash
# Boot a VM image from build.sh under Lima and check it does what the Mac
# runner needs. Run on an Apple-silicon Mac as the user, never as root:
#
#   deploy/vmimage/check.sh --image dist/vmimage/allmyram-vm-2150.15.0-4.raw
#
# It builds allmyram and allmyram-warden for linux/arm64 without the host
# payload (as `just build-darwin` does) into a scratch share's bin/, writes the warden.json the
# runner gives the VM and a SHA256SUMS of the three, makes a blank job data
# disk as the runner does (`limactl disk create allmyram-data`), and creates
# a VM from check-vm.yaml in a scratch LIMA_HOME under $TMPDIR. Then:
#
#   first boot   /usr is mounted read-only; nftables.service is masked; no
#                unit failed and no start of allmyram-proxy failed;
#                allmyram-binaries.service ran; allmyram-containerd is
#                active, runs the image's containerd and has its socket at
#                warden.json's cri_socket; the warden and the proxy are
#                active and run /usr/local/bin's links to the copies in
#                /var/lib/allmyram/bin; containerd's environment sends its
#                pulls to the proxy, with no NO_PROXY.
#                The proxy refuses an address in a network the share's
#                host-networks lists (403), and every request while that
#                file is missing (502).
#                The data disk: /var/lib/allmyram/warden is XFS on it,
#                mounted before the warden started, with a Linux runner's owners
#                and modes on it and its workspaces/; `cp --reflink=always`
#                works there as the warden's user; a file is written there
#   warm boot    the VM is stopped and started; its idle footprint 90 s after
#                `limactl start` returned is printed (`footprint` of its
#                Virtualization.framework process, as experiment 24 measured
#                it); then the first boot's checks again, and the file is
#                still there
#   recreated    the running instance is deleted with `limactl delete
#                --force` (a crash, then the runner's recreate) and created
#                and started again from the same image: the data disk
#                outlived it, the boot checks pass, and the file is still
#                there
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
#   --keep            stop after the warm boot's checks and leave that VM
#                     running, to look at where its memory goes (see
#                     docs/development/reference/mac-vm-image.md#idle-footprint); prints
#                     its LIMA_HOME and how to delete it and the scratch dir
#   -h, --help        this text
#
# Exit status 0 when every check passed, 1 otherwise.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/../.." && pwd)
instance=check
bin_vm=/var/lib/allmyram/bin
# Where the image keeps containerd, runc, the CNI plugins and gVisor
# (hostrender.Images).
components_vm=/usr/libexec/allmyram/components
# The job data disk, as internal/limavm names and sizes it, and where the
# image mounts it.
data_disk=allmyram-data
data_vm=/var/lib/allmyram/warden

die() { echo "check.sh: $*" >&2; exit 1; }

image=""
keep=no
while [[ $# -gt 0 ]]; do
  case $1 in
    --image) image=${2:?--image needs a file}; shift 2 ;;
    --keep) keep=yes; shift ;;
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
# The Mac's networks as the runner lists them for the VM's proxy (egress's
# networks file). check.sh lists one global prefix of its own, which the
# proxy must refuse; nothing in it is ever dialled.
host_net_addr=2a01:4f8:1:2::99
write_host_networks() { printf '# check.sh\n2a01:4f8:1:2::/64\n' > "$share/host-networks"; }
write_host_networks

cleanup() {
  local rc=$?
  if [[ $rc -ne 0 && $checked == no ]]; then
    echo "check.sh: last lines of the log:" >&2
    tail -n 25 "$log" >&2
  fi
  if [[ $keep == yes && $checked == yes ]]; then
    exit "$rc"
  fi
  limactl delete --force "$instance" >/dev/null 2>&1 || true
  limactl disk delete --force "$data_disk" >/dev/null 2>&1 || true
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
(cd "$repo" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 run go build -tags nohostpayload -trimpath -ldflags='-s -w' -o "$share/bin/" ./cmd/allmyram ./cmd/allmyram-warden)
# The shape of the warden.json the runner writes, without registries: the
# guest agent (root) is the warden's only caller, jobs run as allmyram-job.
cat > "$share/bin/warden.json" <<'EOF'
{
  "socket": "/run/allmyram-warden/warden.sock",
  "cri_socket": "/run/allmyram/containerd/containerd.sock",
  "job_slice": "allmyram-jobs.slice",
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
# allmyram's own containerd's socket (hostrender.ContainerdSocket), as the
# warden.json above names it.
cri_socket=$(sed -n 's/^  "cri_socket": "\(.*\)",$/\1/p' "$share/bin/warden.json")
[[ -n $cri_socket ]] || die "no cri_socket in the warden.json check.sh writes"

echo "== create and start a VM from $(basename "$image"), with a blank data disk"
run limactl disk create "$data_disk" --size 100GiB --format raw
create_vm() {
  run limactl create --tty=false --name "$instance" \
    --set ".images[0].location=\"$image\"" \
    --set ".mounts[0].location=\"$share\"" \
    --set ".portForwards[0].hostSocket=\"$LIMA_HOME/warden.sock\"" \
    "$here/check-vm.yaml"
}
create_vm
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
  expect "allmyram-containerd is active" active "$(vm systemctl is-active allmyram-containerd.service || true)"
  expect "allmyram-containerd runs the image's containerd" "$components_vm/containerd" \
    "$(vm sudo sh -c 'readlink /proc/$(systemctl show -P MainPID allmyram-containerd)/exe' || true)"
  expect "containerd's socket is at $cri_socket" socket "$(vm sudo sh -c "test -S $cri_socket && echo socket" || true)"
  expect "the warden is active" active "$(vm systemctl is-active allmyram-warden.service || true)"
  expect "the proxy is active" active "$(vm systemctl is-active allmyram-proxy.service || true)"
  expect "the warden runs $bin_vm's copy" "$bin_vm/allmyram-warden" \
    "$(vm sudo sh -c 'readlink /proc/$(systemctl show -P MainPID allmyram-warden)/exe' || true)"
  expect "the proxy runs $bin_vm's copy" "$bin_vm/allmyram" \
    "$(vm sudo sh -c 'readlink /proc/$(systemctl show -P MainPID allmyram-proxy)/exe' || true)"
  expect "containerd pulls through the proxy, with no NO_PROXY" \
    "HTTPS_PROXY=http://10.78.0.1:3128 HTTP_PROXY=http://10.78.0.1:3128" \
    "$(vm sudo sh -c 'tr "\0" "\n" < /proc/$(systemctl show -P MainPID allmyram-containerd)/environ' |
      grep -i -E '^(https?_proxy|no_proxy)=' | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//' || true)"
  data_checks
}

# proxy_answer prints the status code the proxy answers a CONNECT to
# [$host_net_addr]:443 with, and the last line of its body (the reason),
# asked from the VM itself as containerd asks it.
proxy_answer() {
  vm sh -c "printf 'CONNECT [$host_net_addr]:443 HTTP/1.1\r\nHost: [$host_net_addr]:443\r\n\r\n' | nc -w 5 10.78.0.1 3128" |
    tr -d '\r' | awk 'NR == 1 {code = $2} {last = $0} END {print code ": " last}' || true
}

# host_networks_checks: the proxy refuses the networks the share lists, and
# without the list refuses before it dials anything.
host_networks_checks() {
  expect "the proxy refuses an address in the share's host-networks" \
    "403: allmyram egress proxy refused: local-network:$host_net_addr" "$(proxy_answer)"
  rm -f "$share/host-networks"
  expect "the proxy refuses every request while host-networks is missing" \
    "502: allmyram egress proxy failed: cannot read the host's networks" "$(proxy_answer)"
  write_host_networks
}

# data_checks: the job data disk is where the warden keeps its workspaces.
data_checks() {
  local mounted started
  # vz attaches the data disk second, after the root disk (vda).
  expect "$data_vm is XFS on the data disk" "xfs /dev/vdb" \
    "$(vm findmnt -n -o FSTYPE,SOURCE "$data_vm" | tr -s ' ')"
  expect "$data_vm has a Linux runner's owners and modes" "755 allmyram-warden:allmyram-warden" "$(vm sudo stat -c '%a %U:%G' "$data_vm")"
  expect "$data_vm/workspaces has a Linux runner's owners and modes" "711 allmyram-warden:allmyram-warden" "$(vm sudo stat -c '%a %U:%G' "$data_vm/workspaces")"
  mounted=$(vm systemctl show -P ActiveEnterTimestampMonotonic var-lib-allmyram-warden.mount)
  started=$(vm systemctl show -P ExecMainStartTimestampMonotonic allmyram-warden.service)
  if [[ ${mounted:-0} -gt 0 && ${started:-0} -gt $mounted ]]; then
    ok "the data disk was mounted before the warden started"
  else
    fail "the data disk was mounted before the warden started: mounted at ${mounted:-?} us, warden started at ${started:-?} us"
  fi
}

# The file check.sh writes on the data disk and reads back after the VM is
# restarted and after it is recreated.
canary=$data_vm/check-canary
token="check.sh $$ $(date +%s)"
expect_canary() {
  expect "the file written on the data disk at first boot is there $1" "$token" "$(vm sudo cat "$canary" || true)"
}

echo "== first boot"
boot_checks
host_networks_checks
# Scratch pads are reflink clones beside the workspaces, made by the warden.
expect "cp --reflink=always works in $data_vm/workspaces as allmyram-warden" ok \
  "$(vm sudo -u allmyram-warden sh -c "cd $data_vm/workspaces && head -c 1048576 /dev/urandom > reflink-src && cp --reflink=always reflink-src reflink-dst && cmp -s reflink-src reflink-dst && rm reflink-src reflink-dst && echo ok" || true)"
# Synced: the instance is later deleted while it runs, which kills it.
vm sudo sh -c "printf '%s' '$token' > $canary && sync"
expect_canary "(just written)"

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
expect_canary "after a restart"

if [[ $keep == yes ]]; then
  checked=yes
  echo "== kept the VM running (--keep)"
  echo "  export LIMA_HOME=$LIMA_HOME"
  echo "  limactl shell $instance    # or: python3 spike/lima_footprint.py inside --instance $instance"
  echo "  delete it: limactl delete --force $instance; limactl disk delete --force $data_disk; rm -rf $tmp"
  if [[ $failures -gt 0 ]]; then
    echo "check.sh: $failures check(s) failed" >&2
    exit 1
  fi
  exit 0
fi

echo "== recreated instance, same data disk"
# As after a crash: limactl kills the running VM and removes the instance;
# the runner then creates it again.
run limactl delete --force "$instance"
expect "the data disk outlived the instance" 1 \
  "$(limactl disk list --json "$data_disk" 2>>"$log" | grep -c "\"name\":\"$data_disk\"" || true)"
create_vm
run limactl start --tty=false "$instance"
boot_checks
expect_canary "after the instance was deleted and created again"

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
