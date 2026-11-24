#!/usr/bin/env bash
# Add GPU runtime handlers to the Bazzite desktop's containerd, for experiment
# 16 (GPU jobs under gVisor on a driver nvproxy doesn't list). Run once as
# root, after install_bazzite_cri.sh:
#
#   sudo bash /var/home/gavin/allmyram-spike/install_bazzite_gpu.sh
#
# The desktop's NVIDIA driver (620.70.06) is not in gVisor
# release-20261116.0's ABI table, so this sets up two handlers to compare:
#   runsc-gpu-auto   --nvproxy --nvproxy-allow-unsupported-driver, driver
#                    autodetected. Expected to refuse: that flag only admits
#                    drivers in the table that are marked unsupported.
#   runsc-gpu-pinned --nvproxy --nvproxy-driver-version=620.51.03: nvproxy
#                    uses the newest ABI it knows against the newer driver.
# The existing runc and runsc handlers are unchanged. GPUs reach containers
# through CDI (/etc/cdi/nvidia.yaml, from nvidia-container-toolkit), which
# containerd 2.x's CRI enables by default.
# Undo: rerun install_bazzite_cri.sh, delete /etc/containerd/runsc-gpu-*.toml.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
config=/etc/containerd/config.toml
grep -q 'allmyram spike' "$config" || { echo "$config is not install_bazzite_cri.sh's; run that first" >&2; exit 1; }

cat > /etc/containerd/runsc-gpu-auto.toml <<'EOF'
[runsc_config]
  nvproxy = "true"
  nvproxy-allow-unsupported-driver = "true"
EOF
cat > /etc/containerd/runsc-gpu-pinned.toml <<'EOF'
[runsc_config]
  nvproxy = "true"
  nvproxy-driver-version = "620.51.03"
EOF

if ! grep -q 'runtimes.runsc-gpu-auto' "$config"; then
  cat >> "$config" <<'EOF'

# allmyram spike (experiment 16): GPU handlers, see install_bazzite_gpu.sh.
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc-gpu-auto]
  runtime_type = 'io.containerd.runsc.v1'
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc-gpu-auto.options]
  TypeUrl = 'io.containerd.runsc.v1.options'
  ConfigPath = '/etc/containerd/runsc-gpu-auto.toml'

[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc-gpu-pinned]
  runtime_type = 'io.containerd.runsc.v1'
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc-gpu-pinned.options]
  TypeUrl = 'io.containerd.runsc.v1.options'
  ConfigPath = '/etc/containerd/runsc-gpu-pinned.toml'
EOF
fi

systemctl restart containerd
systemctl is-active containerd
crictl info | python3 -c "import json,sys; d=json.load(sys.stdin); print('runtimes:', list(d['config']['containerd']['runtimes']))"
