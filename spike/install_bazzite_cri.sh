#!/usr/bin/env bash
# Set up containerd's CRI with gVisor on the Bazzite desktop, for experiment
# 15 (experiment 7's limits test under SELinux enforcing). Run once as root:
#
#   sudo bash /var/home/gavin/allmyram-spike/install_bazzite_cri.sh
#
# Bazzite-dx ships containerd 2.4 (with Docker) inactive and with CRI
# disabled. This:
#   1. copies gVisor (runsc, its shim, gvisor-bin/), crictl and the CNI
#      plugins (v1.10.0) from ~/allmyram-spike/dl, all checked by the user
#      beforehand, into /usr/local/bin and /opt/cni/bin, and restores their
#      SELinux labels;
#   2. replaces /etc/containerd/config.toml (saved first as
#      config.toml.before-allmyram) with one that enables CRI and lists the
#      runc and runsc handlers. Docker uses the same containerd and doesn't
#      need CRI disabled;
#   3. adds a CNI network for CRI pods (allmyram0, 10.77.0.0/24);
#   4. starts containerd for this session only (it is not enabled at boot);
#   5. allows passwordless `crictl` for the user, and creates the delegated
#      job cgroup /sys/fs/cgroup/allmyram (gone after a reboot).
# Undo: restore the saved config, stop containerd, delete
# /etc/sudoers.d/allmyram-spike.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user="${SUDO_USER:?run via sudo}"
dl="$(getent passwd "$user" | cut -d: -f6)/allmyram-spike/dl"

# 1. binaries
install -o root -g root -m 755 "$dl/gvisor/runsc" "$dl/gvisor/containerd-shim-runsc-v1" /usr/local/bin/
rm -rf /usr/local/bin/gvisor-bin
cp -r "$dl/gvisor/gvisor-bin" /usr/local/bin/gvisor-bin
chown -R root:root /usr/local/bin/gvisor-bin
chmod -R go-w /usr/local/bin/gvisor-bin
tar -xzf "$dl/crictl-v1.37.0-linux-amd64.tar.gz" -C /usr/local/bin crictl
chown root:root /usr/local/bin/crictl
mkdir -p /opt/cni/bin
tar -xzf "$dl/cni-plugins-linux-amd64-v1.10.0.tgz" -C /opt/cni/bin
chown -R root:root /opt/cni/bin
restorecon -R /usr/local/bin /opt/cni/bin /var/usrlocal/bin /var/opt/cni 2>/dev/null || true
cat > /etc/crictl.yaml <<'EOF'
runtime-endpoint: unix:///run/containerd/containerd.sock
image-endpoint: unix:///run/containerd/containerd.sock
timeout: 30
EOF

# 2. containerd config
config=/etc/containerd/config.toml
if [[ ! -f "$config.before-allmyram" ]]; then
  cp -p "$config" "$config.before-allmyram"
fi
cat > "$config" <<'EOF'
# allmyram spike (experiment 15): CRI enabled with runc and runsc handlers.
# The original is config.toml.before-allmyram.
version = 3

[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
  runtime_type = 'io.containerd.runc.v2'

[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc]
  runtime_type = 'io.containerd.runsc.v1'

[plugins.'io.containerd.cri.v1.runtime'.cni]
  bin_dirs = ['/opt/cni/bin']
  conf_dir = '/etc/cni/net.d'
EOF

# 3. CNI network
mkdir -p /etc/cni/net.d
cat > /etc/cni/net.d/10-allmyram.conflist <<'EOF'
{
  "cniVersion": "1.0.0",
  "name": "allmyram",
  "plugins": [
    {
      "type": "bridge",
      "bridge": "allmyram0",
      "isGateway": true,
      "ipMasq": true,
      "hairpinMode": true,
      "ipam": {
        "type": "host-local",
        "ranges": [[{ "subnet": "10.77.0.0/24" }]],
        "routes": [{ "dst": "0.0.0.0/0" }]
      }
    },
    { "type": "portmap", "capabilities": { "portMappings": true } }
  ]
}
EOF

# 4. containerd, this session only
systemctl restart containerd
systemctl is-active containerd

# 5. sudo rule and delegated job cgroup
rule=/etc/sudoers.d/allmyram-spike
printf '%s ALL=(root) NOPASSWD: /usr/local/bin/crictl\n' "$user" > "$rule.new"
chmod 440 "$rule.new"
visudo -cf "$rule.new"
mv -f "$rule.new" "$rule"
cg=/sys/fs/cgroup/allmyram
mkdir -p "$cg"
echo "+cpu +memory +pids" > "$cg/cgroup.subtree_control"
chown "$user:" "$cg" "$cg/cgroup.procs" "$cg/cgroup.threads" "$cg/cgroup.subtree_control"

crictl --version
crictl info | python3 -c "import json,sys; d=json.load(sys.stdin); print('runtimes:', list(d['config']['containerd']['runtimes'])); print('conditions:', [(c['type'], c['status']) for c in d['status']['conditions']])"
getenforce
