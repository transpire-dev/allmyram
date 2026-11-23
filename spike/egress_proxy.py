#!/usr/bin/env python3
"""A deliberately crude forced-egress proxy: public internet yes, owner's networks no.

Spike code for experiments 13 and 14. An HTTP proxy that handles CONNECT
(for HTTPS and any TCP) and absolute-form plain-HTTP requests. For every
request it resolves the target itself, refuses unless every resolved address
is globally routable (which excludes private ranges, loopback, link-local,
100.64.0.0/10 and so the tailnet, ULA, multicast and reserved space), then
connects to the address it checked, never re-resolving the name. Every
decision is logged as one JSON line.

    egress_proxy.py --listen 10.78.0.1:3128 --log egress.jsonl

Run unprivileged on the runner host. Ctrl-C to stop.
"""

import argparse
import asyncio
import ipaddress
import json
import socket
import sys
import time
from urllib.parse import urlsplit

LOG = None


def log(entry: dict) -> None:
    entry = {"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), **entry}
    line = json.dumps(entry)
    print(line, file=LOG, flush=True)


async def resolve(host: str, port: int) -> list[str]:
    infos = await asyncio.get_running_loop().getaddrinfo(host, port, type=socket.SOCK_STREAM)
    return sorted({info[4][0] for info in infos})


def policy(addresses: list[str]) -> tuple[bool, str]:
    if not addresses:
        return False, "no-address"
    for a in addresses:
        ip = ipaddress.ip_address(a)
        if not ip.is_global:
            return False, f"not-global:{a}"
    return True, "public"


async def decide(client: str, host: str, port: int) -> tuple[str | None, str]:
    try:
        addresses = await resolve(host, port)
    except OSError as e:
        log({"client": client, "host": host, "port": port, "resolved": [], "decision": "deny", "rule": f"resolve-failed:{e}"})
        return None, "resolve failed"
    allowed, rule = policy(addresses)
    log({"client": client, "host": host, "port": port, "resolved": addresses,
         "decision": "allow" if allowed else "deny", "rule": rule})
    return (addresses[0] if allowed else None), rule


async def pipe(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    except (ConnectionError, asyncio.CancelledError):
        pass
    finally:
        try:
            writer.close()
        except Exception:
            pass


async def refuse(writer: asyncio.StreamWriter, reason: str) -> None:
    body = f"allmyram egress proxy refused: {reason}\n".encode()
    writer.write(b"HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nContent-Length: "
                 + str(len(body)).encode() + b"\r\nConnection: close\r\n\r\n" + body)
    await writer.drain()
    writer.close()


async def handle(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    client = writer.get_extra_info("peername")[0]
    try:
        head = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), timeout=10)
    except (asyncio.IncompleteReadError, asyncio.LimitOverrunError, asyncio.TimeoutError):
        writer.close()
        return
    request_line, *header_lines = head.decode("latin-1").split("\r\n")
    try:
        method, target, version = request_line.split(" ", 2)
    except ValueError:
        await refuse(writer, "malformed request")
        return

    if method.upper() == "CONNECT":
        host, _, port_s = target.rpartition(":")
        host = host.strip("[]")
        address, rule = await decide(client, host, int(port_s or 443))
        if address is None:
            await refuse(writer, rule)
            return
        try:
            up_r, up_w = await asyncio.wait_for(asyncio.open_connection(address, int(port_s or 443)), timeout=10)
        except (OSError, asyncio.TimeoutError) as e:
            writer.write(b"HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
            await writer.drain()
            writer.close()
            log({"client": client, "host": host, "port": port_s, "decision": "error", "rule": f"connect-failed:{e}"})
            return
        writer.write(b"HTTP/1.1 200 Connection established\r\n\r\n")
        await writer.drain()
        await asyncio.gather(pipe(reader, up_w), pipe(up_r, writer))
        return

    # Absolute-form plain HTTP: GET http://host[:port]/path HTTP/1.1
    url = urlsplit(target)
    if url.scheme != "http" or not url.hostname:
        await refuse(writer, "only CONNECT and absolute http:// URLs are supported")
        return
    port = url.port or 80
    address, rule = await decide(client, url.hostname, port)
    if address is None:
        await refuse(writer, rule)
        return
    path = url.path or "/"
    if url.query:
        path += "?" + url.query
    headers = [h for h in header_lines if h and not h.lower().startswith(("proxy-", "connection:"))]
    upstream_head = "\r\n".join([f"{method} {path} {version}", *headers, "Connection: close", "", ""]).encode("latin-1")
    try:
        up_r, up_w = await asyncio.wait_for(asyncio.open_connection(address, port), timeout=10)
    except (OSError, asyncio.TimeoutError):
        writer.write(b"HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
        await writer.drain()
        writer.close()
        return
    up_w.write(upstream_head)
    await up_w.drain()
    await asyncio.gather(pipe(reader, up_w), pipe(up_r, writer))


async def main() -> None:
    global LOG
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--listen", required=True, help="address:port to listen on (never 0.0.0.0)")
    parser.add_argument("--log", required=True, help="file to append one JSON line per decision to")
    args = parser.parse_args()
    host, _, port = args.listen.rpartition(":")
    if host in ("0.0.0.0", "::", ""):
        sys.exit("refusing to listen on all interfaces: that would make this an open proxy for the LAN")
    LOG = open(args.log, "a")
    server = await asyncio.start_server(handle, host, int(port))
    print(f"egress proxy listening on {args.listen}, logging to {args.log}", flush=True)
    async with server:
        await server.serve_forever()


if __name__ == "__main__":
    try:
        asyncio.run(main())
    except KeyboardInterrupt:
        pass
