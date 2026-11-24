#!/usr/bin/env bash
# Install an allmyram runner on an Apple-silicon Mac, as the Mac's owner: no
# sudo, nothing outside ~/Library (and nothing in another Lima's home). The
# runner runs as a LaunchAgent and keeps its sandboxes in a Lima VM of its
# own, built from the files this installs. See deploy/macos/README.md.
#
#   bash deploy/macos/install.sh --limactl /opt/homebrew/bin/limactl [flags]
#
# Run it from a checkout, after building what it installs:
#   just build-darwin build-linux-arm64
#   curl -fsSLo dist/linux-arm64/gvisor.tar.zstd \
#     https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd
# It checks gvisor.tar.zstd against the aarch64 sha512 pinned in
# deploy/linux/install.sh, which the VM's own install checks again.
#
# Flags (each stored under ~/Library/Application Support/allmyram, so a rerun
# without them keeps them):
#   --limactl PATH        absolute path of limactl (Lima 2.0 or later). The
#                         runner never searches PATH or reads ~/.lima.
#   --name NAME           runner name, the host certificate's principal
#                         (default: the short hostname, lowercased)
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
#                         line (# comments allowed), kept as <state>/registries
#                         and given to the VM's warden; without one the
#                         warden's defaults apply (delete that file and rerun
#                         to return to them)
#   --dist DIR            where the builds are (default: dist/ in this checkout):
#                         darwin-arm64/allmyram and
#                         linux-arm64/{allmyram,allmyram-warden}
#   --gvisor FILE         gVisor's aarch64 tarball (default:
#                         DIR/linux-arm64/gvisor.tar.zstd)
#
# Without --ca-pub, --host-cert, --allowed and --tailnet-peer (given now or on
# an earlier run) everything but the agent is installed, and the script prints
# the host public key to sign and the next command.
#
# Exit status: 0 when the runner's egress self-check passed; 1 on any failure,
# including a self-check that failed, could not run or did not report within
# 5 minutes; 2 when everything but the agent is installed (it awaits its
# certificate and the inputs above).
#
# It is idempotent: a rerun replaces the binaries and the VM's files and
# restarts the agent. The runner stops its running jobs and the VM on the way
# down (up to 2 minutes), reconciles on start, and rebuilds the VM when its
# template or files changed.
#
# For tests only: ALLMYRAM_INSTALL_NO_LAUNCHD=1 writes every file but never
# calls launchctl, waits for no self-check and exits 0 after the files are
# written (2 if the runner is not configured), so the file generation can be
# tried with HOME pointing at a scratch directory.
#
# What it changes, all under $HOME: Library/Application Support/allmyram/
# (bin/, vm-bin/, repos/, the config and keys; the runner adds lima/,
# vm-share/ and runs/), Library/LaunchAgents/name.allmyram.runner.plist and
# Library/Logs/allmyram/.
#
# Undo:
#   launchctl bootout gui/$(id -u)/name.allmyram.runner
#   rm ~/Library/LaunchAgents/name.allmyram.runner.plist
#   rm -r ~/Library/Logs/allmyram "$HOME/Library/Application Support/allmyram"
# (the state directory holds the VM, so removing it removes the VM)
set -euo pipefail

die() { echo "install.sh: $*" >&2; exit 1; }

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
linux_dir=$(cd "$here/../linux" && pwd)
label=name.allmyram.runner
no_launchd=${ALLMYRAM_INSTALL_NO_LAUNCHD:-}

state="$HOME/Library/Application Support/allmyram"
log_dir="$HOME/Library/Logs/allmyram"
agent_plist="$HOME/Library/LaunchAgents/$label.plist"
log=$log_dir/runner.log
host_key=$state/runner-host-key
host_cert=$state/runner-host-key-cert.pub
domain="gui/$(id -u)"

limactl_in="" name="" ca_pub="" cert_in="" key_in="" peer="" registries_in=""
dist="$here/../../dist" gvisor=""
allowed=()
while [[ $# -gt 0 ]]; do
  case $1 in
    --limactl) limactl_in=${2:?--limactl needs a path}; shift 2 ;;
    --name) name=${2:?--name needs a value}; shift 2 ;;
    --ca-pub) ca_pub=${2:?--ca-pub needs a file}; shift 2 ;;
    --host-cert) cert_in=${2:?--host-cert needs a file}; shift 2 ;;
    --host-key) key_in=${2:?--host-key needs a file}; shift 2 ;;
    --allowed) allowed+=("${2:?--allowed needs a node key}"); shift 2 ;;
    --tailnet-peer) peer=${2:?--tailnet-peer needs an address}; shift 2 ;;
    --registries) registries_in=${2:?--registries needs a file}; shift 2 ;;
    --dist) dist=${2:?--dist needs a directory}; shift 2 ;;
    --gvisor) gvisor=${2:?--gvisor needs a file}; shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

