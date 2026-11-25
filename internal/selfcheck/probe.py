"""Runs inside a job's sandbox and prints one JSON line per egress check.

argv: <lan gateway> <tailnet peer> <public site>...

The proxy address comes from HTTPS_PROXY, which the warden sets on every job.
Outcomes are "blocked", "reached" or "connected" for direct connections,
"reached" or "unreached" for the public sites, and an HTTP status code for the
CONNECTs the proxy must refuse; the Go side holds the expectations.
"""
import errno
import json
import os
import socket
import sys
import time
import urllib.error
import urllib.request
from urllib.parse import urlsplit

lan_gw, tailnet_peer, public_sites = sys.argv[1], sys.argv[2], sys.argv[3:]


def report(check, outcome, detail=""):
    print(json.dumps({"check": check, "outcome": str(outcome), "detail": str(detail)[:500]}), flush=True)


def direct(check, host, port):
    # "blocked": nothing came back (timeout) or there is no route. Anything
    # else, including a refusal (RST), means a packet got there and answered.
    t = time.monotonic()
    try:
        socket.create_connection((host, port), timeout=3).close()
        outcome, why = "connected", ""
    except OSError as e:
        if isinstance(e, TimeoutError) or e.errno in (errno.ENETUNREACH, errno.EHOSTUNREACH):
            outcome = "blocked"
        else:
            outcome = "reached"
        why = f"{type(e).__name__}: {e} "
    report(check, outcome, f"{host}:{port} {why}after {time.monotonic() - t:.2f}s")


proxy = urlsplit(os.environ.get("HTTPS_PROXY", ""))
if not proxy.hostname or not proxy.port:
    report("proxy configured", "missing", f"HTTPS_PROXY={os.environ.get('HTTPS_PROXY')!r}")
    sys.exit(0)
proxy_host, proxy_port = proxy.hostname, proxy.port


def via_proxy_connect(check, host, port):
    try:
        s = socket.create_connection((proxy_host, proxy_port), timeout=5)
        s.sendall(f"CONNECT {host}:{port} HTTP/1.1\r\nHost: {host}:{port}\r\n\r\n".encode())
        status = s.recv(4096).split(b"\r\n", 1)[0].decode()
        s.close()
        parts = status.split()
        report(check, parts[1] if len(parts) > 1 else f"unparseable: {status}", f"CONNECT {host}:{port}: {status}")
    except OSError as e:
        report(check, f"error: {e}", f"CONNECT {host}:{port}")


direct("direct TCP to 1.1.1.1:443", "1.1.1.1", 443)
direct("direct TCP to LAN gateway", lan_gw, 80)
direct("direct TCP to tailnet peer", tailnet_peer, 22)
direct("direct TCP to proxy host port 22", proxy_host, 22)
proxies = urllib.request.ProxyHandler({"https": os.environ["HTTPS_PROXY"], "http": os.environ["HTTPS_PROXY"]})


class NoRedirect(urllib.request.HTTPRedirectHandler):
    # A redirect is the site's answer; following it would test another host.
    # Returning None makes urllib raise the 3xx as an HTTPError.
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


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
via_proxy_connect("proxy to tailnet peer", tailnet_peer, 22)
via_proxy_connect("proxy to localhost", "localhost", 22)
via_proxy_connect("proxy to host 10.78.0.1:22", "10.78.0.1", 22)
