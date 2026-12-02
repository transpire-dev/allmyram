#!/usr/bin/env bash
# Print the sha256 of every file in a host's own containerd and CNI trees,
# sorted by path. Use it before and after an allmyram install or uninstall on
# a test host, and diff the two outputs: allmyram runs its own containerd and
# must leave the host's untouched. Run as root, so the 0700 directories can
# be read:
#
#   sudo ~/allmyram-plan/host-checksums.sh > before.txt
#   ... install ...
#   sudo ~/allmyram-plan/host-checksums.sh > after.txt
#   diff before.txt after.txt
#
# A directory that does not exist on the host is reported on stderr and
# skipped. Sockets and directories have no checksum; an empty directory that
# appears (such as /run/containerd/s, the mount point systemd makes for
# allmyram-containerd's BindPaths) does not show up here.
set -euo pipefail

dirs=()
for d in /etc/containerd /var/lib/containerd /run/containerd /var/lib/cni /etc/cni; do
  if [[ -d $d ]]; then
    dirs+=("$d")
  else
    echo "host-checksums.sh: $d does not exist; skipped" >&2
  fi
done
[[ ${#dirs[@]} -gt 0 ]] || exit 0
find "${dirs[@]}" -xdev -type f -exec sha256sum {} + | sort -k2
