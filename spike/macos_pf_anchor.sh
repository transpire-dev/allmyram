#!/usr/bin/env bash
# Close the gap experiment 14 found: stop job VMs reaching the Mac's own
# services, leaving only the egress proxy. Spike setup; run as root:
#
#   sudo bash spike/macos_pf_anchor.sh on    # load rules, enable pf
#   sudo bash spike/macos_pf_anchor.sh off   # remove rules, release pf
#
# The rules live in their own anchor, com.apple/allmyram, which the stock
# /etc/pf.conf already evaluates through `anchor "com.apple/*"`, so Apple's
# files are not edited. `pfctl -E` enables pf with a reference token that
# `off` releases, so pf goes back to whatever state it was in.
# Nothing persists across a reboot.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
anchor=com.apple/allmyram
token_file=/var/run/allmyram-pf.token

case "${1:-}" in
  on)
    pfctl -a "$anchor" -f - <<'EOF'
# allmyram spike: job networks (apple/container --internal) may reach only
# the egress proxy on their own host address.
table <allmyram_jobs> { 192.168.128.0/24, 192.168.129.0/24 }
pass in quick proto tcp from 192.168.128.0/24 to 192.168.128.1 port 3128
pass in quick proto tcp from 192.168.129.0/24 to 192.168.129.1 port 3128
block drop in quick from <allmyram_jobs> to any
EOF
    pfctl -E 2>&1 | grep -o 'Token : [0-9]*' | awk '{print $3}' > "$token_file"
    echo "pf enabled with token $(cat "$token_file")"
    pfctl -a "$anchor" -s rules
    ;;
  off)
    pfctl -a "$anchor" -F all 2>/dev/null || true
    if [[ -s "$token_file" ]]; then
      pfctl -X "$(cat "$token_file")" || true
      rm -f "$token_file"
    fi
    pfctl -s info | head -1
    ;;
  *)
    echo "usage: $0 on|off" >&2
    exit 2
    ;;
esac
