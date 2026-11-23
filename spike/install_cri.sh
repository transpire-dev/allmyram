#!/usr/bin/env bash
# Set up containerd's built-in CRI for gVisor on a runner host, so jobs can be
# driven through the Kubernetes runtime interface without Kubernetes. Spike
# setup for experiments 7 and 8; run once as root on smaug:
#
#   sudo bash /home/gavin/allmyram-spike/install_cri.sh
#
# Expects ~/allmyram-spike/dl/crictl-v1.37.0-linux-amd64.tar.gz, already
# checked against its published sha256 by the unprivileged user.
#
# It does four things:
#   1. installs crictl and points it at containerd's socket (/etc/crictl.yaml);
#   2. registers the runsc runtime handler in containerd's CRI plugin, exactly
#      as gVisor's containerd quick start shows, and restarts containerd;
#   3. adds a dedicated CNI network for CRI pods (allmyram0, 10.77.0.0/24) that
#      sorts before the leftover podman and nerdctl configs, since containerd's
#      CRI uses the first config in /etc/cni/net.d;
#   4. extends the spike's passwordless sudo rule to ctr and crictl.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user="${SUDO_USER:?run via sudo}"
user_home=$(getent passwd "$user" | cut -d: -f6)

# 1. crictl
tar -xzf "$user_home/allmyram-spike/dl/crictl-v1.37.0-linux-amd64.tar.gz" -C /usr/local/bin crictl
chown root:root /usr/local/bin/crictl
cat > /etc/crictl.yaml <<'EOF'
runtime-endpoint: unix:///run/containerd/containerd.sock
image-endpoint: unix:///run/containerd/containerd.sock
timeout: 30
EOF

# 2. runsc handler in containerd's CRI plugin
# Listing any runtime replaces containerd's built-in list, so runc (the
# default runtime name) has to be listed too, as in the quick start.
config=/etc/containerd/config.toml
if [[ ! -f "$config.before-allmyram" ]]; then
  cp "$config" "$config.before-allmyram"
fi
cp "$config.before-allmyram" "$config"
cat >> "$config" <<'EOF'

  # allmyram spike: runtime handlers for CRI (gVisor containerd quick start)
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
    runtime_type = "io.containerd.runc.v2"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc]
    runtime_type = "io.containerd.runsc.v1"
EOF
systemctl restart containerd
systemctl is-active containerd

# 3. CNI network for CRI pods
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

# 4. sudo rule, validated before it replaces the old one
rule=/etc/sudoers.d/allmyram-spike
printf '%s ALL=(root) NOPASSWD: /usr/local/bin/nerdctl, /usr/bin/ctr, /usr/local/bin/crictl\n' "$user" > "$rule.new"
chmod 440 "$rule.new"
visudo -cf "$rule.new"
mv -f "$rule.new" "$rule"

crictl --version
crictl info | grep -A3 '"runsc"' || { echo "runsc handler not visible in crictl info" >&2; exit 1; }
