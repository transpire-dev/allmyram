#!/usr/bin/env bash
# Turn on runsc debug logs on a runner host, readable by the invoking user.
# Spike setup for experiment 7, run once as root on smaug:
#
#   sudo bash /home/gavin/allmyram-spike/enable_runsc_debug.sh          # on
#   sudo bash /home/gavin/allmyram-spike/enable_runsc_debug.sh --off    # off
#
# The gVisor shim only reads runsc flags from a config file when the client
# passes runtime options naming one, and nerdctl passes none for non-runc
# runtimes. So instead this puts a wrapper where the shim looks for `runsc`
# (on PATH) that adds the debug flags and execs the real binary, which moves
# to runsc.real beside gvisor-bin/ so it still finds its sidecars.
# Logs go to /var/log/runsc/<container id>/.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
reader="${SUDO_USER:?run via sudo}"
bin=/usr/local/bin

# An earlier version of this script wrote this file; the shim ignores it
# for per-container settings under nerdctl, so it only misleads.
rm -f /etc/containerd/runsc/config.toml
rmdir /etc/containerd/runsc 2>/dev/null || true

if [[ "${1:-}" == "--off" ]]; then
  if [[ -f $bin/runsc.real ]]; then
    mv -f $bin/runsc.real $bin/runsc
  fi
  echo "runsc debug wrapper removed"
  exit 0
fi

if [[ ! -f $bin/runsc.real ]]; then
  mv $bin/runsc $bin/runsc.real
fi
cat > $bin/runsc <<'EOF'
#!/bin/sh
# Spike debug wrapper (allmyram experiment 7); remove with enable_runsc_debug.sh --off.
exec /usr/local/bin/runsc.real --debug --debug-log=/var/log/runsc/%ID%/runsc.%COMMAND%.log "$@"
EOF
chown root:root $bin/runsc
chmod 755 $bin/runsc

mkdir -p /var/log/runsc
# Default ACL so files runsc creates later stay readable by the spike user.
setfacl -m "u:$reader:rx" /var/log/runsc
setfacl -d -m "u:$reader:rX" /var/log/runsc

$bin/runsc --version | head -1
echo "runsc debug wrapper installed; logs in /var/log/runsc/<id>/"
