#!/usr/bin/env python3
"""The runner proves its own isolation, from the inside.

    probe.py --quick           before every test-phase command (runner.sh):
                               the properties below that take no time; exit
                               1 with the failed ones named
    probe.py --phase test      the full proof of the test phase, services
                               included (scripts/sandbox.py prove)
    probe.py --phase fetch     the full proof of phase one: only the
                               allowlisted hosts, only through the proxy

Properties of every runner: user 1001, no capability in any set,
no-new-privileges, a seccomp filter, a read-only root, no Docker socket
anywhere, none of this Mac's credential paths (~/.aws, ~/.config/gh,
~/.ssh, ~/.docker, gcloud, .env.local) and no /Users. The test phase also:
no interface but loopback, 1.1.1.1 and github.com unreachable, a public name
unresolvable, the host's Docker gateway names unresolvable, the test
services reachable on loopback, a user and network namespace allowed (the
Go tests run in one) and a mount namespace refused. Phase one: 1.1.1.1
unreachable directly, github.com refused by the proxy, the Go module proxy
and the npm registry tunnelled. Standard library only; one JSON line.
"""
import argparse
import json
import os
from pathlib import Path
import socket
import subprocess
import sys

CREDENTIAL_PATHS = (".aws", ".config/gh", ".ssh", ".docker", ".config/gcloud", ".kube", ".netrc", ".env.local",
                    ".gitconfig", ".npmrc")
SOCKETS = ("/var/run/docker.sock", "/run/docker.sock", "/var/run/orbstack.sock", "/run/host-services")
HOST_NAMES = ("host.docker.internal", "host.orb.internal", "gateway.docker.internal", "docker.for.mac.localhost")


def status_field(name):
    for line in Path("/proc/self/status").read_text().splitlines():
        if line.startswith(name + ":"):
            return line.split(":", 1)[1].strip()
    return None


def connect(host, port, timeout=3):
    """None when it connected; else the error's name."""
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return None
    except OSError as error:
        return type(error).__name__ + (f" errno {error.errno}" if error.errno else "")


def resolves(name):
    try:
        return bool(socket.getaddrinfo(name, 443, proto=socket.IPPROTO_TCP))
    except OSError:
        return False


def sockets_found():
    """Every Docker-looking socket in the usual places and in the shallow
    directories a mount would put one (not the caches' depths)."""
    found = [path for path in SOCKETS if os.path.exists(path)]
    for root, depth in (("/run", 3), ("/var/run", 3), ("/tmp", 2), ("/home", 3), ("/src", 1), ("/", 1)):
        for dirpath, dirnames, filenames in os.walk(root):
            if dirpath.count("/") - root.rstrip("/").count("/") >= depth or dirpath.startswith("/proc"):
                dirnames[:] = []
            for name in filenames + dirnames:
                if name.endswith(".sock") and ("docker" in name or "orb" in name or "containerd" in name):
                    found.append(os.path.join(dirpath, name))
    return sorted(set(found))


def base_checks():
    checks = {}
    checks["user is 1001"] = os.getuid() == 1001 and os.geteuid() == 1001
    checks["no capability"] = all(status_field(f) == "0000000000000000" for f in ("CapInh", "CapPrm", "CapEff", "CapAmb"))
    checks["no-new-privileges"] = status_field("NoNewPrivs") == "1"
    checks["seccomp filter"] = status_field("Seccomp") == "2"
    try:
        Path("/etc/m7gtw-probe").write_text("x")
        checks["read-only root"] = False
    except OSError:
        checks["read-only root"] = True
    checks["no Docker socket"] = not sockets_found()
    home = Path(os.environ.get("HOME", "/home/runner"))
    leaked = [str(home / rel) for rel in CREDENTIAL_PATHS if (home / rel).exists()]
    leaked += [str(p) for p in (Path("/src/.env.local"), Path("/root/.aws")) if p.exists()]
    checks["no credential path"] = not leaked
    checks["no /Users"] = not os.path.exists("/Users")
    return checks


def interfaces():
    return sorted(name for name in os.listdir("/sys/class/net"))


