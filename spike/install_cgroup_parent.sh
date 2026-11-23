#!/usr/bin/env bash
# Create a cgroup the spike user can put per-job limits in, for experiment 7.
# Run once as root on smaug (it does not survive a reboot):
#
#   sudo bash /home/gavin/allmyram-spike/install_cgroup_parent.sh
#
# Why: under gVisor a CRI container's own memory limit lands on a cgroup with
# no processes in it, because the whole pod runs in one sandbox process tree
# that lives in the pod's cgroup. Kubernetes enforces limits by having the
# kubelet create a pod cgroup with the limits and pass it as cgroup_parent.
# Without a kubelet, allmyram has to do the same: make a cgroup per job, set
# memory.max on it, and hand it to containerd as the pod's cgroup_parent.
#
# This creates /sys/fs/cgroup/allmyram, enables the cpu, memory and pids
# controllers for its children, and delegates it to the spike user as the
# kernel's cgroup v2 delegation rules describe (directory, cgroup.procs,
# cgroup.threads and cgroup.subtree_control owned by the user). A product
# install would do this with a systemd slice and Delegate=yes instead.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user="${SUDO_USER:?run via sudo}"
cg=/sys/fs/cgroup/allmyram

mkdir -p "$cg"
echo "+cpu +memory +pids" > "$cg/cgroup.subtree_control"
chown "$user:" "$cg" "$cg/cgroup.procs" "$cg/cgroup.threads" "$cg/cgroup.subtree_control"

ls -la "$cg" | grep -E "cgroup\.(procs|threads|subtree_control)$|\.$"
cat "$cg/cgroup.subtree_control"
