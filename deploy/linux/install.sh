#!/usr/bin/env bash
# Install an allmyram runner on a Debian 13 host. This is the one step that
# runs as root; afterwards nothing allmyram ships runs as root: the runner runs
# as allmyram-runner and the warden (the only part that reaches containerd) as
# allmyram-warden. See deploy/linux/README.md for the owner's steps around it.
#
#   sudo bash install.sh [flags]
#
# Run it from a directory holding this script's siblings from deploy/linux/,
# the binaries from `just build-linux` (allmyram, allmyram-warden) and gVisor's
# release tarball (gvisor.tar.zstd, checked against the sha512 pinned below).
# --bin-dir points elsewhere for the binaries and tarball.
#
# Flags (each stored under /etc/allmyram, so a rerun without them keeps them):
#   --name NAME           runner name, the host certificate's principal
#                         (default: the short hostname)
#   --ca-pub FILE         the owner's CA public key (ca.pub)
#   --host-cert FILE      this runner's host certificate from
#                         `allmyram ca sign-host`; rerun with a new one to renew
#   --host-key FILE       use this host private key (and its public half,
#                         FILE.pub) instead of generating one; a new host key
#                         needs a new host certificate, so the stored one is
#                         dropped unless --host-cert comes with it
#   --allowed NODEKEY     a client's tailcat node key (nodekey:...); repeat for
#                         each client; replaces the stored list
#   --tailnet-peer ADDR   another tailnet machine that is up (the laptop); the
#                         egress self-check proves jobs cannot reach it
#   --registries FILE     the owner's registry allowlist, one host[:port] per
#                         line (# comments allowed), kept as
#                         /etc/allmyram/registries; without one the warden's
#                         defaults apply (delete that file and rerun to return
#                         to them)
#   --bin-dir DIR         where allmyram, allmyram-warden and gvisor.tar.zstd
#                         are (default: this script's directory)
#   --vm                  install the inside of the Mac runner's Lima VM
#                         instead of a runner (see below); needs --share and
#                         --allowed-uid, and refuses the runner's flags above
#   --share DIR           with --vm: the virtiofs mount of the Mac runner's
#                         share (/var/lib/allmyram/share); staging, logs
#                         and pods live in it
#   --allowed-uid UID     with --vm: the only uid that may call the warden
#                         (Lima's guest agent, whose forwarded socket the
#                         Mac runner uses)
#                         With --vm, a file named registries beside this
#                         script is the owner's registry allowlist, as if
#                         given to --registries.
#
# Without --ca-pub, --host-cert, --allowed and --tailnet-peer (given now or on
# an earlier run) everything but the runner is installed, and the script prints
# the host public key to sign and the next command.
#
# With --vm the runner stays on the Mac and this installs what the VM holds:
# the packages, gVisor, containerd, the egress network, users allmyram-warden,
# allmyram-proxy and allmyram-job, and the units allmyram-warden,
# allmyram-egress and allmyram-proxy. The share enforces no permissions in the
# VM, so there is no allmyram-stage group or setgid staging: /var/lib/allmyram
# is 0750 root:allmyram-share, a group of just the warden and the proxy, and
# keeps other VM processes off the share. Jobs run as allmyram-job, an unprivileged
# user, inside gVisor. The share's entries all read 0:0 in the VM and gVisor
# checks mode bits itself, so a job could not use a workspace there: the warden
# copies each run's staged workspace to /var/lib/allmyram/warden/workspaces on
# the VM's own disk, owned by allmyram-job, and removes it at Stop. For that its
# unit gains CAP_CHOWN, CAP_FOWNER and CAP_DAC_OVERRIDE in the VM only; it
# already holds containerd's socket, which is root-equivalent, so they add no
# power. There is no runner, CA, tailcat or self-check; the Mac
# runner's self-check proves egress from the Mac. Exit status 0 when the three
# units are active, 1 otherwise.
#
# Exit status: 0 when the runner's egress self-check passed; 1 on any failure,
# including a self-check that failed, could not run or did not report within
# 5 minutes; 2 when everything but the runner is installed (it awaits its
# certificate and the inputs above).
#
# It is idempotent: each run rewrites the configs from their inputs, replaces
# the binaries and restarts the three units (the runner stops its running jobs
# and reconciles them on start).
#
# What it changes: apt packages (containerd, containernetworking-plugins,
# nftables, acl, zstd, git); users allmyram-warden and allmyram-runner, and
# group allmyram-stage, which the two share (allmyram-warden, the warden's
# own group, is containerd's socket group and root-equivalent);
# /etc/containerd/config.toml (first original kept as
# config.toml.before-allmyram-install); /etc/cni/net.d/05-allmyram-egress.conflist;
# /usr/local/bin/{allmyram,allmyram-warden,runsc,containerd-shim-runsc-v1,gvisor-bin/};
# /etc/allmyram; /var/lib/allmyram; four units in /etc/systemd/system (--vm:
# allmyram-warden, allmyram-egress and allmyram-proxy, plus allmyram.slice and
# a drop-in for the warden's unit, and /etc/tmpfiles.d/allmyram-cni.conf).
# /var/lib/allmyram/staging and /var/lib/allmyram/warden/workspaces must stay
# on one mount, on the host and in the warden's namespace: the warden renames
# workspaces between them (not with --vm, where it copies).
#
# Undo:
#   systemctl disable --now allmyram-runner allmyram-warden allmyram-egress
#   rm /etc/systemd/system/allmyram{.slice,-runner.service,-warden.service,-egress.service}
#   systemctl daemon-reload
#   nft delete table inet allmyram_egress; nft delete table bridge allmyram_isolate
#   ip link del allmyram-e0
#   rm /etc/cni/net.d/05-allmyram-egress.conflist
#   cp /etc/containerd/config.toml.before-allmyram-install /etc/containerd/config.toml
#   systemctl restart containerd
#   rm -r /etc/allmyram /var/lib/allmyram
#   rm -r /usr/local/bin/{allmyram,allmyram-warden,runsc,containerd-shim-runsc-v1,gvisor-bin}
#   userdel allmyram-runner; userdel allmyram-warden   (keep the group if a
#   developer still uses it: deploy/linux/dev-host.sh); groupdel allmyram-stage
set -euo pipefail

