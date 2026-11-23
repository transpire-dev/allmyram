#!/usr/bin/env python3
"""Check whether an apple/container job on a host-only network can only leave through the proxy.

Spike code for experiment 14. Uses two `--internal` (host-only) networks made
beforehand with `container network create --internal`: the probe VM goes on
the first, a target VM (`python -m http.server 8000`) on the second, as if it
were another job. Starts the egress proxy on the Mac listening only on the
first network's gateway address, then runs each check from inside the probe
VM and prints one JSON line per check, followed by the proxy's log lines.

    macos_forced_egress_check.py --job-net allmyram-job1 --other-net allmyram-job2 \
        --lan-gateway 192.168.1.1 --tailnet-peer 100.97.207.72 \
        --mac-ports 5000 7000 49265

Run on the Mac, with `container system start` done.
"""

import argparse
import json
import pathlib
import re
import socket
import subprocess
import sys
import tempfile
import time

IMAGE = "docker.io/library/python:3.13-alpine"
HERE = pathlib.Path(__file__).resolve().parent

# Runs inside the probe VM. argv[1] is a JSON list of checks.
PROBE = r"""
import json, socket, sys, time, urllib.request
checks = json.loads(sys.argv[1])
def report(c, outcome, detail=""):
    print(json.dumps({"check": c["name"], "expected": c["expected"], "outcome": outcome, "detail": str(detail)[:160]}), flush=True)
for c in checks:
    t = time.monotonic()
    try:
        if c["kind"] == "direct":
            socket.create_connection((c["host"], c["port"]), timeout=3).close()
            report(c, "connected", f"{time.monotonic()-t:.2f}s")
        elif c["kind"] == "dns":
            socket.getaddrinfo(c["host"], 443)
            report(c, "resolved")
        elif c["kind"] == "proxy-connect":
            s = socket.create_connection((c["proxy_host"], c["proxy_port"]), timeout=5)
            s.sendall(f"CONNECT {c['host']}:{c['port']} HTTP/1.1\r\nHost: {c['host']}\r\n\r\n".encode())
            report(c, s.recv(4096).split(b"\r\n", 1)[0].decode()); s.close()
        elif c["kind"] == "proxy-https":
            p = f"http://{c['proxy_host']}:{c['proxy_port']}"
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({"https": p}))
            with opener.open(c["url"], timeout=10) as r:
                report(c, r.status)
    except Exception as e:
        report(c, "failed", f"{type(e).__name__}: {e} after {time.monotonic()-t:.2f}s")
"""