# Check every input before changing anything.
[[ $EUID -ne 0 ]] || die "run as the Mac's owner, not root or with sudo: the runner and its VM belong to one user"
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die "this installs on an Apple-silicon Mac; for Linux use deploy/linux/install.sh"
# $HOME goes into the plist, which the script fills in with sed, and the JSON
# config; plain path characters keep both safe.
[[ $state =~ ^[A-Za-z0-9._/\ -]+$ ]] || die "\$HOME ($HOME) holds characters other than letters, digits, space and . _ / -; they would need escaping in the plist and config"
[[ -d $dist ]] || die "$dist is not a directory (see --dist)"
dist=$(cd "$dist" && pwd)
[[ -n $gvisor ]] || gvisor=$dist/linux-arm64/gvisor.tar.zstd
darwin_binary=$dist/darwin-arm64/allmyram
for f in "$darwin_binary" "$dist/linux-arm64/allmyram" "$dist/linux-arm64/allmyram-warden"; do
  [[ -f $f ]] || die "$f is missing (just build-darwin build-linux-arm64, or see --dist)"
done
[[ -f $gvisor ]] || die "$gvisor is missing: curl -fsSLo $gvisor https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd"
vm_files=(install.sh allmyram.slice allmyram-egress.service allmyram-warden.service allmyram-proxy.service
  egress.nft 05-allmyram-egress.conflist containerd-cri-1.7.toml)
for f in "${vm_files[@]}"; do
  [[ -f $linux_dir/$f ]] || die "$linux_dir/$f is missing"
done
# The one pin lives in the Linux install, which checks it again in the VM.
gvisor_sha512=$(sed -n 's/^  aarch64) gvisor_sha512=\([0-9a-f]\{128\}\) ;;$/\1/p' "$linux_dir/install.sh")
[[ -n $gvisor_sha512 ]] || die "cannot find the aarch64 gVisor sha512 in $linux_dir/install.sh"

if [[ -z $limactl_in && -f $state/limactl ]]; then
  limactl_in=$(cat "$state/limactl")
