#!/usr/bin/env bash
# Install rootful containerd, gVisor's containerd shim and nerdctl on a Debian
# runner host. Spike setup for experiments 7 and 8; run once, as root, on smaug:
#
#   sudo bash ~/allmyram-spike/install_containerd.sh
#
# Expects, already downloaded and verified by the unprivileged user:
#   ~/allmyram-spike/dl/nerdctl-2.4.2-linux-amd64.tar.gz  (sha256 checked)
#   ~/.local/opt/gvisor/{runsc,containerd-shim-runsc-v1,gvisor-bin/} (sha512 checked)
#
# Binaries are copied, not linked: root executes them, so they must not stay
# writable by the user who downloaded them.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user_home=$(getent passwd "${SUDO_USER:?run via sudo}" | cut -d: -f6)
gvisor_src="$user_home/.local/opt/gvisor"
nerdctl_tgz="$user_home/allmyram-spike/dl/nerdctl-2.4.2-linux-amd64.tar.gz"

apt-get install -y containerd

# Same layout as gVisor's release tarball: runsc finds its sidecar binaries
# in gvisor-bin/ next to itself.
install -o root -g root -m 755 "$gvisor_src/runsc" "$gvisor_src/containerd-shim-runsc-v1" /usr/local/bin/
rm -rf /usr/local/bin/gvisor-bin
cp -r "$gvisor_src/gvisor-bin" /usr/local/bin/gvisor-bin
chown -R root:root /usr/local/bin/gvisor-bin
chmod -R go-w /usr/local/bin/gvisor-bin

tar -xzf "$nerdctl_tgz" -C /usr/local/bin nerdctl
chown root:root /usr/local/bin/nerdctl

# nerdctl looks for CNI plugins in /opt/cni/bin; Debian installs them in /usr/lib/cni.
if [[ ! -e /opt/cni/bin ]]; then
  mkdir -p /opt/cni
  ln -s /usr/lib/cni /opt/cni/bin
fi

systemctl enable --now containerd
systemctl is-active containerd
containerd --version
runsc --version | head -1
nerdctl --version