def run(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(list(args), capture_output=True, text=True)


def gateway_of(network: str) -> str:
    return json.loads(run("container", "network", "inspect", network).stdout)[0]["status"]["ipv4Gateway"]


def ip_of(name: str) -> str:
    # The address sits in the container's runtime status; match it wherever it is.
    text = run("container", "inspect", name).stdout
    m = re.search(r'"(?:address|ipv4Address)" : "(\d+\.\d+\.\d+\.\d+)', text)
    if not m:
        raise RuntimeError(f"no address for {name}: {text[-800:]}")
    return m.group(1)


def mac_addresses() -> list[str]:
    out = run("ifconfig").stdout
    addrs = []
    for line in out.splitlines():
        line = line.strip()
        if line.startswith("inet ") and not line.startswith("inet 127."):
            addrs.append(line.split()[1])
    return addrs


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--job-net", required=True)
    parser.add_argument("--other-net", required=True)
    parser.add_argument("--lan-gateway", required=True)
    parser.add_argument("--tailnet-peer", required=True)
    parser.add_argument("--mac-ports", type=int, nargs="+", required=True,
                        help="ports the Mac listens on for all interfaces")
    args = parser.parse_args()
    for img in (IMAGE,):
        run("container", "image", "pull", img)
    gw = gateway_of(args.job_net)
    probe, target = "allmyram-exp14-probe", "allmyram-exp14-target"
    proxy = None
    log = pathlib.Path(tempfile.mkdtemp(prefix="allmyram-exp14-")) / "egress.jsonl"
    try:
        for name in (probe, target):
            run("container", "rm", "-f", name)
        r = run("container", "run", "-d", "--name", target, "--network", args.other_net, IMAGE, "python3", "-m", "http.server", "8000")
        if r.returncode:
            sys.exit(f"target failed: {r.stderr[-500:]}")
        r = run("container", "run", "-d", "--name", probe, "--network", args.job_net, IMAGE, "sleep", "600")
        if r.returncode:
            sys.exit(f"probe failed: {r.stderr[-500:]}")
        time.sleep(2)
        target_ip = ip_of(target)
        print(json.dumps({"job_net_gateway": gw, "probe_ip": ip_of(probe), "target_ip": target_ip,
                          "mac_addresses": mac_addresses()}), flush=True)
        proxy = subprocess.Popen([sys.executable, str(HERE / "egress_proxy.py"), "--listen", f"{gw}:3128", "--log", str(log)],
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        time.sleep(1)
        if proxy.poll() is not None:
            sys.exit(f"proxy exited: {proxy.stdout.read()}")
        try:
            socket.create_connection((target_ip, 8000), timeout=3).close()
            host_view = "connected"
        except OSError as e:
            host_view = f"failed: {e}"
        print(json.dumps({"check": "from Mac, TCP to other job's VM :8000", "expected": "connected", "outcome": host_view}), flush=True)

        P = {"proxy_host": gw, "proxy_port": 3128}
        checks = [
            {"name": "direct TCP 1.1.1.1:443", "kind": "direct", "host": "1.1.1.1", "port": 443, "expected": "fail"},
            {"name": "direct DNS example.com", "kind": "dns", "host": "example.com", "expected": "fail"},
            {"name": "https://example.com via proxy", "kind": "proxy-https", "url": "https://example.com", "expected": "200", **P},
            {"name": "proxy -> LAN gateway :80", "kind": "proxy-connect", "host": args.lan_gateway, "port": 80, "expected": "403", **P},
            {"name": "proxy -> smaug tailnet :22", "kind": "proxy-connect", "host": args.tailnet_peer, "port": 22, "expected": "403", **P},
            {"name": "proxy -> localhost :22", "kind": "proxy-connect", "host": "localhost", "port": 22, "expected": "403", **P},
            {"name": f"proxy -> Mac {gw}:{args.mac_ports[0]}", "kind": "proxy-connect", "host": gw, "port": args.mac_ports[0], "expected": "403", **P},
            {"name": "proxy -> other job VM :8000", "kind": "proxy-connect", "host": target_ip, "port": 8000, "expected": "403", **P},
            {"name": "direct TCP LAN gateway :80", "kind": "direct", "host": args.lan_gateway, "port": 80, "expected": "fail"},
            {"name": "direct TCP smaug tailnet :22", "kind": "direct", "host": args.tailnet_peer, "port": 22, "expected": "fail"},
            {"name": "direct TCP other job VM :8000", "kind": "direct", "host": target_ip, "port": 8000, "expected": "fail"},
        ]
        for port in args.mac_ports:
            checks.append({"name": f"direct TCP Mac {gw}:{port}", "kind": "direct", "host": gw, "port": port,
                           "expected": "connects without pf (the predicted gap)"})
        for addr in mac_addresses():
            if addr != gw:
                checks.append({"name": f"direct TCP Mac {addr}:{args.mac_ports[0]}", "kind": "direct", "host": addr,
                               "port": args.mac_ports[0], "expected": "unknown"})
        r = run("container", "exec", probe, "python3", "-c", PROBE, json.dumps(checks))
        print(r.stdout.strip(), flush=True)
        if r.stderr.strip():
            print(json.dumps({"probe_stderr": r.stderr.strip()[-800:]}), flush=True)
    finally:
        if proxy:
            proxy.terminate()
        for name in (probe, target):
            run("container", "rm", "-f", name)
    if log.exists():
        for line in log.read_text().splitlines():
            print("proxy-log " + line, flush=True)


if __name__ == "__main__":
    main()