die() { echo "install.sh: $*" >&2; exit 1; }

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# gVisor release-20261116.0, the release the experiments used:
# https://storage.googleapis.com/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd
# and the aarch64 build, which the Mac runner's VM runs:
# https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd
case $(uname -m) in
  x86_64) gvisor_sha512=a34261504066142b6c1cc4d1813bb2d092761675416e350edc98c4cc66469b63b6f41acdeed09681b6c717c00e80e437f5f2f9c8d37705b8a9260632867c2b7d ;;
  aarch64) gvisor_sha512=4f95f25e09e856dd868e05a1ea5ee394bbe0ad0843ece141d161ac592385ee61eb654575c3b71fc6eab974eaa51028ed1a736f4821b4d462c3470b1e6616d5f3 ;;
  *) gvisor_sha512="" ;;
esac

etc=/etc/allmyram
lib=/var/lib/allmyram
warden_socket=/run/allmyram-warden/warden.sock
service_cgroup=/sys/fs/cgroup/allmyram.slice/allmyram-warden.service
host_key=$etc/runner-host-key
host_cert=$etc/runner-host-key-cert.pub

name="" ca_pub="" cert_in="" key_in="" peer="" registries_in="" bin_dir="$here"
vm=no share="" allowed_uid=""
allowed=()
while [[ $# -gt 0 ]]; do
  case $1 in
    --name) name=${2:?--name needs a value}; shift 2 ;;
    --ca-pub) ca_pub=${2:?--ca-pub needs a file}; shift 2 ;;
    --host-cert) cert_in=${2:?--host-cert needs a file}; shift 2 ;;
    --host-key) key_in=${2:?--host-key needs a file}; shift 2 ;;
    --allowed) allowed+=("${2:?--allowed needs a node key}"); shift 2 ;;
    --tailnet-peer) peer=${2:?--tailnet-peer needs an address}; shift 2 ;;
    --registries) registries_in=${2:?--registries needs a file}; shift 2 ;;
    --bin-dir) bin_dir=${2:?--bin-dir needs a directory}; shift 2 ;;
    --vm) vm=yes; shift ;;
    --share) share=${2:?--share needs a directory}; shift 2 ;;
    --allowed-uid) allowed_uid=${2:?--allowed-uid needs a uid}; shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

[[ $EUID -eq 0 && -n ${SUDO_USER:-} ]] || die "run with sudo: sudo bash $0 [flags]"

