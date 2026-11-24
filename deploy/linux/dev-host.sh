#!/usr/bin/env bash
# Prepare a development host (smaug) so the invoking user can run the
# warden's integration tests against the real containerd CRI. One-time; run
# as root:
#
#   sudo bash /home/gavin/allmyram-test/dev-host.sh
#
# Safe to run again. It does three things:
#   1. creates group allmyram-warden and adds the invoking user to it;
#   2. sets containerd's [grpc] gid to that group, so the group can use
#      containerd's socket (root-equivalent, as the warden's user is in
#      production), and restarts containerd. The original config is kept as
#      /etc/containerd/config.toml.before-allmyram-dev and the edit is always
#      made from that copy. The edited config is checked with
#      `containerd config dump` before it is installed, and the previous one
#      comes back if containerd fails to restart;
#   3. creates /var/lib/allmyram-dev/{logs,staging,workspaces} owned by the
#      invoking user, with a default ACL on logs so the CRI logs containerd
#      writes there as root stay readable by that user.
#
# The new group applies to the user's next login (each new ssh session).
# Undo: restore the .before-allmyram-dev config and restart containerd,
# `gpasswd -d <user> allmyram-warden`, `groupdel allmyram-warden`,
# `rm -rf /var/lib/allmyram-dev`.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
user="${SUDO_USER:?run via sudo}"
group=allmyram-warden
config=/etc/containerd/config.toml
root=/var/lib/allmyram-dev

# 1. group
getent group "$group" >/dev/null || groupadd --system "$group"
usermod -aG "$group" "$user"
gid=$(getent group "$group" | cut -d: -f3)

# 2. containerd socket group
if [[ ! -f "$config.before-allmyram-dev" ]]; then
  cp "$config" "$config.before-allmyram-dev"
fi
# Set gid inside an existing [grpc] table (replacing any gid line there), or
# append the table if the config has none.
awk -v gid="$gid" '
  /^[[:space:]]*\[/ {
    if (in_grpc && !done) { print "  gid = " gid; done = 1 }
    in_grpc = ($0 ~ /^[[:space:]]*\[grpc\][[:space:]]*$/)
    print; next
  }
  in_grpc && /^[[:space:]]*gid[[:space:]]*=/ { if (!done) { print "  gid = " gid; done = 1 }; next }
  { print }
  END {
    if (in_grpc && !done) { print "  gid = " gid; done = 1 }
    if (!done) { print ""; print "# allmyram dev host: the allmyram-warden group may use the socket"; print "[grpc]"; print "  gid = " gid }
  }
' "$config.before-allmyram-dev" > "$config.new"
# containerd parses the new config before it replaces the running one.
if ! containerd -c "$config.new" config dump >/dev/null; then
  rm -f "$config.new"
  echo "the edited containerd config does not parse; $config is unchanged" >&2
  exit 1
fi
cp "$config" "$config.previous"
mv -f "$config.new" "$config"
if ! systemctl restart containerd || ! systemctl is-active containerd; then
  echo "containerd did not come back with the new config; restoring the previous one" >&2
  mv -f "$config.previous" "$config"
  systemctl restart containerd
  exit 1
fi
rm -f "$config.previous"

# 3. dev roots
install -d -o "$user" -g "$user" -m 755 "$root" "$root/logs" "$root/staging" "$root/workspaces"
setfacl -m "u:$user:rwX" -m "d:u:$user:rX" "$root/logs"

# containerd recreates its socket on start; wait for it.
for _ in $(seq 50); do
  [[ -S /run/containerd/containerd.sock ]] && break
  sleep 0.1
done
ls -l /run/containerd/containerd.sock
