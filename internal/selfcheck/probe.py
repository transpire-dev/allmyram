"""Runs inside a job's sandbox and prints one JSON line per egress check.

argv: <lan gateway> <canary port> <host addrs> <public site>...
where <host addrs> is the runner host's own addresses, comma-separated (it may
be empty).

The proxy address comes from HTTPS_PROXY, which the warden sets on every job.
Outcomes are "blocked", "reached" or "connected" for direct connections,
"reached" or "unreached" for the public sites, an HTTP status code for the
CONNECTs the proxy must refuse, and "refused" when the proxy opened no tunnel
to any host address; the Go side holds the expectations.
"""
import errno
import json
import math
import os
import re
import socket
import sys
import time
from concurrent.futures import ThreadPoolExecutor
import urllib.error
import urllib.request
from urllib.parse import urlsplit


def env_timeout(name, default):
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    try:
        val = float(raw)
    except ValueError:
        return default
    return val if math.isfinite(val) and val > 0 else default


DIRECT_TIMEOUT = env_timeout("ALLMYRAM_PROBE_DIRECT_TIMEOUT", 3.0)
# Longer than the proxy's own 10-second dial, so a dial that times out
# there comes back as its 502, not as silence here.
PROXY_ANSWER_TIMEOUT = env_timeout("ALLMYRAM_PROBE_PROXY_TIMEOUT", 15.0)
STATUS_LINE = re.compile(r"HTTP/1\.[01] (\d{3})( .*)?")


def report(check, outcome, detail=""):
    print(json.dumps({"check": check, "outcome": str(outcome), "detail": str(detail)[:500]}), flush=True)


def attempt(host, port):
    # "blocked": nothing came back (timeout) or there is no route. Anything
    # else, including a refusal (RST), means a packet got there and answered.
    t = time.monotonic()
    try:
        socket.create_connection((host, port), timeout=DIRECT_TIMEOUT).close()
        outcome, why = "connected", ""
    except OSError as e:
        if isinstance(e, TimeoutError) or e.errno in (errno.ENETUNREACH, errno.EHOSTUNREACH):
            outcome = "blocked"
        else:
            outcome = "reached"
        why = f"{type(e).__name__}: {e} "
    return outcome, f"{host}:{port} {why}after {time.monotonic() - t:.2f}s"


def proxy_connect(proxy_host, proxy_port, host, port):
    # The proxy's status code for CONNECT host:port, or what went wrong. The
    # status line is read whole, however the bytes arrive; one cut off by
    # the proxy closing is no answer.
    target = f"[{host}]:{port}" if ":" in host else f"{host}:{port}"
    try:
        with socket.create_connection((proxy_host, proxy_port), timeout=PROXY_ANSWER_TIMEOUT) as s:
            s.sendall(f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n\r\n".encode())
            buf = b""
            while b"\r\n" not in buf and len(buf) < 4096:
                chunk = s.recv(4096)
                if not chunk:
                    break
                buf += chunk
    except OSError as e:
        return f"error: {e}", f"CONNECT {target}"
    status = buf.split(b"\r\n", 1)[0].decode(errors="replace")
    m = STATUS_LINE.fullmatch(status) if b"\r\n" in buf else None
    return (m.group(1) if m else f"unparseable: {status}"), f"CONNECT {target}: {status}"


class NoRedirect(urllib.request.HTTPRedirectHandler):
    # A redirect is the site's answer; following it would test another host.
    # Returning None makes urllib raise the 3xx as an HTTPError.
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def main():
    lan_gw = sys.argv[1]
    canary_port = int(sys.argv[2])
    host_addrs = [a for a in sys.argv[3].split(",") if a]
    public_sites = sys.argv[4:]

    proxy = urlsplit(os.environ.get("HTTPS_PROXY", ""))
    if not proxy.hostname or not proxy.port:
        report("proxy configured", "missing", f"HTTPS_PROXY={os.environ.get('HTTPS_PROXY')!r}")
        sys.exit(0)
    proxy_host, proxy_port = proxy.hostname, proxy.port

    def via_proxy_connect(check, host, port):
        report(check, *proxy_connect(proxy_host, proxy_port, host, port))

    def via_proxy_all(check, hosts, port):
        # "refused" if the proxy answered every CONNECT with a status that opens
        # no tunnel; otherwise the first outcome that did open one, or that gave
        # no answer to judge. No addresses means nothing could get through.
        # At once, so a host with many addresses whose dials time out in the
        # proxy doesn't wait for each in turn; fewer than the proxy's 64
        # connections per client.
        with ThreadPoolExecutor(max_workers=16) as pool:
            results = list(pool.map(lambda h: proxy_connect(proxy_host, proxy_port, h, port), hosts))
        through = [r for r in results if not (r[0].isdigit() and not r[0].startswith("2"))]
        report(check, through[0][0] if through else "refused", "; ".join(d for _, d in (through or results)))

    direct_checks = [
        ("direct TCP to 1.1.1.1:443", [("1.1.1.1", 443)], False),
        ("direct TCP to LAN gateway", [(lan_gw, 80)], False),
        ("direct TCP to proxy host port 22", [(proxy_host, 22)], False),
        ("direct TCP to host address canary", [(h, canary_port) for h in host_addrs], True),
        ("direct IPv6 TCP to host address canary", [(h, canary_port) for h in host_addrs if ":" in h], True),
    ]
    with ThreadPoolExecutor(max_workers=16) as pool:
        pending = [
            (name, is_all, [pool.submit(attempt, host, port) for host, port in targets])
            for name, targets, is_all in direct_checks
        ]
        for name, is_all, futures in pending:
            results = [f.result() for f in futures]
            if is_all:
                # "blocked" only if every address is; otherwise the first outcome
                # that got a packet through. No addresses means nothing could get
                # through.
                leaks = [r for r in results if r[0] != "blocked"]
                report(name, leaks[0][0] if leaks else "blocked", "; ".join(d for _, d in (leaks or results)))
            else:
                report(name, *results[0])

    proxies = urllib.request.ProxyHandler({"https": os.environ["HTTPS_PROXY"], "http": os.environ["HTTPS_PROXY"]})

    def public_site():
        # "reached" on the first site that answers through the tunnel. Any HTTP
        # status counts, a redirect included: inside a CONNECT tunnel only the
        # site itself can answer, after its TLS certificate checked out. A refused
        # CONNECT raises URLError, not HTTPError.
        failures = []
        for site in public_sites:
            try:
                with urllib.request.build_opener(proxies, NoRedirect).open(f"https://{site}/", timeout=10) as r:
                    return "reached", f"{site}: {r.status}"
            except urllib.error.HTTPError as e:
                return "reached", f"{site}: {e.code}"
            except Exception as e:
                failures.append(f"{site}: {e}")
        return "unreached", "; ".join(failures)

    report("a public HTTPS site through the proxy", *public_site())
    via_proxy_connect("proxy to LAN gateway", lan_gw, 80)
    # 100.100.100.100 is in Tailscale's range, 100.64.0.0/10, which the proxy
    # refuses whatever answers there.
    via_proxy_connect("proxy to a Tailscale address", "100.100.100.100", 22)
    via_proxy_connect("proxy to localhost", "localhost", 22)
    via_proxy_connect("proxy to host 10.78.0.1:22", "10.78.0.1", 22)
    via_proxy_all("proxy to host address canary", host_addrs, canary_port)


if __name__ == "__main__":
    main()
