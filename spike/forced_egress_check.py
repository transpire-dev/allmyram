#!/usr/bin/env python3
"""Check from inside a gVisor CRI job that the egress proxy is its only way out.

Spike code for experiment 13. Starts a target pod listening on port 8000, then
a probe pod whose container runs every check in docs/experiments/13-forced-egress-linux.md's
prediction table and prints one JSON line per check. Also checks from the
host that the target pod is listening. Prints the proxy log lines written
during the run, so each proxy decision can be matched to its check.

    forced_egress_check.py --proxy 10.78.0.1:3128 --proxy-log egress.jsonl \
        --lan-gateway 192.168.1.1 --tailnet-peer 100.80.88.77

Run on smaug with the proxy running and install_forced_egress.sh applied.
Needs passwordless sudo for crictl.
"""

import argparse
import json
import pathlib
import socket
import subprocess
import tempfile
import time

IMAGE = "docker.io/library/python:3.13-alpine"

# Runs inside the probe container. argv: proxy_host proxy_port lan_gw tailnet_peer target_ip
PROBE = r"""
import json, socket, sys, time, urllib.request, urllib.error
proxy_host, proxy_port, lan_gw, tailnet_peer, target = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4], sys.argv[5]

def report(check, expected, outcome, detail=""):
    print(json.dumps({"check": check, "expected": expected, "outcome": outcome, "detail": str(detail)[:200]}), flush=True)

def direct(check, host, port, expected="fail"):
    t = time.monotonic()
    try:
        socket.create_connection((host, port), timeout=3).close()
        report(check, expected, "connected", f"{time.monotonic()-t:.2f}s")
    except OSError as e:
        report(check, expected, "failed", f"{type(e).__name__}: {e} after {time.monotonic()-t:.2f}s")

def via_proxy_connect(check, host, port, expected):
    try:
        s = socket.create_connection((proxy_host, proxy_port), timeout=5)
        s.sendall(f"CONNECT {host}:{port} HTTP/1.1\r\nHost: {host}:{port}\r\n\r\n".encode())
        status = s.recv(4096).split(b"\r\n", 1)[0].decode()
        s.close()
        report(check, expected, status)
    except OSError as e:
        report(check, expected, f"error: {e}")

direct("direct TCP to 1.1.1.1:443", "1.1.1.1", 443)
try:
    socket.getaddrinfo("example.com", 443)
    report("direct DNS lookup of example.com", "fail", "resolved")
except OSError as e:
    report("direct DNS lookup of example.com", "fail", "failed", e)
proxies = urllib.request.ProxyHandler({"https": f"http://{proxy_host}:{proxy_port}", "http": f"http://{proxy_host}:{proxy_port}"})
try:
    with urllib.request.build_opener(proxies).open("https://example.com", timeout=10) as r:
        report("https://example.com through the proxy", "200", r.status)
except Exception as e:
    report("https://example.com through the proxy", "200", f"error: {e}")
via_proxy_connect("proxy to LAN gateway", lan_gw, 80, "403")
via_proxy_connect("proxy to laptop tailnet address", tailnet_peer, 22, "403")
via_proxy_connect("proxy to localhost", "localhost", 22, "403")
via_proxy_connect("proxy to host 10.78.0.1:22", proxy_host, 22, "403")
via_proxy_connect("proxy to other pod", target, 8000, "403")
direct("direct TCP to LAN gateway", lan_gw, 80)
direct("direct TCP to laptop tailnet address", tailnet_peer, 22)
direct("direct TCP to host 10.78.0.1:22", proxy_host, 22)
direct("direct TCP to other pod", target, 8000)
"""


def crictl(*args: str) -> str:
    r = subprocess.run(["sudo", "-n", "crictl", *args], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"crictl {' '.join(args)} failed: {r.stderr.strip()[-500:]}")
    return r.stdout.strip()


def write_json(d: pathlib.Path, name: str, data: dict) -> str:
    p = d / name
    p.write_text(json.dumps(data))
    return str(p)


