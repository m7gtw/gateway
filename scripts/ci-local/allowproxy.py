#!/usr/bin/env python3
"""The only way out of phase one: a CONNECT proxy with a host allowlist.

The runner fetching dependencies sits on an internal Docker network with no
route out; this proxy, on that network and on one with egress, tunnels
CONNECT to port 443 of the allowed hosts and refuses everything else with
403: another host, another port, a plain HTTP request, an IP address. The
names are matched exactly (no suffix match: proxy.golang.org.evil.example
is not proxy.golang.org). TLS stays end to end; the proxy sees only the
name. One JSON line per decision on stdout.

    allowproxy.py --listen 0.0.0.0:3128 --allow proxy.golang.org,sum.golang.org,registry.npmjs.org

Standard library only.
"""
import argparse
import asyncio
import ipaddress
import json
import re
import sys

MAX_HEAD = 8192
HOST = re.compile(r"[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+")


def decide(head, allowed, ports=(443,)):
    """(host, port) to tunnel to, or (None, reason) for a refusal."""
    try:
        line = head.split(b"\r\n", 1)[0].decode("ascii")
        method, target, version = line.split(" ")
    except (UnicodeDecodeError, ValueError):
        return None, "malformed request line"
    if method != "CONNECT":
        return None, f"method {method[:16]} (only CONNECT)"
    if not version.startswith("HTTP/1."):
        return None, "not HTTP/1.x"
    host, _, port = target.rpartition(":")
    host = host.lower()
    if not port.isdigit() or int(port) not in ports:
        return None, f"port {port[:8]}"
    try:
        ipaddress.ip_address(host.strip("[]"))
        return None, "an IP address, not a host name"
    except ValueError:
        pass
    if not HOST.fullmatch(host):
        return None, "not a host name"
    if host not in allowed:
        return None, f"host {host} not allowed"
    return (host, int(port)), None


def log(**fields):
    print(json.dumps(fields, sort_keys=True), flush=True)


async def pipe(reader, writer):
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    except (ConnectionError, asyncio.CancelledError):
        pass
    finally:
        writer.close()


async def handle(reader, writer, allowed, ports):
    try:
        head = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), timeout=10)
    except (asyncio.IncompleteReadError, asyncio.LimitOverrunError, asyncio.TimeoutError, ConnectionError):
        writer.close()
        return
    target, reason = decide(head, allowed, ports)
    if target is None:
        log(decision="refused", reason=reason)
        writer.write(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
        await writer.drain()
        writer.close()
        return
    try:
        up_reader, up_writer = await asyncio.wait_for(asyncio.open_connection(*target), timeout=15)
    except (OSError, asyncio.TimeoutError):
        log(decision="unreachable", host=target[0])
        writer.write(b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
        await writer.drain()
        writer.close()
        return
    log(decision="tunnel", host=target[0], port=target[1])
    writer.write(b"HTTP/1.1 200 Connection Established\r\n\r\n")
    await writer.drain()
    await asyncio.gather(pipe(reader, up_writer), pipe(up_reader, writer))


async def serve(listen, allowed, ports, ready=None):
    host, _, port = listen.rpartition(":")
    server = await asyncio.start_server(lambda r, w: handle(r, w, allowed, ports), host, int(port), limit=MAX_HEAD)
    if ready is not None:
        ready(server.sockets[0].getsockname()[1])
    log(decision="listening", allowed=sorted(allowed), ports=list(ports))
    async with server:
        await server.serve_forever()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--listen", default="0.0.0.0:3128")
    parser.add_argument("--allow", required=True, help="comma-separated host names")
    parser.add_argument("--ports", default="443", help="comma-separated ports (default 443)")
    args = parser.parse_args(argv)
    allowed = {h.strip().lower() for h in args.allow.split(",") if h.strip()}
    ports = tuple(int(p) for p in args.ports.split(","))
    try:
        asyncio.run(serve(args.listen, allowed, ports))
    except KeyboardInterrupt:
        return 0
    return 0


if __name__ == "__main__":
    sys.exit(main())
