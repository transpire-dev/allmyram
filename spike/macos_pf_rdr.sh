#!/usr/bin/env bash
# Experiment 16: redirect job networks' proxy traffic to one proxy on
# loopback, and check whether IPv6 needs its own block. Spike setup; run as
# root:
#
#   sudo bash spike/macos_pf_rdr.sh v4     # rdr + IPv4 block only (#14's gap test, IPv6 open)
#   sudo bash spike/macos_pf_rdr.sh full   # v4 plus an IPv6 block on bridge100-bridge199
#   sudo bash spike/macos_pf_rdr.sh off    # remove rules, release pf
#
# The job pool is 192.168.128.0/18 (64 /24 networks, gateway .1 on each).
# Rules live in anchor com.apple/allmyram, which Apple's /etc/pf.conf
# evaluates through `rdr-anchor "com.apple/*"` and `anchor "com.apple/*"`.
# `pfctl -E` takes a reference token that `off` releases. Nothing persists
# across a reboot.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
anchor=com.apple/allmyram
token_file=/var/run/allmyram-pf.token
pool=192.168.128.0/18

gateways() {
  local n out=""
  for n in $(seq 128 191); do out+="192.168.$n.1, "; done
  echo "${out%, }"
}

rules() {
  cat <<EOF
table <allmyram_gateways> { $(gateways) }
rdr pass proto tcp from $pool to <allmyram_gateways> port 3128 -> 127.0.0.1 port 3128
pass in quick proto tcp from $pool to 127.0.0.1 port 3128
EOF
  if [[ $1 == full ]]; then
    # apple/container's vmnet bridges are bridge100 upwards (bridge0 is
    # Thunderbolt); macOS has no interface group to name them all.
    echo "block drop in quick on { $(printf 'bridge%d ' $(seq 100 199))} inet6 all"
  fi
  echo "block drop in quick from $pool to any"
}

case "${1:-}" in
  v4|full)
    rules "$1" | pfctl -a "$anchor" -f -
    if [[ ! -s $token_file ]]; then
      pfctl -E 2>&1 | grep -o 'Token : [0-9]*' | awk '{print $3}' > "$token_file"
    fi
    echo "pf enabled with token $(cat "$token_file")"
    echo "--- rdr rules:"; pfctl -a "$anchor" -s nat
    echo "--- filter rules:"; pfctl -a "$anchor" -s rules
    ;;
  off)
    pfctl -a "$anchor" -F all 2>/dev/null || true
    if [[ -s $token_file ]]; then
      pfctl -X "$(cat "$token_file")" || true
      rm -f "$token_file"
    fi
    pfctl -s info | head -1
    ;;
  *)
    echo "usage: $0 v4|full|off" >&2
    exit 2
    ;;
esac
