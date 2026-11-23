#!/usr/bin/env bash
# Remove what allmyram's spike (spike/*.sh, experiments 7, 8 and 13) left on a
# runner host, so install.sh starts from a clean host. Run once on smaug,
# before install.sh:
#
#   sudo bash remove-spike.sh
#
# It is for a host where install.sh has not run yet, and refuses to run once
# allmyram-egress.service is installed. Before that it may be run again: each
# step checks what is there, prints what it removes, and skips what is
# already gone. It removes:
#   - the spike's egress proxy (python3 egress_proxy.py, run as the sudo user);
#   - the runsc debug wrapper (moves runsc.real back over it) and its logs in
#     /var/log/runsc;
#   - /etc/sudoers.d/allmyram-spike;
#   - the spike's CNI configs 10-allmyram.conflist and nerdctl-bridge.conflist
#     (Podman's stay), nerdctl's state, and the bridges allmyram0 and nerdctl0
#     (allmyram-e0 stays: install.sh reuses it);
#   - the spike's nerdctl containers in containerd's "default" namespace;
#   - the cgroup /sys/fs/cgroup/allmyram (refused if a process is in it);
#   - nerdctl and the /opt/cni/bin symlink it needed.
# crictl and /etc/crictl.yaml stay: acceptance checks use `crictl pods`
# (members of group allmyram-helper can use containerd's socket without sudo).
# It leaves the spike's nft tables (install.sh's egress.nft replaces both
# whole; they carry the same names) and /etc/containerd/config.toml (install.sh
# replaces it) alone, and
# keeps deploy/linux/dev-host.sh's setup (group allmyram-helper,
# /var/lib/allmyram-dev).
#
# Undo: rerun the spike's install scripts in spike/.
set -euo pipefail

[[ $EUID -eq 0 && -n ${SUDO_USER:-} ]] || { echo "run with sudo: sudo bash $0" >&2; exit 1; }
if [[ -e /etc/systemd/system/allmyram-egress.service ]]; then
  echo "allmyram is installed here (allmyram-egress.service exists); remove-spike.sh is only for a host before install.sh" >&2
  exit 1
fi
user=$SUDO_USER
bin=/usr/local/bin

removed() { echo "removed: $*"; }

# 1. The spike's egress proxy holds 10.78.0.1:3128, which the runner needs.
if pids=$(pgrep -u "$user" -f 'python3 egress_proxy.py'); then
  ps -o pid,args -p "${pids//$'\n'/,}"
  # shellcheck disable=SC2086 # one pid per word
  kill $pids
  removed "egress proxy (pids $(echo $pids))"
fi

# 2. runsc debug wrapper (enable_runsc_debug.sh --off) and its logs.
if [[ -f $bin/runsc.real ]]; then
  head -3 "$bin/runsc"
  mv -f "$bin/runsc.real" "$bin/runsc"
  removed "runsc debug wrapper ($bin/runsc.real moved back to $bin/runsc)"
fi
if [[ -d /var/log/runsc ]]; then
  echo "/var/log/runsc: $(find /var/log/runsc -mindepth 1 -maxdepth 1 | wc -l) entries, $(du -sh /var/log/runsc | cut -f1)"
  rm -rf /var/log/runsc
  removed /var/log/runsc
fi

# 3. sudo rule.
if [[ -f /etc/sudoers.d/allmyram-spike ]]; then
  cat /etc/sudoers.d/allmyram-spike
  rm -f /etc/sudoers.d/allmyram-spike
  removed /etc/sudoers.d/allmyram-spike
fi

# 4. nerdctl containers, then CNI configs, nerdctl state and bridges.
if command -v ctr >/dev/null; then
  for id in $(ctr -n default containers ls -q 'labels."nerdctl/name"'); do
    echo "$id $(ctr -n default containers info "$id" | grep -m1 '"nerdctl/name"' | tr -d ' ,')"
    ctr -n default tasks kill -s SIGKILL "$id" >/dev/null 2>&1 || true
    ctr -n default tasks delete "$id" >/dev/null 2>&1 || true
    ctr -n default containers delete "$id"
    removed "nerdctl container $id"
  done
fi
for f in /etc/cni/net.d/10-allmyram.conflist /etc/cni/net.d/nerdctl-bridge.conflist /etc/cni/net.d/.nerdctl.lock; do
  if [[ -f $f ]]; then
    rm -f "$f"
    removed "$f"
  fi
done
if [[ -d /etc/cni/net.d/default ]] && rmdir /etc/cni/net.d/default 2>/dev/null; then
  removed /etc/cni/net.d/default
fi
if [[ -d /var/lib/nerdctl ]]; then
  rm -rf /var/lib/nerdctl
  removed /var/lib/nerdctl
fi
for br in allmyram0 nerdctl0; do
  if ip link show "$br" >/dev/null 2>&1; then
    ip link del "$br"
    removed "bridge $br"
  fi
done

# 5. The spike's delegated cgroup.
cg=/sys/fs/cgroup/allmyram
if [[ -d $cg ]]; then
  procs=$(find "$cg" -name cgroup.procs -exec cat {} + | wc -l)
  if [[ $procs -gt 0 ]]; then
    echo "$cg still holds $procs processes; left in place" >&2
    exit 1
  fi
  find "$cg" -depth -type d -exec rmdir {} \;
  removed "$cg"
fi

# 6. nerdctl, used only by the spike.
if [[ -f $bin/nerdctl ]]; then
  rm -f "$bin/nerdctl"
  removed "$bin/nerdctl"
fi
if [[ -L /opt/cni/bin && $(readlink /opt/cni/bin) == /usr/lib/cni ]]; then
  rm -f /opt/cni/bin
  rmdir /opt/cni 2>/dev/null || true
  removed "/opt/cni/bin -> /usr/lib/cni"
fi

echo "spike state removed; next: sudo bash install.sh"
