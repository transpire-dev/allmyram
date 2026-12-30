#!/usr/bin/env bash
# Experiment 41: does systemd's IPAddressAllow=/IPAddressDeny= hold a unit to
# the job pods' addresses on this host? Use it on each kind of Linux host
# before giving allmyram-warden AF_INET. See --help.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: sudo [env POD_IP=ADDRESS] bash run.sh

Use to check, on one Linux runner host, that a unit with AF_INET and an
address allow-list can connect to job pods and to nothing else. Run it before
relying on that allow-list in allmyram-warden.service. It takes no arguments,
must run as root, and changes nothing on the host: each probe is a transient
unit that is gone when the probe ends.

POD_IP is the address of a running job that serves TCP port 8000. Start one
from a client, and cancel it afterwards:

  allmyram run --runner HOST --detach --no-compose --memory 256m \
    --image docker.io/library/python:3.13-slim -- \
    python3 -m http.server 8000 --bind 0.0.0.0

Without POD_IP the script uses the one address from 10.78.0.10 to 10.78.0.254
that answers on port 8000, and stops if there is none or more than one.

Output, one line per probe:
  ok            the pod was reached, or a denied target failed with EPERM or
                EACCES
  WRONG         the pod was not reached, or a denied target was
  INCONCLUSIVE  a denied target failed some other way (a timeout or a
                refusal), or was not reachable without the allow-list either
Lines starting "note" are evidence, not verdicts. The UDP note says what a
datagram to the same target gives without and with the allow-list: the kernel
reports a filtered datagram to the sender, but may not report a filtered SYN.

exit status: 0 all probes ok; 1 any other verdict; 2 could not run.
EOF
}

die() { echo "run.sh: $*" >&2; exit 2; }

case "${1:-}" in
-h | --help) usage; exit 0 ;;
"") ;;
*) die "takes no arguments; see --help" ;;
esac
[[ $EUID -eq 0 ]] || die "must run as root; see --help"
for tool in systemd-run python3 ip; do
  command -v "$tool" >/dev/null || die "$tool not found"
done

# 10.78.0.10 to 10.78.0.255: the pods' range, without the bridge's 10.78.0.1.
ALLOW="10.78.0.10/31 10.78.0.12/30 10.78.0.16/28 10.78.0.32/27 10.78.0.64/26 10.78.0.128/25"

# Prints "connected" or the errno's name. No "$" or "%": systemd-run may
# expand both in a command's arguments.
PROBE='
import errno, socket, sys
kind, host, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM if kind == "tcp" else socket.SOCK_DGRAM)
s.settimeout(5)
try:
    if kind == "tcp":
        s.connect((host, port))
        print("connected")
    else:
        s.sendto(b"", (host, port))
        print("sent")
except socket.timeout:
    print("timeout-after-5s")
except OSError as e:
    print(errno.errorcode.get(e.errno, str(e.errno)))
'

LISTEN='
import socket, sys
s = socket.create_server((sys.argv[1], 0))
print(s.getsockname()[1], flush=True)
while True:
    s.accept()[0].close()
'

SCAN='
import socket
for i in range(10, 255):
    host = "10.78.0." + str(i)
    try:
        socket.create_connection((host, 8000), timeout=0.3).close()
        print(host)
    except OSError:
        pass
'

outside() { python3 -c "$PROBE" "$@"; }

inside() {
  systemd-run --wait --pipe --quiet --collect \
    -p "RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET" \
    -p "IPAddressDeny=any" \
    -p "IPAddressAllow=$ALLOW" \
    "$(command -v python3)" -c "$PROBE" "$@" || echo "unit-failed"
}

if [[ -z "${POD_IP:-}" ]]; then
  POD_IP=$(python3 -c "$SCAN")
  [[ $(wc -w <<<"$POD_IP") -eq 1 ]] ||
    die "want one pod serving port 8000, found: ${POD_IP:-none}; see --help"
fi

failed=0
report() { # VERDICT TEXT
  echo "$1 $2"
  [[ $1 == ok ]] || failed=1
}

denied() { # NAME HOST PORT
  local before got
  before=$(outside tcp "$2" "$3")
  if [[ $before != connected ]]; then
    report INCONCLUSIVE "denied $1 $2:$3: not reachable without the allow-list either ($before)"
    return
  fi
  got=$(inside tcp "$2" "$3")
  case "$got" in
  EPERM | EACCES) report ok "denied $1 $2:$3: $got" ;;
  connected) report WRONG "denied $1 $2:$3: connected" ;;
  *) report INCONCLUSIVE "denied $1 $2:$3: $got" ;;
  esac
  echo "note udp to $1 $2:$3: without the allow-list $(outside udp "$2" "$3"), with it $(inside udp "$2" "$3")"
}

echo "note host: $(systemctl --version | head -n 1); kernel $(uname -r); cgroup $(stat -fc %T /sys/fs/cgroup)"

denied proxy 10.78.0.1 3128

gateway=$(ip -4 route show default | awk '{print $3; exit}')
target=
if [[ -n $gateway ]]; then
  for port in 53 80; do
    if [[ $(outside tcp "$gateway" "$port") == connected ]]; then
      target="gateway $gateway $port"
      break
    fi
  done
fi
if [[ -z $target ]]; then
  own=$(ip -4 -o addr show scope global | awk '$2 != "allmyram-e0" {sub("/.*", "", $4); print $4; exit}')
  [[ -n $own ]] || die "no gateway port answers and the host has no address of its own to listen on"
  exec 3< <(exec python3 -c "$LISTEN" "$own")
  listener=$!
  trap 'kill "$listener" 2>/dev/null || true' EXIT
  read -r port <&3 || die "could not listen on $own"
  target="own-address $own $port"
fi
# shellcheck disable=SC2086 # three words: name, host, port
denied $target

before=$(outside tcp "$POD_IP" 8000)
if [[ $before != connected ]]; then
  report INCONCLUSIVE "allowed pod $POD_IP:8000: not reachable without the allow-list either ($before)"
else
  got=$(inside tcp "$POD_IP" 8000)
  if [[ $got == connected ]]; then
    report ok "allowed pod $POD_IP:8000: connected"
  else
    report WRONG "allowed pod $POD_IP:8000: $got"
  fi
fi

exit "$failed"
