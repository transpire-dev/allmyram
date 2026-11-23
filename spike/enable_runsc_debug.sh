#!/usr/bin/env bash
# Turn on gVisor shim and runsc debug logs on a runner host, readable by the
# invoking user. Spike setup for experiment 7, run once as root on smaug:
#
#   sudo bash /home/gavin/allmyram-spike/enable_runsc_debug.sh
#
# The shim reads /etc/containerd/runsc/config.toml by default, which is how
# clients that pass no runtime options (nerdctl, ctr) get these settings.
# Logs go to /var/log/runsc/<container id>/. Remove the config file to stop.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
reader="${SUDO_USER:?run via sudo}"

mkdir -p /etc/containerd/runsc /var/log/runsc
cat > /etc/containerd/runsc/config.toml <<'EOF'
log_level = "debug"
log_path = "/var/log/runsc/%ID%/shim.log"

[runsc_config]
  debug = "true"
  debug-log = "/var/log/runsc/%ID%/gvisor.%COMMAND%.log"
EOF

# Default ACL so files runsc creates later stay readable by the spike user.
setfacl -m "u:$reader:rx" /var/log/runsc
setfacl -d -m "u:$reader:rX" /var/log/runsc

cat /etc/containerd/runsc/config.toml
getfacl -p /var/log/runsc
