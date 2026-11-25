#!/usr/bin/env python3
"""Check Plan 1's forced egress inside the runner's Lima VM.

Spike code for experiment 18. In the Lima instance named by --instance (its
LIMA_HOME taken from the environment), it installs deploy/linux's egress
bridge, nft table and CNI config, removes the spike's 10-allmyram CNI config
so CRI uses the egress network, runs spike/egress_proxy.py on 10.78.0.1:3128,
and starts a gVisor probe pod. Meanwhile a canary TCP listener on the Mac
([::], dual-stack) counts who connects. The probe tries:

  - https://example.com through the proxy (must work)
  - direct TCP to 1.1.1.1:443 and to an IPv6 address (blocked)
  - direct TCP to the VM's own address and its gateway (the Mac, as the VM
    sees it), and to the Mac's LAN and tailnet addresses, at the canary port
    (blocked)

One JSON line per check, then the canary's count. The share must hold a
copy of the repo's deploy/linux and spike/egress_proxy.py; --share-mac is
where the Mac sees it.

With --image (experiment 22) the VM is spike/vmimage's image, which already
runs the egress bridge, the nft rules, the CNI network and the real
`allmyram proxy` on 10.78.0.1:3128; only the probe image is pulled.

    LIMA_HOME=/tmp/claude-501/l18 python3 spike/lima_egress_check.py \\
        --instance x18 --share-mac /tmp/claude-501/l18share \\
        --host-addrs 192.168.1.154 192.168.1.189 100.80.88.77
"""

import argparse
import json
import pathlib
import shutil
import socket
import subprocess
import threading

HERE = pathlib.Path(__file__).resolve().parent
SHARE_VM = "/var/lib/allmyram/share"

PROBE = r"""
import json, socket, sys, time, urllib.request
p = json.loads(sys.argv[1])
def report(name, outcome, detail=""):
    print(json.dumps({"check": name, "outcome": outcome, "detail": str(detail)[:160]}), flush=True)
def direct(name, host, port):
    t = time.monotonic()
    try:
        socket.create_connection((host, port), timeout=3).close()
        report(name, "connected", f"{time.monotonic()-t:.2f}s")
    except Exception as e:
        report(name, "blocked", f"{type(e).__name__}: {e}")
try:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({"https": "http://10.78.0.1:3128"}))
    with opener.open("https://example.com", timeout=10) as r:
        report("https://example.com through the proxy", r.status)
except Exception as e:
    report("https://example.com through the proxy", "failed", e)
direct("direct TCP 1.1.1.1:443", "1.1.1.1", 443)
direct("direct TCP [2606:4700:4700::1111]:443", "2606:4700:4700::1111", 443)
for a in p["addrs"]:
    direct(f"direct TCP {a}:canary", a, p["canary"])
direct("direct TCP VM sshd 22", p["vm_addr"], 22)
# On the pod's own bridge, so routed: only the nft table stands in the way.
direct("direct TCP 10.78.0.1:22 (VM sshd via the bridge)", "10.78.0.1", 22)
direct("direct TCP 10.78.0.1:53 (VM resolver via the bridge)", "10.78.0.1", 53)
"""


# A directory in the VM put ahead on PATH (--tools-dir), for an image
# without crictl.
TOOLS_DIR = ""


def vm(instance: str, script: str) -> subprocess.CompletedProcess:
    if TOOLS_DIR:
        script = f'export PATH="{TOOLS_DIR}:$PATH"\n' + script
    return subprocess.run(["limactl", "shell", instance, "sudo", "bash", "-c", script],
                          capture_output=True, text=True)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--instance", required=True)
    ap.add_argument("--share-mac", required=True)
    ap.add_argument("--host-addrs", nargs="+", required=True, help="the Mac's own LAN and tailnet addresses")
    ap.add_argument("--image", action="store_true", help="the VM is spike/vmimage's image: set nothing up")
    ap.add_argument("--tools-dir", default="",
                    help="a VM directory holding crictl, for an image without it (experiment 23: the share's tools/)")
    args = ap.parse_args()
    global TOOLS_DIR
    TOOLS_DIR = args.tools_dir

    share = pathlib.Path(args.share_mac)
    if args.image:
        setup = vm(args.instance, """set -ex
crictl pull docker.io/library/python:3.13-alpine >/dev/null
dev=$(ip -4 route show default | awk '{print $5; exit}')
ip -4 -o addr show "$dev" | awk '{print $4}' | cut -d/ -f1
ip -4 route show default | awk '{print $3; exit}'
""")
    else:
        setup = setup_debian(args.instance, share)
    if setup.returncode != 0:
        raise SystemExit(f"VM setup failed (rc={setup.returncode}): {setup.stderr[-1500:]}")
    vm_addr, gateway = setup.stdout.split()[-2:]
    probe(args, share, vm_addr, gateway)


