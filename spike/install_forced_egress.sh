#!/usr/bin/env bash
# Give CRI pods on smaug a network whose only way out is the egress proxy.
# Spike setup for experiment 13; run once as root (gone after a reboot):
#
#   sudo bash /home/gavin/allmyram-spike/install_forced_egress.sh
#
# 1. Installs the nftables package for the `nft` tool. It does NOT enable
#    Debian's nftables.service, whose /etc/nftables.conf flushes every other
#    ruleset (Podman's included) at boot.
# 2. Creates bridge allmyram-e0 holding 10.78.0.1/24, the address the proxy
#    listens on.
# 3. Adds CNI network 05-allmyram-egress.conflist, sorted before the others
#    so containerd's CRI uses it: pods get 10.78.0.10+ with NO default route
#    and no masquerading.
# 4. Loads two nft tables:
#    - inet allmyram_egress: from the bridge, the host accepts only new TCP
#      to the proxy port and replies to connections the host opened; nothing
#      from or to the bridge is forwarded.
#    - bridge allmyram_isolate: no frames are bridged between pods.
# 5. Restarts containerd so CRI picks up the network.
# Undo: nft delete table inet allmyram_egress; nft delete table bridge
# allmyram_isolate; ip link del allmyram-e0; rm the conflist.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
bridge=allmyram-e0
gateway=10.78.0.1
proxy_port=3128

apt-get install -y nftables

if ! ip link show "$bridge" >/dev/null 2>&1; then
  ip link add "$bridge" type bridge
fi
ip addr replace "$gateway/24" dev "$bridge"
ip link set "$bridge" up

cat > /etc/cni/net.d/05-allmyram-egress.conflist <<EOF
{
  "cniVersion": "1.0.0",
  "name": "allmyram-egress",
  "plugins": [
    {
      "type": "bridge",
      "bridge": "$bridge",
      "isGateway": false,
      "ipMasq": false,
      "ipam": {
        "type": "host-local",
        "ranges": [[{ "subnet": "10.78.0.0/24", "rangeStart": "10.78.0.10" }]]
      }
    }
  ]
}
EOF

nft -f - <<EOF
table inet allmyram_egress
delete table inet allmyram_egress
table inet allmyram_egress {
  chain input {
    type filter hook input priority 0; policy accept;
    iifname "$bridge" ct state established,related accept
    iifname "$bridge" tcp dport $proxy_port ct state new accept
    iifname "$bridge" counter drop
  }
  chain forward {
    type filter hook forward priority 0; policy accept;
    iifname "$bridge" counter drop
    oifname "$bridge" counter drop
  }
}
table bridge allmyram_isolate
delete table bridge allmyram_isolate
table bridge allmyram_isolate {
  chain forward {
    type filter hook forward priority 0; policy accept;
    meta ibrname "$bridge" counter drop
  }
}
EOF

systemctl restart containerd
systemctl is-active containerd
ip -br addr show "$bridge"
nft list table inet allmyram_egress
nft list table bridge allmyram_isolate
