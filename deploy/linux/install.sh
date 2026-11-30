#!/usr/bin/env bash
# Install an allmyram runner on a Debian 13 host. This is the one step that
# runs as root; afterwards nothing allmyram ships runs as root: the runner runs
# as allmyram-runner and the warden (the only part that reaches containerd) as
# allmyram-warden. See docs/how-to/add-a-linux-runner.md for the owner's steps
# around it.
#
#   sudo bash install.sh [--name NAME --join] [flags]
#
# Run it from a directory holding this script's siblings from deploy/linux/,
# the binaries from `just build-linux` (allmyram, allmyram-warden) and gVisor's
# release tarball (gvisor.tar.zstd, checked against the sha512 pinned below).
# --bin-dir points elsewhere for the binaries and tarball.
#
# Flags (--name, --host-key and --registries are stored, so a rerun without
# them keeps them; --join and --tailnet-peer are not repeated by a rerun, see
# each):
#   --join                join the owner's hoard by invite. On the laptop run
#                         `allmyram invite`; this script asks for the invite
#                         (on the terminal, or one line of stdin), checks its
#                         form before changing anything, and later runs
#                         `allmyram join` as allmyram-runner: compare the
#                         fingerprint it shows with the laptop's, and approve
#                         on the laptop. Root then verifies the trust bundle
#                         the join produced and writes /etc/allmyram/trust.json
#                         (owner key, allowed client node keys, tailnet peer)
#                         through `allmyram install-step write-trust`. Not
#                         stored: pass it on every join and every rejoin (a
#                         new owner key, say). A rejoin replaces trust.json, so
#                         the tailnet peer goes back to the laptop's IP unless
#                         --tailnet-peer comes again. If a rejoin fails before
#                         it changes anything, the runner is started again with
#                         its previous trust. The invite is never an argument,
#                         so `ps` and shell history cannot show it.
#   --name NAME           runner name, the host certificate's principal
#                         (default: the short hostname)
#   --host-key FILE       use this host private key (and its public half,
#                         FILE.pub) instead of generating one; a new host key
#                         needs a new join, so the stored host certificate is
#                         dropped
#   --tailnet-peer ADDR   another tailnet machine that is up, for the egress
#                         self-check to prove jobs cannot reach, instead of
#                         the laptop the invite names; with --join it goes
#                         into the new trust.json, without it into the
#                         existing one. It lives in trust.json, so it is kept
#                         by reruns without --join but not by a rejoin
#   --registries FILE     the owner's registry allowlist, one host[:port] per
#                         line (# comments allowed), kept as
#                         /etc/allmyram/registries; without one the warden's
#                         defaults apply (delete that file and rerun to return
#                         to them)
#   --bin-dir DIR         where allmyram, allmyram-warden and gvisor.tar.zstd
#                         are (default: this script's directory)
#
# Removed: --ca-pub, --host-cert and --allowed. Join with --join instead. A
# host installed before --join existed keeps its old runner.json, which the
# runner refuses, and the runner stays stopped until the host joins.
#
# Without a join (given now or on an earlier run) everything but the runner is
# installed, and the script says what to do next.
#
# Exit status: 0 when the runner's egress self-check passed; 1 on any failure,
# including a self-check that failed, could not run or did not report within
# 5 minutes; 2 when everything but the runner is installed (it awaits a join).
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
# config.toml.before-allmyram-install);
# /etc/containerd/allmyram-runsc.toml (gVisor's settings for allmyram's
# pods); /etc/cni/net.d/05-allmyram-egress.conflist;
# /usr/local/bin/{allmyram,allmyram-warden,runsc,containerd-shim-runsc-v1,gvisor-bin/};
# /etc/allmyram (trust.json is root-owned and written only by `allmyram
# install-step`); /var/lib/allmyram (a join saves the host certificate and
# revocations in runner/state, as allmyram-runner); four units in
# /etc/systemd/system.
# /var/lib/allmyram/staging and /var/lib/allmyram/warden/workspaces must stay
# on one mount, on the host and in the warden's namespace: the warden renames
# workspaces between them.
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
#   rm /etc/containerd/allmyram-runsc.toml
#   rm -r /etc/allmyram /var/lib/allmyram
#   rm -r /usr/local/bin/{allmyram,allmyram-warden,runsc,containerd-shim-runsc-v1,gvisor-bin}
#   userdel allmyram-runner; userdel allmyram-warden   (keep the group if a
#   developer still uses it: deploy/linux/dev-host.sh); groupdel allmyram-stage
set -euo pipefail

die() { echo "install.sh: $*" >&2; exit 1; }

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# gVisor release-20261116.0, the release the experiments used:
# https://storage.googleapis.com/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd
# and the aarch64 build:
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
state_cert=$lib/runner/state/host-cert.pub