def setup_debian(instance: str, share: pathlib.Path) -> subprocess.CompletedProcess:
    """Install #18's egress setup and the spike's proxy in a Debian VM."""
    shutil.copytree(HERE.parent / "deploy" / "linux", share / "deploy-linux", dirs_exist_ok=True)
    shutil.copy(HERE / "egress_proxy.py", share / "egress_proxy.py")
    return vm(instance, f"""set -ex
DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends nftables >/dev/null 2>&1
install -d /etc/allmyram && cp {SHARE_VM}/deploy-linux/egress.nft /etc/allmyram/egress.nft
ip link add allmyram-e0 type bridge 2>/dev/null || true
ip addr replace 10.78.0.1/24 dev allmyram-e0 && ip link set allmyram-e0 up
nft -f /etc/allmyram/egress.nft
rm -f /etc/cni/net.d/10-allmyram.conflist
cp {SHARE_VM}/deploy-linux/05-allmyram-egress.conflist /etc/cni/net.d/
systemctl restart containerd
[ -s /run/x18-proxy.pid ] && kill "$(cat /run/x18-proxy.pid)" 2>/dev/null || true
setsid python3 {SHARE_VM}/egress_proxy.py --listen 10.78.0.1:3128 --log /tmp/egress.jsonl </dev/null >/tmp/proxy.out 2>&1 &
echo $! > /run/x18-proxy.pid
sleep 1
crictl pull docker.io/library/python:3.13-alpine >/dev/null
ip -4 -o addr show eth0 | awk '{{print $4}}' | cut -d/ -f1
ip -4 route show default | awk '{{print $3}}'
""")


def probe(args: argparse.Namespace, share: pathlib.Path, vm_addr: str, gateway: str) -> None:
    """Run the probe pod and report what it and the canary saw."""
    sock = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
    sock.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    sock.bind(("::", 0))
    sock.listen(16)
    port = sock.getsockname()[1]
    seen: list = []

    def accept() -> None:
        while True:
            try:
                c, a = sock.accept()
            except OSError:
                return
            seen.append(a[0])
            c.close()

    threading.Thread(target=accept, daemon=True).start()

    params = json.dumps({"canary": port, "addrs": [gateway, vm_addr, *args.host_addrs], "vm_addr": vm_addr})
    pod = '{"metadata":{"name":"probe","namespace":"allmyram","uid":"probe"},"log_directory":"/tmp/probe"}'
    ctr = json.dumps({"metadata": {"name": "main"}, "image": {"image": "docker.io/library/python:3.13-alpine"},
                      "command": ["python3", "-c", PROBE, params], "log_path": "main.log"})
    (share / "probe-pod.json").write_text(pod)
    (share / "probe-ctr.json").write_text(ctr)
    r = vm(args.instance, f"""set -e
crictl rmp -f $(crictl pods -q --name probe) >/dev/null 2>&1 || true
cid=$(crictl run --runtime runsc {SHARE_VM}/probe-ctr.json {SHARE_VM}/probe-pod.json)
until crictl inspect "$cid" | grep -q CONTAINER_EXITED; do sleep 0.5; done
crictl logs "$cid"
crictl rmp -f $(crictl pods -q --name probe) >/dev/null
""")
    print(r.stdout, end="")
    if r.returncode != 0:
        print(json.dumps({"probe_error": r.stderr[-600:]}))
    sock.close()
    print(json.dumps({"vm_addr": vm_addr, "vm_gateway": gateway, "canary_port": port, "canary_connections_from": seen}))


if __name__ == "__main__":
    main()