# Check every input before changing anything.
[[ -n $gvisor_sha512 ]] || die "no pinned gVisor sha512 for $(uname -m); only x86_64 and aarch64 are supported"
if [[ $vm == yes ]]; then
  [[ -n $share && -n $allowed_uid ]] || die "--vm needs --share and --allowed-uid"
  [[ $share == /* && $share != *[[:space:]\"\\]* ]] || die "--share $share must be an absolute path without spaces, quotes or backslashes"
  [[ -d $share ]] || die "--share $share is not a directory (the share is not mounted?)"
  [[ $allowed_uid =~ ^[0-9]+$ ]] || die "--allowed-uid $allowed_uid is not a uid"
  [[ -z $name$ca_pub$cert_in$key_in$peer$registries_in && ${#allowed[@]} -eq 0 ]] ||
    die "--vm installs no runner: drop --name, --ca-pub, --host-cert, --host-key, --allowed, --tailnet-peer and --registries"
  # The Mac owner's registry allowlist reaches the VM as a file beside this
  # script (deploy/macos/install.sh puts it there), since no flag can.
  if [[ -f $here/registries ]]; then
    registries_in=$here/registries
  fi
else
  [[ -z $share && -z $allowed_uid ]] || die "--share and --allowed-uid belong to --vm"
fi
for f in allmyram allmyram-warden gvisor.tar.zstd; do
  [[ -f $bin_dir/$f ]] || die "$bin_dir/$f is missing (see --bin-dir)"
done
if [[ $vm == yes ]]; then
  unit_files=(allmyram.slice allmyram-egress.service allmyram-warden.service allmyram-proxy.service)
else
  unit_files=(allmyram.slice allmyram-egress.service allmyram-warden.service allmyram-runner.service)
fi
for f in "${unit_files[@]}" egress.nft 05-allmyram-egress.conflist containerd-cri-1.7.toml; do
  [[ -f $here/$f ]] || die "$here/$f is missing; copy all of deploy/linux/ beside this script"
done
# The rename from allmyram-helper (below) needs the new names free.
for db in passwd group; do
  if getent "$db" allmyram-helper >/dev/null && getent "$db" allmyram-warden >/dev/null; then
    die "$db has both allmyram-helper and allmyram-warden; remove allmyram-warden (dev-host.sh may have made it) and rerun"
  fi
done
[[ -d $lib/helper && -e $lib/warden ]] && die "$lib/helper and $lib/warden both exist; remove $lib/warden and rerun"
[[ -e /usr/local/bin/runsc.real ]] && die "/usr/local/bin/runsc.real exists: the spike's runsc debug wrapper is still installed; run remove-spike.sh first"
if [[ $vm == no && -z $name && ! -f $etc/runner-name ]]; then
  name=$(hostname -s)
fi
if [[ -n $name ]] && ! [[ $name =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]]; then
  die "runner name $name must be a DNS label (lowercase letters, digits, hyphens); pass --name"
fi
for k in "${allowed[@]}"; do
  [[ $k =~ ^nodekey:[0-9a-f]{64}$ ]] || die "--allowed $k is not a node key (nodekey: and 64 hex digits)"
done
if [[ -n $peer ]]; then
  command -v python3 >/dev/null || die "python3 is needed to check --tailnet-peer"
  python3 -I -c 'import ipaddress, sys; ipaddress.ip_address(sys.argv[1])' "$peer" 2>/dev/null ||
    die "--tailnet-peer $peer is not an IP address"
fi
for f in "$ca_pub" "$cert_in" "$key_in" "$registries_in"; do
  [[ -z $f || -f $f ]] || die "$f does not exist"
done
[[ -z $key_in || -f $key_in.pub ]] || die "--host-key $key_in needs its public half beside it, $key_in.pub"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# key_identity FILE prints the key type and key of private key FILE's public
# half, as ssh-keygen derives it, so a comment or a different serialisation
# of the same key compares equal. ssh-keygen refuses a private key file that
# others may read, so it reads a 0600 copy.
key_identity() {
  install -m 0600 "$1" "$tmp/key-copy" &&
    ssh-keygen -y -P '' -f "$tmp/key-copy" | awk '{print $1, $2}'
  local rc=$?
  rm -f "$tmp/key-copy"
  return $rc
}
if [[ -n $key_in ]]; then
  command -v ssh-keygen >/dev/null || die "--host-key needs ssh-keygen (apt install openssh-client) to check the key"
  # Read once into private copies: what is checked is what gets installed,
  # even if the files given change while the script runs.
  install -m 0600 "$key_in" "$tmp/host-key-in"
  install -m 0600 "$key_in.pub" "$tmp/host-key-in.pub"
  key_in_id=$(key_identity "$tmp/host-key-in") && [[ -n $key_in_id ]] ||
    die "--host-key $key_in: ssh-keygen could not read it; it must be an unencrypted OpenSSH private key"
  [[ $(awk '{print $1, $2; exit}' "$tmp/host-key-in.pub") == "$key_in_id" ]] ||
    die "--host-key $key_in: $key_in.pub is not its public half (the certificate must be signed for the key the runner holds)"
fi
registries_list() {
  local line out=() re='^[A-Za-z0-9.-]+(:[0-9]+)?$'
  while IFS= read -r line || [[ -n $line ]]; do
    line=${line%%#*}; line=${line//[[:space:]]/}
    [[ -z $line ]] && continue
    [[ $line =~ $re ]] || die "$1: $line is not a registry host[:port]"
    out+=("\"$line\"")
  done < "$1"
  local IFS=,
  echo "[${out[*]}]"
}
if [[ -n $registries_in ]]; then
  registries_list "$registries_in" >/dev/null
fi

echo "== packages"
apt-get install -y --no-install-recommends containerd containernetworking-plugins nftables acl zstd git iproute2 >/dev/null
if [[ $(systemctl is-enabled nftables.service 2>/dev/null || true) == enabled ]]; then
  echo "warning: Debian's nftables.service is enabled; at boot it flushes every ruleset, allmyram's included" >&2
fi

# Hosts installed while the warden was called the helper. Stopping the runner
# stops its jobs. usermod -l and groupmod -n keep the uid and gid, so file
# owners, the log ACL and containerd's socket gid stay valid. Run records
# keep their old log paths, so logs of runs that ended before this can no
# longer be read. Name clashes were refused above, before any change. Each
# step checks for itself, so a rerun finishes an interrupted rename; the old
# files are removed on every run, and the services step reloads systemd.
if getent passwd allmyram-helper >/dev/null || [[ -d $lib/helper ]]; then
  echo "== renaming allmyram-helper to allmyram-warden"
  systemctl disable --quiet --now allmyram-runner allmyram-helper 2>/dev/null || true
  if getent passwd allmyram-helper >/dev/null; then
    usermod -l allmyram-warden -d "$lib/warden" allmyram-helper
  fi
  if getent group allmyram-helper >/dev/null; then
    groupmod -n allmyram-warden allmyram-helper
  fi
  if [[ -d $lib/helper ]]; then
    mv "$lib/helper" "$lib/warden"
  fi
fi
rm -f /etc/systemd/system/allmyram-helper.service /usr/local/bin/allmyram-helper "$etc/helper.json"

echo "== users"
getent group allmyram-warden >/dev/null || groupadd --system allmyram-warden
getent passwd allmyram-warden >/dev/null ||
  useradd --system -g allmyram-warden --home-dir "$lib/warden" --no-create-home --shell /usr/sbin/nologin allmyram-warden
warden_gid=$(getent group allmyram-warden | cut -d: -f3)
if [[ $vm == yes ]]; then
  # The warden and the proxy reach the share through allmyram-share, the group
  # that owns /var/lib/allmyram. The proxy is not in allmyram-warden:
  # containerd's socket group is root-equivalent. Jobs run as allmyram-job, an
  # unprivileged id that owns the copy of its workspace on the VM's disk.
  getent group allmyram-proxy >/dev/null || groupadd --system allmyram-proxy
  getent passwd allmyram-proxy >/dev/null ||
    useradd --system -g allmyram-proxy --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin allmyram-proxy
  getent group allmyram-share >/dev/null || groupadd --system allmyram-share
  usermod -aG allmyram-share allmyram-warden
  usermod -aG allmyram-share allmyram-proxy
  if [[ " $(id -nG allmyram-proxy) " == *" allmyram-warden "* ]]; then
    gpasswd -d allmyram-proxy allmyram-warden
  fi
  getent group allmyram-job >/dev/null || groupadd --system allmyram-job
  getent passwd allmyram-job >/dev/null ||
    useradd --system -g allmyram-job --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin allmyram-job
  runner_uid=$(id -u allmyram-job)
  runner_gid=$(id -g allmyram-job)
  id allmyram-warden allmyram-proxy allmyram-job
else
  getent group allmyram-runner >/dev/null || groupadd --system allmyram-runner
  getent passwd allmyram-runner >/dev/null ||
    useradd --system -g allmyram-runner --home-dir "$lib/runner" --no-create-home --shell /usr/sbin/nologin allmyram-runner
  # The runner and the warden share staging through allmyram-stage; each unit
  # adds it with SupplementaryGroups=. allmyram-warden is containerd's socket
  # group, root-equivalent, so the runner must never be in it; an earlier
  # install's unit put it there, and this takes it out of the group file too.
  getent group allmyram-stage >/dev/null || groupadd --system allmyram-stage
  if [[ " $(id -nG allmyram-runner) " == *" allmyram-warden "* ]]; then
    gpasswd -d allmyram-runner allmyram-warden
  fi
  runner_uid=$(id -u allmyram-runner)
  runner_gid=$(id -g allmyram-runner)
  id allmyram-warden allmyram-runner
fi

echo "== directories"
# One directory per owner. staging and warden/workspaces must stay on one
# mount, both on the host and inside the warden's namespace (hence its single
# ReadWritePaths=/var/lib/allmyram): the warden moves a run's workspace
# between them with rename(2), which fails with EXDEV across mounts.
if [[ $vm == yes ]]; then
  # The share enforces no permissions in the VM, so what keeps other VM
  # processes out of it is this directory above its mount point. The Mac
  # runner owns what is in the share. A running workspace is a copy on the
  # VM's own disk, in warden/workspaces, never on the share: gVisor would
  # refuse it to a job that isn't root.
  install -d -o root -g root -m 0755 "$etc"
  install -d -o root -g allmyram-share -m 0750 "$lib"
  install -d "$share/staging" "$share/logs" "$share/pods"
  install -d -o allmyram-warden -g allmyram-warden -m 0755 "$lib/warden"
  # 0711: containerd reaches a run's directory by name, and nobody but the
  # warden needs to list which runs exist.
  install -d -o allmyram-warden -g allmyram-warden -m 0711 "$lib/warden/workspaces"
else
  install -d -o root -g root -m 0755 "$lib" "$etc"
  install -d -o allmyram-runner -g allmyram-runner -m 0700 "$lib/runner" "$lib/runner/state" "$lib/runner/repos"
  install -d -o allmyram-runner -g allmyram-stage -m 2770 "$lib/staging"
  install -d -o allmyram-warden -g allmyram-warden -m 0755 "$lib/warden"
  # 0711: the runner and containerd reach a run's directory by name, and nobody
  # but the warden needs to list which runs exist.
  install -d -o allmyram-warden -g allmyram-warden -m 0711 "$lib/warden/workspaces" "$lib/warden/logs"
  # An earlier install gave staging and the run workspaces the group
  # allmyram-warden. install -d resets staging itself; a run's directory in
  # staging or in warden/workspaces moves to allmyram-stage here (find -type d
  # never matches a symlink, so nothing is followed).
  chgrp allmyram-stage "$lib/staging"
  chmod 2770 "$lib/staging"
  find "$lib/staging" "$lib/warden/workspaces" -mindepth 1 -maxdepth 1 -type d -group allmyram-warden \
    -exec chgrp allmyram-stage {} + -exec chmod g+s {} +
  # containerd writes the CRI logs as root; the default ACL keeps them readable
  # by the warden and the runner. On the root itself the runner only needs to
  # pass through: it opens a run's log by the path the warden reports and never
  # lists the root, so its entry there is x and the mask, recomputed by setfacl,
  # stays --x, matching the 0711 above.
  setfacl -m u:allmyram-runner:x \
    -m d:u:allmyram-warden:rX -m d:u:allmyram-runner:rX "$lib/warden/logs"
fi

echo "== binaries"
install -o root -g root -m 0755 "$bin_dir/allmyram" "$bin_dir/allmyram-warden" /usr/local/bin/
# Copied first, so the file checked is the file unpacked.
cp "$bin_dir/gvisor.tar.zstd" "$tmp/gvisor.tar.zstd"
echo "$gvisor_sha512  $tmp/gvisor.tar.zstd" | sha512sum -c --quiet - || die "gvisor.tar.zstd does not match the pinned sha512"
mkdir "$tmp/gvisor"
tar --zstd -xf "$tmp/gvisor.tar.zstd" -C "$tmp/gvisor"
# runsc finds its sidecar binaries in gvisor-bin/ next to itself.
install -o root -g root -m 0755 "$tmp/gvisor/runsc" "$tmp/gvisor/containerd-shim-runsc-v1" /usr/local/bin/
rm -rf /usr/local/bin/gvisor-bin.new
cp -r "$tmp/gvisor/gvisor-bin" /usr/local/bin/gvisor-bin.new
chown -R root:root /usr/local/bin/gvisor-bin.new
chmod -R go-w /usr/local/bin/gvisor-bin.new
rm -rf /usr/local/bin/gvisor-bin
mv /usr/local/bin/gvisor-bin.new /usr/local/bin/gvisor-bin
/usr/local/bin/runsc --version | head -1

echo "== containerd"
config=/etc/containerd/config.toml
sed "s/@ALLMYRAM_WARDEN_GID@/$warden_gid/" "$here/containerd-cri-1.7.toml" > "$config.new"
containerd -c "$config.new" config dump >/dev/null || { rm -f "$config.new"; die "the rendered containerd config does not parse; $config is unchanged"; }
if [[ -f $config ]] && cmp -s "$config" "$config.new"; then
  rm -f "$config.new"
  echo "$config unchanged"
else
  if [[ -f $config && ! -f $config.before-allmyram-install ]]; then
    cp "$config" "$config.before-allmyram-install"
  fi
  [[ -f $config ]] && cp "$config" "$config.previous"
  mv -f "$config.new" "$config"
  if ! systemctl restart containerd || ! systemctl is-active --quiet containerd; then
    if [[ -f $config.previous ]]; then
      echo "containerd did not come back with the new config; restoring the previous one" >&2
      mv -f "$config.previous" "$config"
    else
      # There was no config before: containerd ran on its built-in defaults,
      # which only a missing file gives back.
      echo "containerd did not come back with the new config; removing it so containerd runs on its defaults again" >&2
      rm -f "$config"
    fi
    systemctl restart containerd
    exit 1
  fi
  rm -f "$config.previous"
fi
systemctl enable --quiet containerd
install -o root -g root -m 0644 "$here/05-allmyram-egress.conflist" /etc/cni/net.d/

echo "== configs"
install -o root -g root -m 0644 "$here/egress.nft" "$etc/egress.nft"
if [[ -n $registries_in ]]; then
  install -o root -g root -m 0644 "$registries_in" "$etc/registries"
fi
registries_line=""
if [[ -f $etc/registries ]]; then
  registries_line=",
  \"registries\": $(registries_list "$etc/registries")"
fi
# The warden's config is root-owned: its registry list is the owner's policy,
# and nothing in it may come from the runner.
if [[ $vm == yes ]]; then
  staging_root=$share/staging workspace_root=$lib/warden/workspaces log_root=$share/logs warden_allowed_uid=$allowed_uid
  vm_line=",
  \"in_runner_vm\": true"
else
  staging_root=$lib/staging workspace_root=$lib/warden/workspaces log_root=$lib/warden/logs warden_allowed_uid=$runner_uid
  vm_line=""
fi
cat > "$etc/warden.json.new" <<EOF
{
  "socket": "$warden_socket",
  "cri_socket": "/run/containerd/containerd.sock",
  "cgroup_root": "$service_cgroup/jobs",
  "self_cgroup": "$service_cgroup/warden",
  "staging_root": "$staging_root",
  "workspace_root": "$workspace_root",
  "log_root": "$log_root",
  "allowed_uid": $warden_allowed_uid,
  "runner_uid": $runner_uid,
  "runner_gid": $runner_gid$registries_line$vm_line
}
EOF
chmod 0644 "$etc/warden.json.new"
mv -f "$etc/warden.json.new" "$etc/warden.json"

# configure_runner sets up the runner's identity and config, and sets
# runner_ready. --vm has no runner and does not call it.
runner_ready=no
configure_runner() {
# Runner identity. The host key is readable only by allmyram-runner.
if [[ -n $key_in ]]; then
  # A certificate names one key; a different key makes the stored one
  # useless. The same key with a new comment or layout keeps it.
  if [[ -f $host_key && -z $cert_in && -f $host_cert ]]; then
    if ! old_id=$(key_identity "$host_key"); then
      rm -f "$host_cert"
      echo "could not read the old host key to compare: removed the old host certificate; sign the new key"
    elif [[ $old_id != "$key_in_id" ]]; then
      rm -f "$host_cert"
      echo "the host key changed: removed the old host certificate; sign the new key"
    fi
  fi
  install -o root -g allmyram-runner -m 0640 "$tmp/host-key-in" "$host_key"
  install -o root -g root -m 0644 "$tmp/host-key-in.pub" "$host_key.pub"
elif [[ ! -f $host_key ]]; then
  /usr/local/bin/allmyram keygen --out "$host_key" >/dev/null
fi
chown root:allmyram-runner "$host_key"
chmod 0640 "$host_key"
chmod 0644 "$host_key.pub"
[[ -n $name ]] && echo "$name" > "$etc/runner-name"
name=$(cat "$etc/runner-name")
[[ -n $ca_pub ]] && install -o root -g root -m 0644 "$ca_pub" "$etc/ca.pub"
[[ -n $cert_in ]] && install -o root -g root -m 0644 "$cert_in" "$host_cert"
[[ -n $peer ]] && echo "$peer" > "$etc/tailnet-peer"
if [[ ${#allowed[@]} -gt 0 ]]; then
  printf '%s\n' "${allowed[@]}" > "$etc/allowed-clients"
fi
runner_ready=yes
for f in ca.pub runner-host-key-cert.pub tailnet-peer allowed-clients; do
  [[ -s $etc/$f ]] || runner_ready=no
done
if [[ $runner_ready == yes ]]; then
  allowed_json=$(sed 's/.*/"&"/' "$etc/allowed-clients" | paste -sd, -)
  cat > "$etc/runner.json.new" <<EOF
{
  "name": "$name",
  "state_dir": "$lib/runner/state",
  "repo_dir": "$lib/runner/repos",
  "staging_root": "$lib/staging",
  "workspace_root": "$lib/warden/workspaces",
  "warden_socket": "$warden_socket",
  "egress_check_tailnet_peer": "$(cat "$etc/tailnet-peer")",
  "allowed": [$allowed_json],
  "ca_public_key": "$etc/ca.pub",
  "host_key": "$host_key",
  "host_cert": "$host_cert"
}
EOF
  chown root:allmyram-runner "$etc/runner.json.new"
  chmod 0640 "$etc/runner.json.new"
  mv -f "$etc/runner.json.new" "$etc/runner.json"
fi
}
# An if, not ||: set -e is ignored in a function called from an || list.
if [[ $vm == no ]]; then
  configure_runner
fi

echo "== services"
install -o root -g root -m 0644 "$here/allmyram.slice" "$here/allmyram-egress.service" \
  "$here/allmyram-warden.service" /etc/systemd/system/
units=(allmyram-egress allmyram-warden)
if [[ $vm == yes ]]; then
  # The VM has no allmyram-stage group and no runner/ directory: left in the
  # warden's unit, SupplementaryGroups=allmyram-stage fails the start and a
  # missing InaccessiblePaths= entry fails its mount namespace. The warden
  # reaches the share through allmyram-share instead. The capabilities let it
  # copy a run's workspace from the share to allmyram-job's ownership and
  # remove it whatever the job did to its modes. The base unit's empty
  # CapabilityBoundingSet= comes first, so these three are the whole set;
  # they are ambient because the warden runs as allmyram-warden.
  install -d -o root -g root -m 0755 /etc/systemd/system/allmyram-warden.service.d
  cat > /etc/systemd/system/allmyram-warden.service.d/vm.conf <<EOF
[Service]
SupplementaryGroups=
SupplementaryGroups=allmyram-share
InaccessiblePaths=
CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
AmbientCapabilities=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
EOF
  chmod 0644 /etc/systemd/system/allmyram-warden.service.d/vm.conf
  # A VM stopped under a run can leave CNI's cached result for the run's pod
  # empty (written, never flushed). containerd's CNI DEL then fails on it, so
  # the warden can never remove that pod, nor sweep its workspace. After a
  # boot no pod's network survives, so allmyram's cached results are all
  # stale: systemd-tmpfiles-setup removes them at boot, before containerd
  # starts. Other CNI users' results are left alone.
  cat > /etc/tmpfiles.d/allmyram-cni.conf <<'EOF'
# allmyram (install.sh --vm): drop the egress network's cached CNI results at
# boot; a crashed VM can leave them empty, which makes its pods unremovable.
r! /var/lib/cni/results/allmyram-egress-*
EOF
  chmod 0644 /etc/tmpfiles.d/allmyram-cni.conf
  sed "s|@SHARE@|$share|" "$here/allmyram-proxy.service" > "$tmp/allmyram-proxy.service"
  install -o root -g root -m 0644 "$tmp/allmyram-proxy.service" /etc/systemd/system/
  units+=(allmyram-proxy)
else
  install -o root -g root -m 0644 "$here/allmyram-runner.service" /etc/systemd/system/
fi
systemctl daemon-reload
if [[ $vm == yes ]]; then
  : # no runner here to start or stop
elif [[ $runner_ready == yes ]]; then
  units+=(allmyram-runner)
else
  systemctl disable --quiet --now allmyram-runner 2>/dev/null || true
fi
systemctl enable --quiet "${units[@]}"
# One transaction, so each unit restarts once, in dependency order: egress,
# then the warden (Type=notify: started once its socket takes connections),
# then the runner.
if ! systemctl restart "${units[@]}"; then
  for u in "${units[@]}"; do
    journalctl -u "$u" -n 10 --no-pager >&2 || true
  done
  die "restarting ${units[*]} failed"
fi

if [[ $vm == yes ]]; then
  echo
  echo "== status"
  vm_ok=yes
  for u in "${units[@]}"; do
    state=$(systemctl is-active "$u" || true)
    printf '%-16s %s\n' "$u" "$state"
    [[ $state == active ]] || vm_ok=no
  done
  [[ $vm_ok == yes ]] && exit 0
  for u in "${units[@]}"; do
    journalctl -u "$u" -n 10 --no-pager >&2 || true
  done
  exit 1
fi

if [[ $runner_ready == yes ]]; then
  # Only the runner started just now counts: earlier runs logged their own
  # self-checks. Its journal entries carry this invocation's ID.
  invocation=$(systemctl show -p InvocationID --value allmyram-runner)
  [[ $invocation =~ ^[0-9a-f]{32}$ ]] || die "allmyram-runner has no invocation ID after its start ($invocation)"
  runner_log() { journalctl "_SYSTEMD_INVOCATION_ID=$invocation" --no-pager -o cat; }
  echo "waiting up to 5 minutes for the runner's egress self-check (it pulls a probe image the first time)"
  # Only the summary line or "egress self-check could not run" ends the
  # wait, matched as the line's message: the runner logs through Go's
  # default slog handler, "YYYY/MM/DD hh:mm:ss LEVEL message key=value...",
  # which quotes any value holding a newline. So a client's string, which
  # only ever appears as a value, can't pass for the verdict, and neither
  # can a refusal logging err="egress self-check has not passed". The
  # journal is captured whole, not piped to grep: under pipefail, grep -q
  # exiting at the first match makes journalctl fail with SIGPIPE.
  line_start='^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} (INFO|ERROR) egress self-check'
  self_check="did not report within 5 minutes"
  for _ in $(seq 300); do
    log=$(runner_log)
    if grep -Eq "$line_start passed=true( |\$)" <<<"$log"; then
      self_check=passed
      break
    elif grep -Eq "$line_start (passed=false( |\$)|could not run)" <<<"$log"; then
      self_check=failed
      break
    fi
    if ! systemctl is-active --quiet allmyram-runner; then
      self_check="not reached: the runner stopped"
      break
    fi
    sleep 1
  done
  sleep 2 # the per-check lines follow the summary line
  runner_log | grep -E 'egress self-check|tailcat listening|error|ERROR' || true
else
  self_check="not run: the runner is not configured"
  echo
  echo "The runner is not configured yet. Its host public key, to sign on the owner's laptop:"
  echo
  cat "$host_key.pub"
  echo
  echo "Save that line as $name-host.pub on the laptop, then there:"
  echo "  allmyram ca sign-host --ca <CA dir> --key $name-host.pub --name $name"
  echo "Copy $name-host-cert.pub and the CA's ca.pub here and rerun:"
  echo "  sudo bash $0 --ca-pub ca.pub --host-cert $name-host-cert.pub --allowed <allmyram client-key output> --tailnet-peer <laptop tailnet IP>"
fi

echo
echo "== status"
for u in allmyram-egress allmyram-warden allmyram-runner; do
  printf '%-16s %s\n' "$u" "$(systemctl is-active "$u" || true)"
done
# The runner in allmyram-warden (containerd's socket group) would hold root
# through containerd. Checked in the group file and in the running process.
runner_pid=$(systemctl show -p MainPID --value allmyram-runner)
in_warden_group() {
  [[ " $(id -nG allmyram-runner) " == *" allmyram-warden "* ]] && return 0
  [[ $runner_pid =~ ^[1-9][0-9]*$ ]] &&
    awk -v g="$warden_gid" '/^Groups:/ { for (i = 2; i <= NF; i++) if ($i == g) found = 1 } END { exit !found }' "/proc/$runner_pid/status"
}
if in_warden_group; then
  die "allmyram-runner is in group allmyram-warden, containerd's socket group, which is root-equivalent; remove it (gpasswd -d allmyram-runner allmyram-warden, and any SupplementaryGroups= naming it) and rerun"
fi
other_members=$(getent group allmyram-warden | cut -d: -f4)
if [[ -n $other_members ]]; then
  echo "note: group allmyram-warden (containerd's socket, root-equivalent) also has: $other_members" >&2
fi
ps -eo user:20,comm | grep allmyram || true
echo "egress self-check: $self_check"
if [[ $runner_ready != yes ]]; then
  exit 2
fi
echo
echo "The runner's tailcat address (a secret; give it to the client once):"
echo "  sudo cat $lib/runner/state/tailcat-key.json.addr"
echo "Its log: sudo journalctl -u allmyram-runner"
[[ $self_check == passed ]] || exit 1