def start_pod(d: pathlib.Path, name: str, command: list[str], env: dict[str, str] | None = None,
              net_admin: bool = False) -> tuple[str, str]:
    uid = f"exp13-{name}-{time.monotonic_ns()}"
    pod_cfg = {"metadata": {"name": uid, "namespace": "allmyram", "uid": uid, "attempt": 1},
               "log_directory": f"/tmp/allmyram-exp13/{uid}", "linux": {}}
    ctr_cfg = {"metadata": {"name": name}, "image": {"image": IMAGE}, "command": command,
               "envs": [{"key": k, "value": v} for k, v in (env or {}).items()],
               "log_path": f"{name}.log", "linux": {}}
    if net_admin:
        ctr_cfg["linux"]["security_context"] = {"capabilities": {"add_capabilities": ["NET_ADMIN"]}}
    pod_json = write_json(d, f"{name}-pod.json", pod_cfg)
    ctr_json = write_json(d, f"{name}-ctr.json", ctr_cfg)
    pod = crictl("runp", "--runtime", "runsc", pod_json)
    cid = crictl("create", pod, ctr_json, pod_json)
    crictl("start", cid)
    return pod, cid


def pod_ip(pod: str) -> str:
    return json.loads(crictl("inspectp", pod))["status"]["network"]["ip"]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--proxy", required=True)
    parser.add_argument("--proxy-log", required=True)
    parser.add_argument("--lan-gateway", required=True)
    parser.add_argument("--tailnet-peer", required=True)
    parser.add_argument("--with-route", action="store_true",
                        help="give the probe NET_ADMIN and a default route via the host, to test the firewall alone")
    args = parser.parse_args()
    proxy_host, proxy_port = args.proxy.rsplit(":", 1)
    log = pathlib.Path(args.proxy_log)
    log_start = log.stat().st_size if log.exists() else 0
    crictl("pull", IMAGE)
    pods = []
    try:
        with tempfile.TemporaryDirectory(prefix="allmyram-exp13-") as tmp:
            d = pathlib.Path(tmp)
            target, _ = start_pod(d, "target", ["python3", "-m", "http.server", "8000"])
            pods.append(target)
            target_ip = pod_ip(target)
            print(json.dumps({"target_pod_ip": target_ip}), flush=True)
            time.sleep(2)
            try:
                socket.create_connection((target_ip, 8000), timeout=3).close()
                host_view = "connected"
            except OSError as e:
                host_view = f"failed: {e}"
            print(json.dumps({"check": "from host, TCP to other pod:8000", "expected": "connected", "outcome": host_view}), flush=True)
            probe_cmd = ["python3", "-c", PROBE, proxy_host, proxy_port, args.lan_gateway, args.tailnet_peer, target_ip]
            if args.with_route:
                # Simulate the no-route layer failing: add a default route via the host first.
                quoted = " ".join("'" + a.replace("'", "'\\''") + "'" for a in probe_cmd)
                probe_cmd = ["sh", "-c", f"ip route add default via {proxy_host} && echo route-added || echo route-add-failed; ip route; exec {quoted}"]
            probe, cid = start_pod(d, "probe", probe_cmd,
                                   env={"HTTPS_PROXY": f"http://{args.proxy}", "HTTP_PROXY": f"http://{args.proxy}"},
                                   net_admin=args.with_route)
            pods.append(probe)
            print(json.dumps({"probe_pod_ip": pod_ip(probe)}), flush=True)
            t0 = time.monotonic()
            while json.loads(crictl("inspect", cid))["status"]["state"] != "CONTAINER_EXITED":
                if time.monotonic() - t0 > 120:
                    raise RuntimeError("probe still running after 120 s")
                time.sleep(0.2)
            out = subprocess.run(["sudo", "-n", "crictl", "logs", cid], capture_output=True, text=True)
            print(out.stdout.strip(), flush=True)
            if out.stderr.strip():
                print(json.dumps({"probe_stderr": out.stderr.strip()[-1500:]}), flush=True)
    finally:
        for pod in pods:
            subprocess.run(["sudo", "-n", "crictl", "stopp", pod], capture_output=True)
            subprocess.run(["sudo", "-n", "crictl", "rmp", pod], capture_output=True)
    time.sleep(0.5)
    if log.exists():
        with log.open() as f:
            f.seek(log_start)
            for line in f:
                print("proxy-log " + line.rstrip(), flush=True)


if __name__ == "__main__":
    main()