name="" key_in="" peer="" registries_in="" bin_dir="$here" join=no
while [[ $# -gt 0 ]]; do
  case $1 in
    --name) name=${2:?--name needs a value}; shift 2 ;;
    --join) join=yes; shift ;;
    --ca-pub|--host-cert|--allowed) die "$1 removed: join with --join instead (see docs/how-to/add-a-linux-runner.md)" ;;
    --host-key) key_in=${2:?--host-key needs a file}; shift 2 ;;
    --tailnet-peer) peer=${2:?--tailnet-peer needs an address}; shift 2 ;;
    --registries) registries_in=${2:?--registries needs a file}; shift 2 ;;
    --bin-dir) bin_dir=${2:?--bin-dir needs a directory}; shift 2 ;;
    --vm) die "the Mac runner's VM is an image now (deploy/vmimage)" ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

[[ $EUID -eq 0 && -n ${SUDO_USER:-} ]] || die "run with sudo: sudo bash $0 [flags]"

# The invite comes before anything else, so a bad paste fails before packages
# are installed. It is read, never taken as an argument, and only ever passed
# on through pipes, never written to a file.
invite=""
if [[ $join == yes ]]; then
  [[ -f $bin_dir/allmyram ]] || die "$bin_dir/allmyram is missing (see --bin-dir)"
  if [[ -t 0 ]]; then read -r -p "Invite: " invite </dev/tty || die "no invite read from the terminal"; else read -r invite || true; fi
  [[ -n $invite ]] || die "no invite given; run allmyram invite on the laptop and paste it"
  printf '%s\n' "$invite" | "$bin_dir/allmyram" install-step check-invite || die "that is not a valid invite; run allmyram invite on the laptop for a new one"
fi

# Check every input before changing anything.
[[ -n $gvisor_sha512 ]] || die "no pinned gVisor sha512 for $(uname -m); only x86_64 and aarch64 are supported"
for f in allmyram allmyram-warden gvisor.tar.zstd; do
  [[ -f $bin_dir/$f ]] || die "$bin_dir/$f is missing (see --bin-dir)"
done
unit_files=(allmyram.slice allmyram-egress.service allmyram-warden.service allmyram-runner.service)
for f in "${unit_files[@]}" egress.nft 05-allmyram-egress.conflist containerd-cri-1.7.toml allmyram-runsc.toml; do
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
if [[ -z $name && ! -f $etc/runner-name ]]; then
  name=$(hostname -s)
fi
if [[ -n $name ]] && ! [[ $name =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]]; then
  die "runner name $name must be a DNS label (lowercase letters, digits, hyphens); pass --name"
fi
if [[ -n $peer ]]; then
  command -v python3 >/dev/null || die "python3 is needed to check --tailnet-peer"
  python3 -I -c 'import ipaddress, sys; ipaddress.ip_address(sys.argv[1])' "$peer" 2>/dev/null ||
    die "--tailnet-peer $peer is not an IP address"
fi
if [[ -n $peer && $join == no && ! -f $etc/trust.json ]]; then
  die "--tailnet-peer changes the trust settings of a joined runner; this one has not joined: add --join"
fi
for f in "$key_in" "$registries_in"; do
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

echo "== directories"
# One directory per owner. staging and warden/workspaces must stay on one
# mount, both on the host and inside the warden's namespace (hence its single
# ReadWritePaths=/var/lib/allmyram): the warden moves a run's workspace
# between them with rename(2), which fails with EXDEV across mounts. The
# runner's unit has the same single entry: it renames a published pad from
# staging into runner/pads.
install -d -o root -g root -m 0755 "$lib" "$etc"
install -d -o allmyram-runner -g allmyram-runner -m 0700 "$lib/runner" "$lib/runner/state" "$lib/runner/repos" "$lib/runner/pads"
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
# gVisor's settings, which containerd's config names (ConfigPath). The shim
# reads the file each time it starts a pod, so it is in place before
# containerd restarts, and a change to it alone needs no restart.
install -o root -g root -m 0644 "$here/allmyram-runsc.toml" /etc/containerd/allmyram-runsc.toml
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
cat > "$etc/warden.json.new" <<EOF
{
  "socket": "$warden_socket",
  "cri_socket": "/run/containerd/containerd.sock",
  "cgroup_root": "$service_cgroup/jobs",
  "self_cgroup": "$service_cgroup/warden",
  "staging_root": "$lib/staging",
  "workspace_root": "$lib/warden/workspaces",
  "log_root": "$lib/warden/logs",
  "allowed_uid": $runner_uid,
  "runner_uid": $runner_uid,
  "runner_gid": $runner_gid$registries_line
}
EOF
chmod 0644 "$etc/warden.json.new"
mv -f "$etc/warden.json.new" "$etc/warden.json"