def test_checks(full):
    checks = {}
    checks["loopback only"] = interfaces() == ["lo"]
    checks["1.1.1.1 unreachable"] = connect("1.1.1.1", 443, timeout=2) is not None
    if full:
        checks["github.com does not resolve"] = not resolves("github.com")
        checks["140.82.112.3:443 (github.com) unreachable"] = connect("140.82.112.3", 443, timeout=2) is not None
        checks["Docker host names do not resolve"] = not any(resolves(name) for name in HOST_NAMES)
        unshare = subprocess.run(["unshare", "--net", "--map-root-user", "true"], capture_output=True)
        checks["a user and network namespace (cmd/denynet)"] = unshare.returncode == 0
        mount = subprocess.run(["unshare", "--mount", "--map-root-user", "true"], capture_output=True)
        checks["a mount namespace refused"] = mount.returncode != 0
        services = os.environ.get("GATEWAY_TEST_SERVICES_FILE")
        if services:
            env = json.loads(Path(services).read_text())["env"]
            for key in ("GATEWAY_TEST_MEMCACHED_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_ADDRESS"):
                host, port = env[key].rsplit(":", 1)
                checks[f"service {key} reachable"] = connect(host, int(port)) is None
            postgres = env["GATEWAY_TEST_DATABASE_URL"].split("@", 1)[1].split("/", 1)[0]
            host, port = postgres.rsplit(":", 1)
            checks["service PostgreSQL reachable"] = connect(host, int(port)) is None
            redis = env["GATEWAY_TEST_REDIS_URL"].split("//", 1)[1].split("/", 1)[0]
            checks["service Redis reachable"] = connect(redis.rsplit(":", 1)[0], int(redis.rsplit(":", 1)[1])) is None
        else:
            checks["services file given"] = False
    return checks


def through_proxy(host, port=443):
    """The proxy's answer to CONNECT host:port: its status code, or an error."""
    proxy = os.environ.get("HTTPS_PROXY", "").removeprefix("http://").rstrip("/")
    phost, pport = proxy.rsplit(":", 1)
    try:
        with socket.create_connection((phost, int(pport)), timeout=10) as conn:
            conn.sendall(f"CONNECT {host}:{port} HTTP/1.1\r\nHost: {host}:{port}\r\n\r\n".encode())
            answer = conn.recv(256).decode(errors="replace")
            return int(answer.split(" ", 2)[1])
    except (OSError, ValueError, IndexError) as error:
        return type(error).__name__


def fetch_checks():
    checks = {}
    checks["1.1.1.1 unreachable directly"] = connect("1.1.1.1", 443, timeout=3) is not None
    checks["140.82.112.3:443 (github.com) unreachable directly"] = connect("140.82.112.3", 443, timeout=3) is not None
    checks["github.com refused by the proxy"] = through_proxy("github.com") == 403
    checks["1.1.1.1 refused by the proxy"] = through_proxy("1.1.1.1") == 403
    checks["proxy.golang.org:80 refused by the proxy"] = through_proxy("proxy.golang.org", 80) == 403
    checks["proxy.golang.org tunnelled"] = through_proxy("proxy.golang.org") == 200
    checks["registry.npmjs.org tunnelled"] = through_proxy("registry.npmjs.org") == 200
    return checks


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--quick", action="store_true")
    parser.add_argument("--phase", choices=("test", "fetch"))
    args = parser.parse_args(argv)
    checks = base_checks()
    if args.quick:
        checks.update(test_checks(full=False))
    elif args.phase == "test":
        checks.update(test_checks(full=True))
    elif args.phase == "fetch":
        checks.update(fetch_checks())
    failed = sorted(name for name, ok in checks.items() if not ok)
    if args.quick:
        if failed:
            print(json.dumps({"probe": "FAILED", "failed": failed}), file=sys.stderr)
            print("probe: the runner is not isolated; nothing runs", file=sys.stderr)
            return 1
        print(f"probe: isolated ({len(checks)} properties)", file=sys.stderr)
        return 0
    print(json.dumps({"probe": args.phase, "passed": sorted(n for n, ok in checks.items() if ok), "failed": failed},
                     indent=1))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