fi
[[ -n $limactl_in ]] || die "--limactl PATH is required (the absolute path of limactl, e.g. /opt/homebrew/bin/limactl)"
[[ $limactl_in == /* && $limactl_in =~ ^[A-Za-z0-9._/\ +@-]+$ ]] || die "--limactl $limactl_in must be an absolute path of plain characters"
[[ -x $limactl_in && ! -d $limactl_in ]] || die "--limactl $limactl_in is not an executable file"
# The VM's warden socket is <state>/lima/warden.sock, a unix socket path.
[[ ${#state} -le 80 ]] || die "$state is too long: the VM's warden socket under it would exceed a unix socket path (104 bytes)"

if [[ -z $name && ! -f $state/runner-name ]]; then
  name=$(hostname -s | tr '[:upper:]' '[:lower:]')
fi
if [[ -n $name ]] && ! [[ $name =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]]; then
  die "runner name $name must be a DNS label (lowercase letters, digits, hyphens); pass --name"
fi
for k in "${allowed[@]}"; do
  [[ $k =~ ^nodekey:[0-9a-f]{64}$ ]] || die "--allowed $k is not a node key (nodekey: and 64 hex digits)"
done
if [[ -n $peer ]]; then
  # The runner parses the address when it starts; this catches a typo now.
  [[ $peer =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ || $peer =~ ^[0-9a-fA-F:]+:[0-9a-fA-F:]*$ ]] ||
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
  # Read once into private copies: what is checked is what gets installed,
  # even if the files given change while the script runs.
  install -m 0600 "$key_in" "$tmp/host-key-in"
  install -m 0644 "$key_in.pub" "$tmp/host-key-in.pub"
  key_in_id=$(key_identity "$tmp/host-key-in") && [[ -n $key_in_id ]] ||
    die "--host-key $key_in: ssh-keygen could not read it; it must be an unencrypted OpenSSH private key"
  [[ $(awk '{print $1, $2; exit}' "$tmp/host-key-in.pub") == "$key_in_id" ]] ||
    die "--host-key $key_in: $key_in.pub is not its public half (the certificate must be signed for the key the runner holds)"
fi
# registries_check FILE dies on a line that is not a registry host[:port].
registries_check() {
  local line re='^[A-Za-z0-9.-]+(:[0-9]+)?$'
  while IFS= read -r line || [[ -n $line ]]; do
    line=${line%%#*}; line=${line//[[:space:]]/}
    [[ -z $line ]] && continue
    [[ $line =~ $re ]] || die "$1: $line is not a registry host[:port]"
  done < "$1"
}
if [[ -n $registries_in ]]; then
  registries_check "$registries_in"
fi
# Read once: the sha512 checked is the file the VM is given.
cp "$gvisor" "$tmp/gvisor.tar.zstd"
echo "$gvisor_sha512  $tmp/gvisor.tar.zstd" | shasum -a 512 -c --quiet - ||
  die "$gvisor does not match the pinned aarch64 sha512 in deploy/linux/install.sh"

# launchd_loaded is true while the agent is known to launchd.
launchd_loaded() { launchctl print "$domain/$label" >/dev/null 2>&1; }

# stop_agent takes the agent down and waits until it is gone: on the way down
# the runner stops its jobs and the VM, which takes up to 2 minutes, and a
# bootstrap before it finishes fails. Nothing below rewrites the runner's
# binary or the VM's files while it runs.
stop_agent() {
  [[ -z $no_launchd ]] || return 0
  launchd_loaded || return 0
  echo "== stopping the running agent (it stops the VM first, up to 2 minutes)"
  launchctl bootout "$domain/$label" || true
  local _
  for _ in $(seq 170); do
    launchd_loaded || return 0
    sleep 1
  done
  die "$label is still loaded 170 seconds after bootout"
}

# install_state_file SRC DEST [MODE] puts a private copy of SRC at DEST.
install_state_file() { install -m "${3:-0600}" "$1" "$2"; }

stop_agent

echo "== directories"
install -d -m 0700 "$state" "$state/bin" "$state/repos"
install -d -m 0755 "$log_dir" "$HOME/Library/LaunchAgents"

echo "== binaries"
# Atomic, so a runner started by launchd's KeepAlive never finds half a file.
install -m 0755 "$darwin_binary" "$state/bin/allmyram.new"
mv -f "$state/bin/allmyram.new" "$state/bin/allmyram"
echo "$limactl_in" > "$state/limactl"

echo "== the VM's files"
# vm_bin_dir: what the runner copies into the VM's share and installs there.
# The runner hashes it, so a rerun with unchanged inputs keeps the VM.
rm -rf "$state/vm-bin.new"
install -d -m 0755 "$state/vm-bin.new"
install -m 0755 "$dist/linux-arm64/allmyram" "$dist/linux-arm64/allmyram-warden" "$state/vm-bin.new/"
install -m 0644 "$tmp/gvisor.tar.zstd" "$state/vm-bin.new/gvisor.tar.zstd"
for f in "${vm_files[@]}"; do
  install -m 0644 "$linux_dir/$f" "$state/vm-bin.new/$f"
done
if [[ -n $registries_in ]]; then
  install_state_file "$registries_in" "$state/registries" 0644
fi
if [[ -f $state/registries ]]; then
  registries_check "$state/registries"
  install -m 0644 "$state/registries" "$state/vm-bin.new/registries"
fi
rm -rf "$state/vm-bin"
mv "$state/vm-bin.new" "$state/vm-bin"

echo "== runner identity"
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
  install -m 0600 "$tmp/host-key-in" "$host_key"
  install -m 0644 "$tmp/host-key-in.pub" "$host_key.pub"
elif [[ ! -f $host_key ]]; then
  "$state/bin/allmyram" keygen --out "$host_key" >/dev/null
fi
chmod 0600 "$host_key"
chmod 0644 "$host_key.pub"
[[ -n $name ]] && echo "$name" > "$state/runner-name"
name=$(cat "$state/runner-name")
[[ -n $ca_pub ]] && install_state_file "$ca_pub" "$state/ca.pub" 0644
[[ -n $cert_in ]] && install_state_file "$cert_in" "$host_cert" 0644
[[ -n $peer ]] && echo "$peer" > "$state/tailnet-peer"
if [[ ${#allowed[@]} -gt 0 ]]; then
  printf '%s\n' "${allowed[@]}" > "$state/allowed-clients"
fi
runner_ready=yes
for f in ca.pub runner-host-key-cert.pub tailnet-peer allowed-clients; do
  [[ -s $state/$f ]] || runner_ready=no
done

if [[ $runner_ready == yes ]]; then
  echo "== config and agent"
  # The lima backend derives staging_root, workspace_root and warden_socket
  # from state_dir and refuses them here (internal/runner LoadConfig).
  allowed_json=$(sed 's/.*/"&"/' "$state/allowed-clients" | paste -sd, -)
  cat > "$state/runner.json.new" <<EOF
{
  "backend": "lima",
  "name": "$name",
  "state_dir": "$state",
  "repo_dir": "$state/repos",
  "limactl": "$limactl_in",
  "vm_bin_dir": "$state/vm-bin",
  "egress_check_tailnet_peer": "$(cat "$state/tailnet-peer")",
  "allowed": [$allowed_json],
  "ca_public_key": "$state/ca.pub",
  "host_key": "$host_key",
  "host_cert": "$host_cert"
}
EOF
  chmod 0600 "$state/runner.json.new"
  mv -f "$state/runner.json.new" "$state/runner.json"
  sed -e "s|@BINARY@|$state/bin/allmyram|" -e "s|@CONFIG@|$state/runner.json|" \
      -e "s|@STATE_DIR@|$state|" -e "s|@LOG_DIR@|$log_dir|" \
      "$here/name.allmyram.runner.plist" > "$agent_plist.new"
  plutil -lint "$agent_plist.new" >/dev/null || { rm -f "$agent_plist.new"; die "the rendered plist does not parse; $agent_plist is unchanged"; }
  mv -f "$agent_plist.new" "$agent_plist"
fi

if [[ $runner_ready != yes ]]; then
  # A runner configured on an earlier run and now missing an input (the
  # certificate was removed) must not keep running with the old config.
  rm -f "$agent_plist"
  echo
  echo "The runner is not configured yet. Its host public key, to sign on the owner's laptop:"
  echo
  cat "$host_key.pub"
  echo
  echo "Save that line as $name-host.pub on the laptop, then there:"
  echo "  allmyram ca sign-host --ca <CA dir> --key $name-host.pub --name $name"
  echo "Copy $name-host-cert.pub and the CA's ca.pub here and rerun:"
  echo "  bash $0 --ca-pub ca.pub --host-cert $name-host-cert.pub --allowed <allmyram client-key output> --tailnet-peer <laptop tailnet IP>"
  exit 2
fi

if [[ -n $no_launchd ]]; then
  echo "ALLMYRAM_INSTALL_NO_LAUNCHD is set: files written, agent not started"
  exit 0
fi

# Only what the runner logs from here on counts: earlier runs logged their
# own self-checks.
log_start=$(wc -c < "$log" 2>/dev/null || echo 0)
runner_log() { [[ -f $log ]] && tail -c +$((log_start + 1)) "$log" || true; }
launchctl bootstrap "$domain" "$agent_plist" ||
  die "launchctl bootstrap $domain failed; the agent needs a logged-in graphical session (not plain ssh)"

echo "waiting up to 5 minutes for the runner's egress self-check (the first VM build takes a minute or more)"
# Only the summary line or "egress self-check could not run" ends the wait,
# matched as the line's message: the runner logs through Go's default slog
# handler, "YYYY/MM/DD hh:mm:ss LEVEL message key=value...", which quotes any
# value holding a newline. So a client's string, which only ever appears as a
# value, can't pass for the verdict.
line_start='^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} (INFO|ERROR) egress self-check'
self_check="did not report within 5 minutes"
for _ in $(seq 300); do
  out=$(runner_log)
  if grep -Eq "$line_start passed=true( |\$)" <<<"$out"; then
    self_check=passed
    break
  elif grep -Eq "$line_start (passed=false( |\$)|could not run)" <<<"$out"; then
    self_check=failed
    break
  fi
  if ! launchd_loaded; then
    self_check="not reached: the agent is not loaded"
    break
  fi
  sleep 1
done
sleep 2 # the per-check lines follow the summary line
runner_log | grep -E 'egress self-check|tailcat listening|error|ERROR' || true

echo
echo "egress self-check: $self_check"
echo
echo "The runner's tailcat address (a secret; give it to the client once):"
echo "  cat \"$state/tailcat-key.json.addr\""
echo "Its log: $log"
[[ $self_check == passed ]] || exit 1
