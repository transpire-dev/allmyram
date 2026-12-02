#!/usr/bin/env bash
# Prepare a Linux development host so the invoking user can run the cgroup
# and warden integration tests (just test-linux) against the real containerd
# CRI. Run as root, after allmyram-warden install has installed allmyram on
# the host:
#
#   sudo bash ~/allmyram-test/dev-host.sh
#
# Safe to run again, and needed again after a reboot (step 3 does not
# survive one). It does three things:
#   1. adds the invoking user to group allmyram-warden, which install made
#      the group of allmyram's containerd's socket. That is root-equivalent:
#      do this on a development host only, never on a runner other people's
#      jobs depend on. install lists the group's extra members when it
#      finishes;
#   2. creates /var/lib/allmyram-dev/{logs,staging,workspaces} owned by the
#      invoking user, with a default ACL on logs so the CRI logs containerd
#      writes there as root stay readable by that user;
#   3. creates the cgroup /sys/fs/cgroup/allmyram-dev, enables the cpu,
#      memory and pids controllers for its children and delegates it to the
#      invoking user, so the tests can make a cgroup per job. It removes the
#      spike's /sys/fs/cgroup/allmyram, which these tests used before, if it
#      is empty.
#
# It never changes containerd's config: allmyram-warden install owns that.
# The paths here are the ones in internal/devhost.
#
# The new group applies to the user's next login (each new ssh session).
# Undo: `gpasswd -d <user> allmyram-warden`, `rm -rf /var/lib/allmyram-dev`,
# `rmdir /sys/fs/cgroup/allmyram-dev`.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user="${SUDO_USER:?run via sudo}"
group=allmyram-warden
root=/var/lib/allmyram-dev
cg=/sys/fs/cgroup/allmyram-dev

# 1. containerd's socket group, from allmyram-warden install
getent group "$group" >/dev/null || { echo "no group $group: install allmyram with allmyram-warden install first" >&2; exit 1; }
usermod -aG "$group" "$user"
echo "$user is in $group (root-equivalent: containerd's socket)"

# 2. dev roots
install -d -o "$user" -g "$user" -m 755 "$root" "$root/logs" "$root/staging" "$root/workspaces"
setfacl -m "u:$user:rwX" -m "d:u:$user:rX" "$root/logs"

# 3. delegated test cgroup, as the kernel's cgroup v2 delegation rules
# describe: the directory and its cgroup.procs, cgroup.threads and
# cgroup.subtree_control belong to the user.
mkdir -p "$cg"
echo "+cpu +memory +pids" > "$cg/cgroup.subtree_control"
chown "$user:" "$cg" "$cg/cgroup.procs" "$cg/cgroup.threads" "$cg/cgroup.subtree_control"
old=/sys/fs/cgroup/allmyram
if [[ -d $old ]]; then
  rmdir "$old" 2>/dev/null || echo "left $old in place: it still has child cgroups" >&2
fi
echo "$cg: $(cat "$cg/cgroup.subtree_control")"