# configure_runner sets up the runner's identity and config, and sets
# runner_ready.
runner_ready=no
configure_runner() {
# Runner identity. The host key is readable only by allmyram-runner.
if [[ -n $key_in ]]; then
  # A host certificate names one key; a different key makes the stored one
  # useless. The same key with a new comment or layout keeps it.
  if [[ -f $host_key && -f $state_cert ]]; then
    if ! old_id=$(key_identity "$host_key"); then
      rm -f "$state_cert"
      echo "could not read the old host key to compare: removed the old host certificate; the runner must rejoin (--join)"
    elif [[ $old_id != "$key_in_id" ]]; then
      rm -f "$state_cert"
      echo "the host key changed: removed the old host certificate; the runner must rejoin (--join)"
    fi
  fi
  install -o root -g allmyram-runner -m 0640 "$tmp/host-key-in" "$host_key"
  install -o root -g root -m 0644 "$tmp/host-key-in.pub" "$host_key.pub"
elif [[ ! -f $host_key ]]; then
  /usr/local/bin/allmyram install-step host-key --out "$host_key" >/dev/null
fi
chown root:allmyram-runner "$host_key"
chmod 0640 "$host_key"
chmod 0644 "$host_key.pub"
[[ -n $name ]] && echo "$name" > "$etc/runner-name"
name=$(cat "$etc/runner-name")

if [[ $join == yes ]]; then
  echo "== join"
  # Nothing may serve while the trust settings change. A runner that was
  # configured before this run is started again if the join fails before it
  # changed anything (the host certificate is the first thing a join saves).
  was_ready=no
  [[ -f $etc/trust.json && -f $state_cert ]] && was_ready=yes
  cert_before=$(cksum 2>/dev/null < "$state_cert" || true)
  systemctl stop allmyram-runner 2>/dev/null || true
  join_failed() {
    local cert_now
    cert_now=$(cksum 2>/dev/null < "$state_cert" || true)
    if [[ $was_ready == yes && $cert_now == "$cert_before" ]]; then
      systemctl start allmyram-runner || true
      die "$1; nothing changed, so the runner was started again with its previous trust. Run allmyram invite on the laptop for a new invite and rerun with --join"
    elif [[ $was_ready == yes ]]; then
      die "$1; the join already replaced the host certificate, so the runner stays stopped. Run allmyram invite on the laptop for a new invite and rerun with --join"
    fi
    die "$1; the runner was not configured and is not running. Run allmyram invite on the laptop for a new invite and rerun with --join"
  }
  # The join runs as allmyram-runner, so no network-facing code runs as root.
  # The invite goes in by pipe, never a here-string, which bash writes to a
  # temp file. The fingerprint and progress go to the terminal; the signed
  # trust bundle goes to a file only root can read.
  printf '%s\n' "$invite" |
    runuser -u allmyram-runner -- /usr/local/bin/allmyram join --name "$name" --host-key "$host_key" \
      --state-dir "$lib/runner/state" --trust-file "$etc/trust.json" >"$tmp/bundle" ||
    join_failed "the join failed"
  # Root checks the bundle against the invite and writes trust.json itself.
  printf '%s\n' "$invite" |
    /usr/local/bin/allmyram install-step write-trust --etc "$etc" --name "$name" --host-key "$host_key.pub" \
      --bundle "$tmp/bundle" ${peer:+--tailnet-peer "$peer"} ||
    join_failed "the trust bundle was refused (trust.json is unchanged)"
  chown root:allmyram-runner "$etc/trust.json"
  # What a join replaces. A runner installed before --join existed has these.
  rm -f "$etc/ca.pub" "$etc/runner-host-key-cert.pub" "$etc/allowed-clients" "$etc/tailnet-peer"
elif [[ -n $peer ]]; then
  /usr/local/bin/allmyram install-step set-tailnet-peer --etc "$etc" "$peer"
  chown root:allmyram-runner "$etc/trust.json"
fi
invite=""

runner_ready=no
if [[ -f $etc/trust.json && -f $state_cert ]]; then
  runner_ready=yes
  cat > "$etc/runner.json.new" <<EOF
{
  "name": "$name",
  "state_dir": "$lib/runner/state",
  "repo_dir": "$lib/runner/repos",
  "pads_root": "$lib/runner/pads",
  "staging_root": "$lib/staging",
  "workspace_root": "$lib/warden/workspaces",
  "warden_socket": "$warden_socket",
  "trust_file": "$etc/trust.json",
  "host_key": "$host_key",
  "jobs_cgroup": "$service_cgroup/jobs",
  "warden_cgroup": "$service_cgroup/warden"
}
EOF
  chown root:allmyram-runner "$etc/runner.json.new"
  chmod 0640 "$etc/runner.json.new"
  mv -f "$etc/runner.json.new" "$etc/runner.json"
fi
}
configure_runner

echo "== services"
install -o root -g root -m 0644 "$here/allmyram.slice" "$here/allmyram-egress.service" \
  "$here/allmyram-warden.service" /etc/systemd/system/
units=(allmyram-egress allmyram-warden)
install -o root -g root -m 0644 "$here/allmyram-runner.service" /etc/systemd/system/
systemctl daemon-reload
if [[ $runner_ready == yes ]]; then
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
  echo "The runner has not joined the owner's hoard yet. On the laptop run:"
  echo "  allmyram invite"
  echo "then here, pasting the invite when asked:"
  echo "  sudo bash $0 --name $name --join"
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
echo "Its log: sudo journalctl -u allmyram-runner"
[[ $self_check == passed ]] || exit 1
