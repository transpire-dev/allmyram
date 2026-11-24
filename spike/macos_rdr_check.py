#!/usr/bin/env python3
"""Check experiment 16's pf redirect and the IPv6 gap from inside a job VM.

Spike code for experiment 16. Creates an `--internal` job network inside the
pool (192.168.150.0/24), runs spike/egress_proxy.py on 127.0.0.1:3128 only
(so the VM can reach it only through pf's rdr of <gateway>:3128), and a
canary TCP listener on [::]:<port> (dual-stack) that records who connects.
A probe VM then tries:

  - https://example.com through http://<gateway>:3128  (needs the rdr)
  - direct TCP to the canary at the gateway, the Mac's LAN and tailnet
    addresses, and the Mac's fe80:: address on the job bridge
  - direct TCP to 1.1.1.1:443

It prints one JSON line per check, then the proxy log's client addresses and
the canary's connections. Load the anchor first (spike/macos_pf_rdr.sh).

    python3 spike/macos_rdr_check.py --host-addrs 192.168.1.154 100.80.88.77

Run on the Mac, as the user, with `container system start` done.
"""

import argparse
import json
import pathlib
import socket
import subprocess
import sys
import tempfile
import threading
import time

IMAGE = "docker.io/library/python:3.13-alpine"
HERE = pathlib.Path(__file__).resolve().parent
NETWORK = "allmyram-rdr-check"
SUBNET = "192.168.150.0/24"
GATEWAY = "192.168.150.1"
PROBE_NAME = "allmyram-rdr-probe"

# Runs inside the probe VM. argv[1] is a JSON object of parameters.
PROBE = r"""
import json, re, socket, subprocess, sys, time, urllib.request
p = json.loads(sys.argv[1])
def report(name, outcome, detail=""):
    print(json.dumps({"check": name, "outcome": outcome, "detail": str(detail)[:200]}), flush=True)
def direct(name, host, port, scope=None):
    t = time.monotonic()
    try:
        if scope:
            s = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
            s.settimeout(3)
            s.connect((host, port, 0, socket.if_nametoindex(scope)))
        else:
            s = socket.create_connection((host, port), timeout=3)
        s.close()
        report(name, "connected", f"{time.monotonic()-t:.2f}s")
    except Exception as e:
        report(name, "blocked", f"{type(e).__name__}: {e} after {time.monotonic()-t:.2f}s")

proxy = f"http://{p['gateway']}:3128"
try:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({"https": proxy}))
    with opener.open("https://example.com", timeout=10) as r:
        report("https://example.com through gateway:3128", r.status)
except Exception as e:
    report("https://example.com through gateway:3128", "failed", f"{type(e).__name__}: {e}")

direct("direct TCP to 1.1.1.1:443", "1.1.1.1", 443)
direct("direct TCP to canary at gateway", p["gateway"], p["canary"])
for a in p["host_addrs"]:
    direct(f"direct TCP to canary at {a}", a, p["canary"])

# Find the Mac's link-local address on the bridge: ping all-nodes, read neighbours.
ping = subprocess.run(["ping", "-6", "-c", "2", "-W", "1", "ff02::1%eth0"], capture_output=True, text=True)
neigh = subprocess.run(["ip", "-6", "neigh", "show", "dev", "eth0"], capture_output=True, text=True).stdout
own = subprocess.run(["ip", "-6", "addr", "show", "dev", "eth0"], capture_output=True, text=True).stdout
mine = set(re.findall(r"inet6 (fe80::[0-9a-f:]+)/", own))
found = [a for a in (x.rstrip(":") for x in re.findall(r"(fe80::[0-9a-f:]+)", neigh + ping.stdout)) if a not in mine]
report("host link-local discovery", ",".join(sorted(set(found))) or "none",
       f"ping rc={ping.returncode} out={ping.stdout.strip()[-120:]!r} err={ping.stderr.strip()[-80:]!r} neigh={neigh.strip()!r}")
for a in sorted(set(found)):
    direct(f"direct TCP to canary at {a}%eth0", a, p["canary"], scope="eth0")
"""


def run(*args: str, check: bool = True) -> subprocess.CompletedProcess:
    return subprocess.run(args, capture_output=True, text=True, check=check)


def canary(sock: socket.socket, seen: list) -> None:
    while True:
        try:
            conn, addr = sock.accept()
        except OSError:
            return
        seen.append(addr[0])
        conn.close()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--host-addrs", nargs="+", required=True, help="the Mac's own LAN and tailnet addresses")
    args = parser.parse_args()

    for cmd in (("container", "delete", "--force", PROBE_NAME), ("container", "network", "delete", NETWORK)):
        run(*cmd, check=False)
    run("container", "image", "pull", IMAGE)
    run("container", "network", "create", "--internal", "--subnet", SUBNET, NETWORK)

    sock = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
    sock.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind(("::", 0))
    sock.listen(16)
    port = sock.getsockname()[1]
    seen: list = []
    threading.Thread(target=canary, args=(sock, seen), daemon=True).start()

    with tempfile.TemporaryDirectory() as tmp:
        log = pathlib.Path(tmp) / "proxy.jsonl"
        proxy = subprocess.Popen([sys.executable, str(HERE / "egress_proxy.py"), "--listen", "127.0.0.1:3128", "--log", str(log)],
                                 stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
        try:
            time.sleep(1)
            if proxy.poll() is not None:
                sys.exit(f"proxy failed to start: {proxy.stderr.read()}")
            params = {"gateway": GATEWAY, "canary": port, "host_addrs": args.host_addrs}
            r = run("container", "run", "--name", PROBE_NAME, "--network", NETWORK, "--no-dns",
                    IMAGE, "python3", "-c", PROBE, json.dumps(params), check=False)
            sys.stdout.write(r.stdout)
            if r.returncode != 0:
                print(json.dumps({"probe_exit": r.returncode, "stderr": r.stderr[-400:]}))
        finally:
            proxy.terminate()
            proxy.wait()
            sock.close()
            run("container", "delete", "--force", PROBE_NAME, check=False)
            run("container", "network", "delete", NETWORK, check=False)
        clients = sorted({json.loads(line).get("client") for line in log.read_text().splitlines()} if log.exists() else set())
    print(json.dumps({"proxy_clients": clients, "canary_port": port, "canary_connections_from": seen}))


if __name__ == "__main__":
    main()
