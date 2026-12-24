#!/usr/bin/env python3
"""Certify an installed gateway executable on one OS/architecture.

The same checks run against every launcher: the host itself, the host through
Rosetta 2 (darwin/amd64 on Apple silicon), or a read-only Linux container of a
chosen platform. The harness owns every resource it creates: an ephemeral
PostgreSQL container, a Docker network, loopback mock providers, host
processes and temporary directories, all removed at the end, and the last
check fails unless their absence is proved. Inference goes only to the mocks;
no provider, cloud or paid service is contacted. Secrets are generated per run;
the report is scrubbed of them and checked before it is written.

The container launcher reaches the host's loopback mocks through
host.docker.internal, as OrbStack and Docker Desktop provide.

On Windows the host launcher runs the executable with no Docker at all: an
owned PostgreSQL from native binaries (--postgres native --postgres-bin), the
console control event CTRL_BREAK instead of SIGTERM/SIGINT, Windows wording
for the expected errors, and a registry scan beside the file scan.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import http.server
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

WINDOWS = os.name == "nt"
EXE = ".exe" if WINDOWS else ""

# The same pinned PostgreSQL the deployment guide runs next to the binary.
POSTGRES_IMAGE = "postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab"
# A plain Linux userland for container launchers; the executable is static.
LINUX_IMAGE = "alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce"
LABEL = "m7gtw.certify-runtime"
LATEST_MIGRATION = "SELECT max(version) || '/' || count(*) FROM gateway_schema_migrations"
GATEWAY_TABLES = "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name LIKE 'gateway_%'"

# The storage block of CONFIG as the upgrade source (--upgrade-from, a build
# before this change) spells it.
PREVIOUS_STORAGE = ("storage:\n  database_url_env: GATEWAY_DATABASE_URL\n  database:\n",
                    "storage:\n  database_url_env: GATEWAY_DATABASE_URL\n  postgres:\n")

CONFIG = """version: 1
listen: "{listen}"
lifecycle:
  drain_delay: 2s
  shutdown_timeout: 20s
logging:
  level: info
features:
  ui: true
  admin_viewer: true
  console_users: true
  identity_management: true
  team_management: true
  usage_analytics: true
  request_logs: true
  chat_completions: true
  otlp_logs: false
  otlp_traces: false
storage:
  database_url_env: GATEWAY_DATABASE_URL
  database:
    max_connections: 8
    min_connections: 0
    connect_timeout: 3s
    acquire_timeout: 3s
    startup_timeout: 8s
    migration_timeout: 180s
    tls:
      mode: disable
admin:
  token_sha256_env: CERT_ADMIN_HASH
  viewer_token_sha256_env: CERT_VIEWER_HASH
  session_key_env: CERT_SESSION_KEY
  allow_insecure_http: true
keys:
  - id: cert-bootstrap
    principal: cert-bootstrap
    team: cert-bootstrap
    kind: service_account
    sha256_env: CERT_CLIENT_HASH
    allowed_models: [cert-chat, cert-slow, cert-bench-instant, cert-bench-held]
    scopes: ["route:models", "route:chat"]
providers:
  - id: cert-mock
    protocol: openai
    base_url: http://{mock_host}:{mock_port}/v1
    api_key_env: CERT_MOCK_KEY
  - id: cert-bench
    protocol: openai
    base_url: http://{mock_host}:{bench_port}/v1
    api_key_env: CERT_MOCK_KEY
models:
  - id: cert-chat
    capabilities: [chat]
    targets: [{{provider: cert-mock, model: upstream-fast}}]
  - id: cert-slow
    capabilities: [chat]
    targets: [{{provider: cert-mock, model: upstream-slow}}]
  - id: cert-bench-instant
    capabilities: [chat]
    targets: [{{provider: cert-bench, model: "m@0ms,0ms"}}]
  - id: cert-bench-held
    capabilities: [chat]
    targets: [{{provider: cert-bench, model: "m@50ms,5ms"}}]
mcp_servers: []
rate_policies: []
"""


# A public self-signed CA certificate (its key was discarded when it was made),
# mounted as network.ca_file_env to exercise the mounted-file reader. It never
# verifies anything: no TLS connection uses it.
TRUST_FIXTURE_PEM = """-----BEGIN CERTIFICATE-----
MIIBpzCCAU2gAwIBAgIUd5SNfw4h9nqgUuKUifu5dXsrauswCgYIKoZIzj0EAwIw
KDEmMCQGA1UEAwwdY2VydGlmeS1ydW50aW1lIHRydXN0IGZpeHR1cmUwIBcNMjYx
MTE0MTEzODQ5WhgPMjEyNjEwMjExMTM4NDlaMCgxJjAkBgNVBAMMHWNlcnRpZnkt
cnVudGltZSB0cnVzdCBmaXh0dXJlMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE
c+sCZOJK8F/A93oJUaZ2bTgpxK1i+yr7O9MVYERIVxmvxQYv8o/Ll9qCwhfliKrh
q14O9pJDKpBUy+INiAbHvKNTMFEwHQYDVR0OBBYEFNd6LCfHdErjfhfGU3Htkn+J
zCPrMB8GA1UdIwQYMBaAFNd6LCfHdErjfhfGU3Htkn+JzCPrMA8GA1UdEwEB/wQF
MAMBAf8wCgYIKoZIzj0EAwIDSAAwRQIhAOaZ6+kfCt5UlyoSm9WWKgXgYn1JtBQQ
1ukwBZw7f8h7AiAgGAr7leH/8tiBZQLFbP90Wf0HTXVf+HsYLGLrGiB1KQ==
-----END CERTIFICATE-----
"""


class Failed(Exception):
    pass


class Semantics:
    """How the platform under test stops a process and words two expected errors.

    POSIX: SIGTERM drains, SIGINT stops. Windows has neither: a console process
    receives CTRL_BREAK_EVENT, which Go delivers as os.Interrupt (the gateway
    drains on it), and nothing else can be sent to one process group, so both
    stops use it. The check names say which event was sent."""

    def __init__(self, windows):
        if windows:
            # signal.CTRL_BREAK_EVENT exists only on Windows; its value is 1.
            brk = getattr(signal, "CTRL_BREAK_EVENT", 1)
            self.drain, self.drain_name = brk, "ctrl_break"
            self.stop, self.stop_name = brk, "second_ctrl_break"
            self.not_found = "The system cannot find the file specified"
            self.in_use = "Only one usage of each socket address"
        else:
            self.drain, self.drain_name = signal.SIGTERM, "sigterm"
            self.stop, self.stop_name = signal.SIGINT, "sigint"
            self.not_found = "no such file or directory"
            self.in_use = "address already in use"


POSIX = Semantics(False)


def bench_env(run, client):
    """The load generator's environment. Windows sockets do not initialise
    without SystemRoot, so it is passed through there."""
    env = {"PATH": os.environ.get("PATH", ""), "CERT_BENCH_KEY": client, "HOME": str(run.work / "bench-home")}
    if WINDOWS:
        env.update({k: os.environ[k] for k in ("SystemRoot", "SystemDrive") if k in os.environ})
        env.update({"USERPROFILE": env["HOME"], "TEMP": str(run.work / "bench-home"), "TMP": str(run.work / "bench-home")})
    return env


def describe_executable(path: Path) -> str:
    """`file -b`, or where there is no `file` (Windows), the same wording read
    from the PE header, so one --expect-file-type works on both."""
    if shutil.which("file"):
        r = subprocess.run(["file", "-b", str(path)], capture_output=True, text=True)
        if r.returncode == 0 and r.stdout.strip():
            return r.stdout.strip()
    return pe_description(path)


def pe_description(path: Path) -> str:
    with path.open("rb") as source:
        head = source.read(4096)
    if head[:2] == b"MZ" and len(head) >= 0x40:
        pe = int.from_bytes(head[0x3C:0x40], "little")
        if head[pe:pe + 4] == b"PE\0\0" and len(head) >= pe + 24 + 70:
            machine = int.from_bytes(head[pe + 4:pe + 6], "little")
            optional = pe + 24
            magic = int.from_bytes(head[optional:optional + 2], "little")
            subsystem = int.from_bytes(head[optional + 68:optional + 70], "little")
            kind = {0x20B: "PE32+", 0x10B: "PE32"}.get(magic, "PE")
            arch = {0x8664: "x86-64", 0xAA64: "Aarch64", 0x14C: "Intel 80386"}.get(machine, hex(machine))
            sub = {2: "GUI", 3: "console"}.get(subsystem, f"subsystem {subsystem}")
            return f"{kind} executable ({sub}) {arch}, for MS Windows"
    return "unknown: no file command and not a PE executable"


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_port_free(port, seconds=10) -> bool:
    """Docker can release a published port a moment after the container goes."""
    deadline = time.monotonic() + seconds
    while not port_is_free(port):
        if time.monotonic() > deadline:
            return False
        time.sleep(0.2)
    return True


def port_is_free(port) -> bool:
    """True when nothing listens there; like Go's listener, a TIME_WAIT leftover does not count."""
    with socket.socket() as s:
        # On Windows SO_REUSEADDR lets a bind steal a port another socket
        # listens on; a plain bind is what Go's listener does there.
        if not WINDOWS:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            s.bind(("127.0.0.1", port))
            return True
        except OSError:
            return False


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def docker(*args, check=True, timeout=180):
    result = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=timeout)
    if check and result.returncode != 0:
        raise Failed("docker " + args[0] + " failed: " + (result.stderr or "").strip()[-300:])
    return result


# ---------------------------------------------------------------- mock provider


class Mock(http.server.ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 512

    def __init__(self, key):
        self.key = key
        self.calls = 0
        self.lock = threading.Lock()
        super().__init__(("127.0.0.1", 0), MockHandler)


class MockHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0") or 0)
        body = json.loads(self.rfile.read(length) or b"{}")
        if self.path != "/v1/chat/completions" or self.headers.get("Authorization") != "Bearer " + self.server.key:
            self.send_error(403)
            return
        with self.server.lock:
            self.server.calls += 1
        if body.get("model") == "upstream-slow":
            time.sleep(3)
        if body.get("stream"):
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()
            for piece in ("synthetic ", "stream"):
                chunk = {"id": "c", "object": "chat.completion.chunk", "model": body["model"],
                         "choices": [{"index": 0, "delta": {"content": piece}, "finish_reason": None}]}
                self._chunk("data: " + json.dumps(chunk) + "\n\n")
            done = {"id": "c", "object": "chat.completion.chunk", "model": body["model"],
                    "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}}
            self._chunk("data: " + json.dumps(done) + "\n\n")
            self._chunk("data: [DONE]\n\n")
            self.wfile.write(b"0\r\n\r\n")
            return
        raw = json.dumps({"id": "c", "object": "chat.completion", "model": body.get("model"),
                          "choices": [{"index": 0, "message": {"role": "assistant", "content": "synthetic"}, "finish_reason": "stop"}],
                          "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _chunk(self, text):
        data = text.encode()
        self.wfile.write(b"%x\r\n%s\r\n" % (len(data), data))
        self.wfile.flush()


# ---------------------------------------------------------------- HTTP client


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_a, **_k):
        return None


OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def call(base, method, path, body=None, bearer="", cookie="", csrf="", timeout=30, raw=False):
    headers = {}
    if bearer:
        headers["Authorization"] = "Bearer " + bearer
    if cookie:
        headers["Cookie"] = cookie
    if csrf:
        headers["X-CSRF-Token"] = csrf
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    request = urllib.request.Request(base + path, data=data, method=method, headers=headers)
    try:
        response = OPENER.open(request, timeout=timeout)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        payload = response.read()
        if raw:
            return response.status, response.headers, payload
        try:
            parsed = json.loads(payload) if payload else None
        except ValueError:
            parsed = None
        return response.status, response.headers, parsed


def safe_call(*args, **kwargs):
    """call(), with a transport failure reported as status 0 instead of raised."""
    try:
        return call(*args, **kwargs)
    except (OSError, ValueError) as error:  # includes http.client errors and timeouts
        return 0, {}, type(error).__name__


def teams(base, cookie):
    status, _, page = safe_call(base, "GET", "/api/v1/admin/teams", cookie=cookie)
    return status, (page.get("data", []) if isinstance(page, dict) else [])


# ---------------------------------------------------------------- launchers


class HostProcess:
    def __init__(self, popen, log_path):
        self.popen, self.log_path = popen, log_path

    def signal(self, sig):
        # On Windows send_signal(CTRL_BREAK_EVENT) is GenerateConsoleCtrlEvent
        # for the process group the gateway leads (CREATE_NEW_PROCESS_GROUP).
        if self.alive():
            self.popen.send_signal(sig)

    def wait(self, timeout):
        try:
            return self.popen.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            return None

    def alive(self):
        return self.popen.poll() is None

    def rss_kib(self):
        if WINDOWS:
            return windows_working_set_kib(self.popen.pid)
        out = subprocess.run(["ps", "-o", "rss=", "-p", str(self.popen.pid)], capture_output=True, text=True).stdout.strip()
        return int(out) if out.isdigit() else None

    def logs(self):
        return self.log_path.read_text(errors="replace")

    def shm(self):
        return []

    def written(self):
        return []  # host writes are found by scanning the watched directories

    def kill(self):
        if self.alive():
            self.popen.kill()
            self.popen.wait(timeout=10)


class HostLauncher:
    """Runs the executable as a host process, optionally through a prefix such as `arch -x86_64`."""

    def __init__(self, binary: Path, prefix, work: Path):
        self.binary, self.prefix, self.work = binary, list(prefix), work
        self.mock_host = "127.0.0.1"
        self.semantics = Semantics(WINDOWS)
        self.registry_before = None

    def with_artifact(self, binary):
        other = HostLauncher(binary, self.prefix, self.work)
        other.__dict__.update({k: v for k, v in self.__dict__.items() if k not in ("binary",)})
        other.binary = binary
        return other

    def argv(self, args):
        return [*self.prefix, str(self.binary), *args]

    def prepare(self, run, pg_port, gw_port, net):
        if WINDOWS:  # before the first gateway command, so every one is covered
            self.registry_before = registry_snapshot()
        self.run_state, self.gw_port = run, gw_port
        self.dsn = f"postgres://cert:{run.pg_password}@127.0.0.1:{pg_port}/cert?sslmode=disable"
        self.listen = f"127.0.0.1:{gw_port}"
        self.config_path = str(run.config_dir / "gateway.yaml")

    def env(self, base, overrides=None):
        # TMPDIR points at a watched directory, so a temporary file is found too.
        if WINDOWS:
            # Every per-user and temporary location Go or the system could
            # write to points into the watched home and tmp directories.
            root = os.environ.get("SystemRoot", r"C:\Windows")
            home = self.work / "home"
            env = {"SystemRoot": root, "SystemDrive": os.environ.get("SystemDrive", "C:"),
                   "PATH": root + "\\System32;" + root, "USERPROFILE": str(home), "HOME": str(home),
                   "APPDATA": str(home / "AppData" / "Roaming"), "LOCALAPPDATA": str(home / "AppData" / "Local"),
                   "PROGRAMDATA": str(home / "ProgramData"), "ALLUSERSPROFILE": str(home / "ProgramData"),
                   "TEMP": str(self.work / "tmp"), "TMP": str(self.work / "tmp")}
        else:
            env = {"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "HOME": str(self.work / "home"), "TMPDIR": str(self.work / "tmp")}
        env.update(base)
        env.update(overrides or {})
        return {k: v for k, v in env.items() if v is not None}

    def run(self, args, env, timeout=30):
        try:
            r = subprocess.run(self.argv(args), env=env, cwd=self.work / "cwd", capture_output=True, text=True, timeout=timeout)
            result = (r.returncode, r.stdout, r.stderr)
        except subprocess.TimeoutExpired as error:
            text = error.stdout.decode(errors="replace") if isinstance(error.stdout, bytes) else (error.stdout or "")
            result = (None, text, "")
        self.run_state.outputs.append(result[1] + result[2])
        return result

    def run_beside(self, process, env, timeout=40):
        """A second instance in the same network namespace as process."""
        return self.run([], env, timeout)

    def start(self, env, name="gateway"):
        if not wait_port_free(self.gw_port):
            raise Failed("the gateway port was taken by another process before start")
        log = self.work / "logs" / f"{name}-{secrets.token_hex(3)}.log"
        handle = log.open("wb")
        # A process group of its own lets CTRL_BREAK reach the gateway alone.
        flags = subprocess.CREATE_NEW_PROCESS_GROUP if WINDOWS else 0
        popen = subprocess.Popen(self.argv([]), env=env, cwd=self.work / "cwd", stdout=handle, stderr=subprocess.STDOUT, creationflags=flags)
        handle.close()
        process = HostProcess(popen, log)
        self.run_state.processes.append(process)
        return process

    def written_paths(self):
        found = []
        for root in ("cwd", "home", "tmp"):
            found += [str(p.relative_to(self.work)) for p in (self.work / root).rglob("*")]
        expected = {self.work / "install" / (n + EXE) for n in ("gateway", "gateway-previous")}
        found += [str(p.relative_to(self.work)) for p in (self.work / "install").rglob("*") if p not in expected]
        mounted = self.work / "config" / "mounted"
        expected = {self.work / "config" / n for n in ("gateway.yaml", "unknown-field.yaml", "previous.yaml", "mounted-files.yaml", "mounted")}
        found += [str(p.relative_to(self.work)) for p in (self.work / "config").rglob("*")
                  if p not in expected and p.parent != mounted]
        if WINDOWS:
            if self.registry_before is None:
                found.append("registry not inspected: no baseline")
            else:
                after = registry_snapshot()
                found += ["registry: " + k for k in sorted(after - self.registry_before)][:20]
        return found

    def cleanup(self):
        pass


def container_diff(name, baseline):
    diff = docker("diff", name, check=False)
    if diff.returncode != 0:
        return ["docker diff unavailable for " + name]
    # The runtime itself adds files at creation (OrbStack injects its root CA); a
    # control container with the same flags shows them, and only the rest counts.
    return [line for line in diff.stdout.splitlines() if line.strip() and line not in baseline]


class ContainerProcess:
    def __init__(self, name, baseline=frozenset(), run_id=""):
        self.name = name
        self.final_logs = None
        self.baseline = baseline
        self.run_id = run_id

    def signal(self, sig):
        docker("kill", "--signal", signal.Signals(sig).name, self.name, check=False)

    def wait(self, timeout):
        try:
            r = docker("wait", self.name, check=False, timeout=timeout)
        except subprocess.TimeoutExpired:
            return None
        out = r.stdout.strip()
        return int(out) if out.lstrip("-").isdigit() else None

    def alive(self):
        r = docker("inspect", "-f", "{{.State.Running}}", self.name, check=False)
        return r.stdout.strip() == "true"

    def rss_kib(self):
        r = docker("stats", "--no-stream", "--format", "{{.MemUsage}}", self.name, check=False)
        text = r.stdout.split("/")[0].strip()
        for unit, factor in (("GiB", 1 << 20), ("MiB", 1 << 10), ("KiB", 1), ("kB", 1), ("B", 1 / 1024)):
            if text.endswith(unit):
                try:
                    return int(float(text[: -len(unit)]) * factor)
                except ValueError:
                    return None
        return None

    def logs(self):
        if self.final_logs is not None:
            return self.final_logs
        r = docker("logs", self.name, check=False)
        return r.stdout + r.stderr

    def shm(self):
        """Anything in /dev/shm, the one writable path under --read-only, read while the
        gateway runs by a helper that shares its IPC namespace (the image has no shell)."""
        if not self.alive():
            return ["/dev/shm not inspected: container stopped"]
        shm = docker("run", "--rm", "--label", f"{LABEL}={self.run_id}", "--ipc", "container:" + self.name, LINUX_IMAGE, "ls", "-A", "/dev/shm", check=False)
        return ["/dev/shm/" + n for n in shm.stdout.split()] if shm.returncode == 0 else ["/dev/shm unreadable"]

    def written(self):
        """Changes in the container's own filesystem; works after the container exits."""
        return container_diff(self.name, self.baseline)

    def kill(self):
        if self.final_logs is None:
            self.final_logs = self.logs()
        docker("rm", "-f", self.name, check=False)


class ContainerLauncher:
    """Runs the gateway in a read-only Linux container of one platform, as a non-root user.

    Without an image, a plain userland runs the mounted executable as user 65532.
    With an image, the image runs as built: its own /gateway, user and working
    directory, with nothing mounted over them."""

    def __init__(self, binary: Path, platform, work: Path, run_id, image=None):
        self.binary, self.platform, self.work, self.run_id, self.image = binary, platform, work, run_id, image
        self.mock_host = "host.docker.internal"
        self.semantics = POSIX
        self.count = 0
        self.entry = "/gateway" if image else "/usr/local/bin/gateway"
        self.ref = image or LINUX_IMAGE

    def with_artifact(self, artifact):
        """The same launcher for an earlier build: an executable path, or an image reference."""
        other = ContainerLauncher(self.binary, self.platform, self.work, self.run_id, self.image)
        other.__dict__.update(self.__dict__)
        other._baseline = None
        if self.image:
            other.image = other.ref = str(artifact)
        else:
            other.binary = artifact
        return other

    def prepare(self, run, pg_port, gw_port, net):
        self.run_state, self.gw_port, self.net = run, gw_port, net
        self.dsn = f"postgres://cert:{run.pg_password}@{run.pg_name}:5432/cert?sslmode=disable"
        self.listen = ":8080"
        self.config_dir = run.config_dir
        # Mounted beside, never over, the image's own /etc/gateway.
        self.config_path = "/etc/certify/gateway.yaml"

    def env(self, base, overrides=None):
        env = dict(base)
        env.update(overrides or {})
        return {k: v for k, v in env.items() if v is not None}

    def _base(self, env, name, publish=False, network=None, server=False):
        envfile = self.work / "env" / f"{name}.env"
        envfile.write_text("".join(f"{k}={v}\n" for k, v in env.items()))
        envfile.chmod(0o600)
        argv = ["run", "--name", name, "--label", f"{LABEL}={self.run_id}", "--platform", self.platform,
                "--network", network or self.net, "--read-only", "--cap-drop", "ALL",
                "--security-opt", "no-new-privileges:true", "--env-file", str(envfile),
                "-v", f"{self.config_dir}:/etc/certify:ro"]
        if not self.image:
            argv += ["--user", "65532:65532", "-w", "/", "-v", f"{self.binary}:/usr/local/bin/gateway:ro"]
        if server:
            argv += ["--ipc", "shareable"]
        if publish:
            argv += ["-p", f"127.0.0.1:{self.gw_port}:8080"]
        return argv

    def _finished(self, argv, name, timeout):
        """Runs a container to completion, diffs it, removes it."""
        baseline = self.baseline()
        try:
            r = subprocess.run(["docker", *argv], capture_output=True, text=True, timeout=timeout)
            result = (r.returncode, r.stdout, r.stderr)
        except subprocess.TimeoutExpired:
            result = (None, "", "")
        finally:
            self.run_state.written += container_diff(name, baseline)
            docker("rm", "-f", name, check=False)
        self.run_state.outputs.append(result[1] + result[2])
        return result

    def run(self, args, env, timeout=30):
        self.count += 1
        name = f"gwcert-{self.run_id}-cli{self.count}"
        return self._finished(self._base(env, name) + ["--entrypoint", self.entry, self.ref, *args], name, timeout)

    def run_beside(self, process, env, timeout=40):
        """A second gateway in the running container's network namespace, so it wants the same port."""
        self.count += 1
        name = f"gwcert-{self.run_id}-beside{self.count}"
        return self._finished(self._base(env, name, network="container:" + process.name) + ["--entrypoint", self.entry, self.ref], name, timeout)

    def exec(self, process, args, timeout=30):
        r = docker("exec", process.name, self.entry, *args, check=False, timeout=timeout)
        self.run_state.outputs.append(r.stdout + r.stderr)
        return r.returncode, r.stdout, r.stderr

    def baseline(self):
        """docker diff of a control container with the same flags, made once.

        The runtime adds files only to a container that starts (OrbStack injects
        its root CA). A plain userland control runs sleep; an image has no other
        program, so its control runs `gateway edition`, which every build has and
        which prints the compiled manifest without reading the environment or a
        file."""
        if getattr(self, "_baseline", None) is None:
            self.count += 1
            name = f"gwcert-{self.run_id}-control{self.count}"
            if self.image:
                control = docker(*(self._base({}, name) + ["--entrypoint", self.entry, self.ref, "edition"]), check=False, timeout=60)
                if control.returncode != 0:
                    raise Failed("the control container for the write baseline failed")
            else:
                docker(*(self._base({}, name) + ["-d", "--entrypoint", "/bin/sleep", LINUX_IMAGE, "60"]))
            try:
                diff = docker("diff", name)
                self._baseline = frozenset(line for line in diff.stdout.splitlines() if line.strip())
            finally:
                docker("rm", "-f", name, check=False)
        return self._baseline

    def start(self, env, name="gateway"):
        if not wait_port_free(self.gw_port):
            raise Failed("the gateway port was taken by another process before start")
        baseline = self.baseline()
        self.count += 1
        cname = f"gwcert-{self.run_id}-{name}{self.count}"
        process = ContainerProcess(cname, baseline, self.run_id)
        self.run_state.processes.append(process)
        docker(*(self._base(env, cname, publish=True, server=True) + ["-d", "--entrypoint", self.entry, self.ref]))
        return process

    def written_paths(self):
        return []  # each container's own changes are checked around its stop

    def cleanup(self):
        pass


# ---------------------------------------------------------------- Windows host


def windows_working_set_kib(pid):
    """The process's working set, the Windows counterpart of RSS."""
    import ctypes
    from ctypes import wintypes

    class Counters(ctypes.Structure):
        _fields_ = [("cb", wintypes.DWORD), ("PageFaultCount", wintypes.DWORD),
                    ("PeakWorkingSetSize", ctypes.c_size_t), ("WorkingSetSize", ctypes.c_size_t),
                    ("QuotaPeakPagedPoolUsage", ctypes.c_size_t), ("QuotaPagedPoolUsage", ctypes.c_size_t),
                    ("QuotaPeakNonPagedPoolUsage", ctypes.c_size_t), ("QuotaNonPagedPoolUsage", ctypes.c_size_t),
                    ("PagefileUsage", ctypes.c_size_t), ("PeakPagefileUsage", ctypes.c_size_t)]

    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    kernel32.OpenProcess.restype = wintypes.HANDLE
    kernel32.K32GetProcessMemoryInfo.argtypes = [wintypes.HANDLE, ctypes.POINTER(Counters), wintypes.DWORD]
    kernel32.K32GetProcessMemoryInfo.restype = wintypes.BOOL
    kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
    handle = kernel32.OpenProcess(0x1000 | 0x0010, False, pid)  # QUERY_LIMITED_INFORMATION | VM_READ
    if not handle:
        return None
    try:
        counters = Counters()
        counters.cb = ctypes.sizeof(counters)
        if not kernel32.K32GetProcessMemoryInfo(handle, ctypes.byref(counters), counters.cb):
            return None
        return counters.WorkingSetSize // 1024
    finally:
        kernel32.CloseHandle(handle)


def ensure_console():
    """CTRL_BREAK reaches only processes attached to the sender's console. A
    harness started by a service or a scheduled task may have none; then it
    allocates one, and every gateway it starts inherits it."""
    import ctypes
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    if kernel32.GetConsoleWindow():
        return "inherited"
    if kernel32.AllocConsole():
        return "allocated"
    raise Failed("no console for CTRL_BREAK: AllocConsole failed with error %d" % ctypes.get_last_error())


# Caches Windows itself fills on behalf of any process: the MUI cache records
# localized resource strings (for example time zone names from tzres.dll) the
# loader resolved. They are not the program's state, so they are not writes.
# Microsoft Edge Update, part of Windows Server with Desktop Experience, adds
# its own key to the profile of an account it finds logged on (seen on the
# Compute Engine image on 2026-11-28, under the run account the harness uses);
# the run never starts Edge, and no gateway setting lives under that name.
OS_OWNED_REGISTRY = ("Software\\Classes\\Local Settings\\MuiCache", "Software\\Microsoft\\EdgeUpdate")


def registry_snapshot(limit=200000):
    """Every key and value name under HKEY_CURRENT_USER\\Software: the
    per-user store a Windows program writes besides files. Content and times
    are left out; a new name is what counts as a write. OS-owned caches are
    skipped (OS_OWNED_REGISTRY)."""
    import winreg
    seen, stack = set(), ["Software"]
    while stack and len(seen) < limit:
        path = stack.pop()
        if path.startswith(OS_OWNED_REGISTRY):
            continue
        seen.add(path)
        try:
            key = winreg.OpenKey(winreg.HKEY_CURRENT_USER, path)
        except OSError:
            continue
        with key:
            subkeys, values, _ = winreg.QueryInfoKey(key)
            for i in range(subkeys):
                try:
                    stack.append(path + "\\" + winreg.EnumKey(key, i))
                except OSError:
                    break
            for i in range(values):
                try:
                    seen.add(path + "\\:" + winreg.EnumValue(key, i)[0])
                except OSError:
                    break
    return frozenset(seen)


def grant_everyone_write(path: Path):
    """Adds an Everyone write entry: the file becomes one other accounts may change."""
    r = subprocess.run(["icacls", str(path), "/grant", "*S-1-1-0:(W)"], capture_output=True, text=True)
    if r.returncode != 0:
        raise Failed("icacls could not open the file to other accounts")


# ---------------------------------------------------------------- PostgreSQL


class DockerPostgres:
    """The pinned PostgreSQL image in an owned container on an owned network."""

    uses_docker = True

    def __init__(self, run):
        self.run = run
        self.name = run.pg_name
        self.volumes = []

    def start(self, port):
        run = self.run
        docker("network", "create", "--label", f"{LABEL}={run.id}", run.net)
        envfile = run.work / "env" / "postgres.env"
        envfile.write_text(f"POSTGRES_DB=cert\nPOSTGRES_USER=cert\nPOSTGRES_PASSWORD={run.pg_password}\n")
        envfile.chmod(0o600)
        docker("run", "-d", "--name", self.name, "--label", f"{LABEL}={run.id}", "--network", run.net,
               "-p", f"127.0.0.1:{port}:5432", "--env-file", str(envfile), POSTGRES_IMAGE)
        mounts = docker("inspect", "-f", "{{range .Mounts}}{{.Name}} {{end}}", self.name).stdout.split()
        self.volumes = [m for m in mounts if m]
        self.wait()

    def wait(self):
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            if docker("exec", self.name, "pg_isready", "-U", "cert", "-d", "cert", "-h", "127.0.0.1", check=False).returncode == 0:
                return
            time.sleep(0.5)
        raise Failed("postgres did not become ready")

    def psql(self, sql, database="cert"):
        return docker("exec", self.name, "psql", "-U", "cert", "-d", database, "-tAc", sql, check=False).stdout.strip()

    def stop(self):
        docker("stop", "-t", "2", self.name)

    def resume(self):
        docker("start", self.name)
        self.wait()

    def describe(self):
        return {"kind": "docker", "image": POSTGRES_IMAGE}

    def cleanup(self):
        problems = []
        for volume in self.volumes:
            if docker("volume", "inspect", volume, check=False).returncode == 0:
                docker("volume", "rm", volume, check=False)
                if docker("volume", "inspect", volume, check=False).returncode == 0:
                    problems.append("volume " + volume[:12])
        return problems


class NativePostgres:
    """An owned PostgreSQL cluster from native binaries, for a host without
    Docker (Windows). initdb creates it inside the run's work directory with a
    generated password (scram-sha-256, loopback only, no Unix socket);
    pg_ctl starts, stops and finally removes it. The password goes through a
    file initdb reads and the PGPASSWORD environment, never an argument."""

    uses_docker = False

    def __init__(self, run, bindir: Path):
        self.run, self.bin = run, Path(bindir)
        self.data = run.work / "pgdata"
        self.log = run.work / "pglog" / "postgres.log"
        self.port = None

    def tool(self, name):
        return str(self.bin / (name + EXE))

    def env(self):
        env = {"PATH": str(self.bin) + os.pathsep + os.environ.get("PATH", ""), "PGPASSWORD": self.run.pg_password,
               "PGCONNECT_TIMEOUT": "5"}
        for name in ("SystemRoot", "SystemDrive", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE"):
            if name in os.environ:
                env[name] = os.environ[name]
        return env

    def _run(self, *argv, timeout=120):
        return subprocess.run([*argv], env=self.env(), cwd=self.run.work, capture_output=True, text=True, timeout=timeout)

    def version(self):
        r = self._run(self.tool("postgres"), "--version", timeout=30)
        return r.stdout.strip()

    def start(self, port):
        self.port = port
        self.log.parent.mkdir(exist_ok=True)
        pwfile = self.run.work / "env" / "pg-password"
        pwfile.write_text(self.run.pg_password + "\n")
        try:
            r = self._run(self.tool("initdb"), "-D", str(self.data), "-U", "cert", "--pwfile", str(pwfile),
                          "-A", "scram-sha-256", "-E", "UTF8", "--no-locale", timeout=300)
        finally:
            pwfile.unlink(missing_ok=True)
        if r.returncode != 0:
            raise Failed("initdb failed: " + (r.stderr or r.stdout)[-300:])
        with (self.data / "postgresql.conf").open("a") as conf:
            conf.write(f"\nport = {port}\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\n")
        self.resume()
        r = self._run(self.tool("psql"), "-X", "-h", "127.0.0.1", "-p", str(port), "-U", "cert", "-d", "postgres",
                      "-v", "ON_ERROR_STOP=1", "-c", "CREATE DATABASE cert", timeout=60)
        if r.returncode != 0:
            raise Failed("could not create the certification database: " + r.stderr[-200:])

    def wait(self):
        deadline, last = time.monotonic() + 60, None
        while time.monotonic() < deadline:
            last = self._run(self.tool("pg_isready"), "-h", "127.0.0.1", "-p", str(self.port), "-U", "cert", timeout=15)
            if last.returncode == 0:
                return
            time.sleep(0.5)
        raise Failed("postgres did not become ready: " + ((last.stdout + last.stderr) if last else "")[-200:])

    def psql(self, sql, database="cert"):
        return self._run(self.tool("psql"), "-X", "-h", "127.0.0.1", "-p", str(self.port), "-U", "cert", "-d", database,
                         "-tAc", sql, timeout=60).stdout.strip()

    def _ctl(self, *args, timeout=120):
        """pg_ctl with its output in a file, never a pipe: on Windows the
        postmaster it starts inherits the handles, so a captured pipe would
        never reach end of file and the call would block for its whole life."""
        out = self.log.parent / "pg_ctl.out"
        with out.open("ab") as sink:
            code = subprocess.run([self.tool("pg_ctl"), "-D", str(self.data), *args], env=self.env(), cwd=self.run.work,
                                  stdin=subprocess.DEVNULL, stdout=sink, stderr=subprocess.STDOUT, timeout=timeout).returncode
        return code, out.read_text(errors="replace")[-400:]

    def stop(self):
        code, text = self._ctl("-m", "fast", "-w", "-t", "30", "stop")
        if code != 0:
            raise Failed("pg_ctl stop failed: " + text[-200:])

    def resume(self):
        code, text = self._ctl("-l", str(self.log), "-w", "-t", "60", "start")
        if code != 0:
            log = self.log.read_text(errors="replace") if self.log.exists() else ""
            raise Failed("pg_ctl start failed: " + (text + log)[-400:])
        self.wait()

    def describe(self):
        return {"kind": "native", "version": self.version()}

    def cleanup(self):
        """Stops the cluster whatever its state and proves it gone: pg_ctl
        status exit 3 (not running), the port free and the data removed."""
        problems = []
        if self.data.exists():
            self._ctl("-m", "immediate", "-w", "-t", "30", "stop")
            status, _ = self._ctl("status", timeout=30)
            if status != 3:
                problems.append(f"postgres still running (pg_ctl status {status})")
            shutil.rmtree(self.data, ignore_errors=True)
            if self.data.exists():
                problems.append("postgres data directory left")
        if self.port and not wait_port_free(self.port):
            problems.append("postgres port still bound")
        return problems


# ---------------------------------------------------------------- the run


class Run:
    def __init__(self, args):
        self.args = args
        self.id = secrets.token_hex(4)
        self.report = {"schema_version": 2, "launcher": args.launcher, "platform": args.platform,
                       "started_at": datetime.now(timezone.utc).isoformat(), "checks": {}, "observations": {}}
        self.pg_password = secrets.token_hex(16)
        self.pg_name = f"gwcert-{self.id}-pg"
        self.net = f"gwcert-{self.id}"
        self.failures = []
        self.waived = []
        self.processes = []      # every gateway started, killed in the end whatever happens
        self.outputs = []        # every CLI output, scanned for secrets
        self.secrets = [self.pg_password]
        self.pg = None           # DockerPostgres or NativePostgres, set in main
        self.uses_docker = True  # anything of this run in Docker: PostgreSQL or containers
        self.written = []

    def check(self, name, ok, detail=""):
        self.report["checks"][name] = "passed" if ok else ("failed: " + detail if detail else "failed")
        if not ok:
            self.failures.append(name)
        print(("PASS " if ok else "FAIL ") + name + ("" if ok or not detail else " — " + self.scrub(detail)), flush=True)
        return ok

    def waive(self, name, detail):
        """A development run that skips a certification requirement; it can never read as passed."""
        self.report["checks"][name] = "waived: " + detail
        self.waived.append(name)
        print("WAIVED " + name + " — " + detail, flush=True)

    def observe(self, key, value):
        self.report["observations"][key] = value

    def scrub(self, text):
        for secret in self.secrets:
            text = text.replace(secret, "[redacted]")
        return text

    def before_stop(self, process):
        self.written += process.shm()

    def after_stop(self, process):
        """What a gateway wrote to its own filesystem, including while it drained."""
        self.written += process.written()

    def psql(self, sql, database="cert"):
        return self.pg.psql(sql, database)

    def cleanup(self):
        """Removes everything this run owns; returns what could not be proved gone."""
        problems = []
        for process in self.processes:
            try:
                process.kill()
            except Exception as error:  # keep cleaning; the failure is reported below
                problems.append(f"kill {type(error).__name__}")
            if process.alive():
                problems.append("gateway still running")
        if self.uses_docker:
            problems += self.docker_cleanup()
        # After the containers: a Docker volume can go only once its container has.
        if self.pg is not None:
            try:
                problems += self.pg.cleanup()
            except Exception as error:  # keep cleaning; the failure is reported below
                problems.append(f"postgres cleanup {type(error).__name__}")
        return problems

    def docker_cleanup(self):
        problems = []
        try:
            for listing, remove in ((["ps", "-aq"], ["rm", "-f", "-v"]), (["network", "ls", "-q"], ["network", "rm"])):
                r = docker(*listing, "--filter", f"label={LABEL}={self.id}", check=False)
                if r.returncode != 0:
                    problems.append("listing failed: " + " ".join(listing))
                elif r.stdout.split():
                    docker(*remove, *r.stdout.split(), check=False)
            for listing in (["ps", "-aq"], ["network", "ls", "-q"]):
                r = docker(*listing, "--filter", f"label={LABEL}={self.id}", check=False)
                if r.returncode != 0:
                    problems.append("not verified: " + " ".join(listing))
                problems += r.stdout.split()
        except (OSError, subprocess.SubprocessError) as error:
            problems.append("docker unavailable: " + type(error).__name__)
        return problems


def wait_ready(base, process, seconds=120):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if not process.alive():
            return False
        if safe_call(base, "GET", "/health/ready", timeout=2)[0] == 200:
            return process.alive()
        time.sleep(0.2)
    return False


def login(base, token):
    status, headers, body = safe_call(base, "POST", "/api/v1/admin/login", {"token": token})
    cookie = headers.get("Set-Cookie", "").split(";", 1)[0] if status == 200 else ""
    return status, cookie, (body or {}).get("csrf_token", "") if isinstance(body, dict) else ""


def certify(run: Run, launcher, mock, binary: Path):
    a = run.args
    pg_port, gw_port = free_port(), free_port()
    sem = launcher.semantics
    run.pg.start(pg_port)
    run.observe("postgres", run.pg.describe())
    launcher.prepare(run, pg_port, gw_port, run.net)
    base = f"http://127.0.0.1:{gw_port}"
    admin, viewer, client, session_key = (secrets.token_hex(32) for _ in range(4))
    wrong_password = secrets.token_hex(16)
    run.secrets += [admin, viewer, client, session_key, mock.key, wrong_password, launcher.dsn]
    bench_port = free_port()
    yaml = CONFIG.format(listen=launcher.listen, mock_host=launcher.mock_host, mock_port=mock.server_port, bench_port=bench_port)
    (run.config_dir / "gateway.yaml").write_text(yaml)
    (run.config_dir / "gateway.yaml").chmod(0o644)
    (run.config_dir / "unknown-field.yaml").write_text(yaml + "not_a_field: true\n")
    (run.config_dir / "unknown-field.yaml").chmod(0o644)
    # The upgrade source predates the change that renamed storage.postgres to
    # storage.database with no alias: it gets the same configuration in its
    # own schema, and refuses the current one as an unknown field.
    previous_yaml = yaml.replace(PREVIOUS_STORAGE[0], PREVIOUS_STORAGE[1], 1)
    if previous_yaml == yaml:
        raise SystemExit("the harness configuration no longer has the storage block the upgrade source needs rewritten")
    (run.config_dir / "previous.yaml").write_text(previous_yaml)
    (run.config_dir / "previous.yaml").chmod(0o644)
    secrets_env = {"GATEWAY_CONFIG": launcher.config_path, "GATEWAY_DATABASE_URL": launcher.dsn,
                   "CERT_ADMIN_HASH": hashlib.sha256(admin.encode()).hexdigest(),
                   "CERT_VIEWER_HASH": hashlib.sha256(viewer.encode()).hexdigest(),
                   "CERT_SESSION_KEY": session_key,
                   "CERT_CLIENT_HASH": hashlib.sha256(client.encode()).hexdigest(),
                   "CERT_MOCK_KEY": mock.key}
    env = launcher.env(secrets_env)
    config_beside = lambda name: launcher.config_path.replace("gateway.yaml", name)

    # -- artifact
    if getattr(launcher, "image", None):
        binary = image_contract(run, launcher, a.platform)
    run.observe("binary_sha256", sha256_file(binary))
    run.observe("binary_bytes", binary.stat().st_size)
    kind = describe_executable(binary)
    run.observe("binary_file_type", kind)
    run.check("artifact_type_matches_platform", any(m in kind for m in a.expect_file_type.split("|")), kind)

    # -- CLI contract
    code, out, err = launcher.run(["version"], launcher.env({}))
    try:
        info = json.loads(out)
    except ValueError:
        info = {}
    run.observe("version", info)
    run.check("version_command_reports_build", code == 0 and info.get("platform") == a.platform and bool(info.get("version")), f"exit={code}")
    clean = info.get("modified") is False and info.get("revision") == a.expect_revision
    if not clean and a.allow_dirty_build:
        run.waive("build_from_the_expected_clean_commit", f"revision={info.get('revision')} modified={info.get('modified')}")
    else:
        run.check("build_from_the_expected_clean_commit", clean,
                  f"revision={info.get('revision')} modified={info.get('modified')} expected={a.expect_revision}")
    # With a complete, valid environment, so that ignoring the argument would start the server.
    code, out, err = launcher.run(["--definitely-not-a-command"], env, timeout=15)
    run.check("unknown_argument_is_refused", code == 2 and "\nusage: gateway " in err and not out, f"exit={code}")
    code, out, err = launcher.run(["edition"], launcher.env({}))
    try:
        parsed = isinstance(json.loads(out), dict)
    except ValueError:
        parsed = False
    run.check("edition_prints_manifest_without_environment", code == 0 and parsed, f"exit={code}")
    code, out, err = launcher.run(["keygen"], launcher.env({}))
    token = next((l.split()[-1] for l in out.splitlines() if l.startswith("token:")), "")
    digest = next((l.split()[-1] for l in out.splitlines() if l.startswith("sha256:")), "")
    run.check("keygen_token_matches_digest", code == 0 and token.startswith("gw_") and hashlib.sha256(token.encode()).hexdigest() == digest)
    code, out, err = launcher.run(["validate"], env)
    run.check("validate_accepts_operator_configuration", code == 0 and out.strip() == "configuration valid", (err or out)[-200:])
    code, out, err = launcher.run(["validate"], launcher.env(secrets_env, {"GATEWAY_CONFIG": config_beside("unknown-field.yaml")}))
    run.check("validate_rejects_unknown_field", code == 1 and "invalid fields or values" in err, f"exit={code} {err[-160:]}")
    code, out, err = launcher.run(["validate"], launcher.env(secrets_env, {"GATEWAY_CONFIG": config_beside("missing.yaml")}))
    run.check("validate_never_falls_back_from_missing_file", code == 1 and sem.not_found in err, f"exit={code} {err[-160:]}")
    code, out, err = launcher.run([], launcher.env(secrets_env, {"GATEWAY_DATABASE_URL": None}), timeout=30)
    run.check("missing_database_variable_is_named", code == 1 and "GATEWAY_DATABASE_URL" in (out + err), f"exit={code}")
    started = time.monotonic()
    code, out, err = launcher.run([], launcher.env(secrets_env, {"GATEWAY_DATABASE_URL": launcher.dsn.replace(run.pg_password, wrong_password)}), timeout=60)
    text = out + err
    run.observe("wrong_password_seconds", round(time.monotonic() - started, 2))
    run.check("wrong_database_password_fails_fast", code == 1 and time.monotonic() - started < 45 and ("28P01" in text or "password authentication failed" in text),
              f"exit={code} {text[-200:]}")
    code, out, err = launcher.run(["healthcheck"], launcher.env({"GATEWAY_HEALTHCHECK_URL": "http://127.0.0.1:1/health/ready"}))
    run.check("healthcheck_reports_refused_target", code == 1 and "healthcheck_failed" in (out + err) and "refused" in (out + err), f"exit={code}")

    # -- first boot on an empty database
    started = time.monotonic()
    gateway = launcher.start(env)
    ready = wait_ready(base, gateway)
    run.observe("first_boot_seconds", round(time.monotonic() - started, 2))
    if not run.check("first_boot_ready_on_empty_database", ready, gateway.logs()[-400:]):
        return
    schema = run.psql(LATEST_MIGRATION)
    tables = run.psql(GATEWAY_TABLES)
    run.observe("schema_after_first_boot", {"latest_migration/count": schema, "gateway_tables": tables})
    run.check("migrations_created_schema", tables.isdigit() and int(tables) > 20 and "/" in schema, f"{schema} {tables}")
    run.check("liveness", safe_call(base, "GET", "/health/live")[0] == 200)
    code, _, _ = launcher.exec(gateway, ["healthcheck"]) if isinstance(launcher, ContainerLauncher) else launcher.run(["healthcheck"], env)
    run.check("healthcheck_subcommand_succeeds_against_server", code == 0, f"exit={code}")
    status, headers, page = safe_call(base, "GET", "/ui", raw=True)
    run.check("embedded_console_served", status == 200 and isinstance(page, bytes) and b"<html" in page.lower()[:2000] and "Content-Security-Policy" in headers)
    status, _, spec = safe_call(base, "GET", "/openapi.yaml", raw=True)
    run.check("embedded_openapi_served", status == 200 and isinstance(spec, bytes) and b"\nopenapi: 3." in b"\n" + spec[:400])
    run.check("documentation_site_not_embedded", safe_call(base, "GET", "/docs/")[0] == 404)
    run.check("inference_requires_key", safe_call(base, "GET", "/v1/models")[0] == 401)
    status, _, body = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-chat", "messages": [{"role": "user", "content": "hi"}]}, bearer=client)
    run.check("chat_through_gateway", status == 200 and isinstance(body, dict) and body.get("usage", {}).get("total_tokens") == 5, str(status))
    status, _, stream = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-chat", "stream": True, "messages": [{"role": "user", "content": "hi"}]}, bearer=client, raw=True)
    run.check("streaming_chat_through_gateway", status == 200 and isinstance(stream, bytes) and b"synthetic " in stream and b"[DONE]" in stream, str(status))
    status, cookie, csrf = login(base, admin)
    run.check("console_login", status == 200 and bool(cookie) and bool(csrf))
    status, _, team = safe_call(base, "POST", "/api/v1/admin/teams", {"name": "Certification " + run.id}, cookie=cookie, csrf=csrf)
    team_id = team.get("id", "") if isinstance(team, dict) else ""
    run.check("state_written_to_postgresql", status == 201 and team_id.startswith("team_"), str(status))

    # -- concurrency
    def one(i):
        stream = i % 10 == 0
        t0 = time.monotonic()
        status, _, payload = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-chat", "stream": stream, "messages": [{"role": "user", "content": str(i)}]}, bearer=client, raw=True, timeout=60)
        ok = status == 200 and isinstance(payload, bytes) and (b"[DONE]" in payload if stream else b"total_tokens" in payload)
        return ok, time.monotonic() - t0

    rss_before = gateway.rss_kib()
    with concurrent.futures.ThreadPoolExecutor(max_workers=a.concurrency) as pool:
        t0 = time.monotonic()
        results = list(pool.map(one, range(a.requests)))
        elapsed = time.monotonic() - t0
    latencies = sorted(r[1] for r in results)
    errors = sum(1 for r in results if not r[0])
    run.observe("load", {"requests": a.requests, "concurrency": a.concurrency, "errors": errors,
                         "seconds": round(elapsed, 2), "rps": round(a.requests / elapsed, 1),
                         "p50_ms": round(latencies[len(latencies) // 2] * 1000, 1),
                         "p99_ms": round(latencies[int(len(latencies) * 0.99) - 1] * 1000, 1),
                         "rss_kib_before": rss_before, "rss_kib_after": gateway.rss_kib()})
    run.check("concurrent_load_without_errors", errors == 0 and len(results) == a.requests, f"{errors} errors")
    run.check("process_survives_load", gateway.alive())

    # -- stress with the repository's Go load generator and mock provider
    if a.gwbench:
        bench_mock = subprocess.Popen([str(a.gwbench), "-mock", f"127.0.0.1:{bench_port}", "-mock-tokens", "16"],
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            time.sleep(1)
            stress = []
            profiles = [("cert-bench-instant", False, a.stress_requests, a.stress_concurrency),
                        ("cert-bench-instant", True, a.stress_requests, a.stress_concurrency),
                        ("cert-bench-held", True, a.stress_requests // 4, 512)]
            for model, streaming, requests, concurrency in profiles:
                spec = {"targets": [{"name": "gateway", "base_url": base + "/v1", "model": model, "key_env": "CERT_BENCH_KEY"}],
                        "options": {"requests": requests, "concurrency": concurrency, "rounds": 1, "warmup": 16,
                                    "stream": streaming, "max_tokens": 16, "prompt": "certification"}}
                spec_path = run.work / "bench.json"
                spec_path.write_text(json.dumps(spec))
                r = subprocess.run([str(a.gwbench), "-config", str(spec_path)], capture_output=True, text=True, timeout=900,
                                   env=bench_env(run, client))
                try:
                    report = json.loads(r.stdout)
                    report = report[0] if isinstance(report, list) else report
                    target = next(t for t in report["results"] if t["target"] == "gateway")
                except (ValueError, StopIteration, KeyError, TypeError):
                    target = {"errors": -1, "raw": (r.stdout + r.stderr)[-300:]}
                stress.append({"model": model, "stream": streaming, "requests": requests, "concurrency": concurrency,
                               "completed": target.get("requests"), "errors": target.get("errors"), "error_kinds": target.get("error_kinds"),
                               "rps": target.get("requests_per_second"), "latency_ms": target.get("latency_ms"),
                               "rss_kib_after": gateway.rss_kib(), "raw": target.get("raw")})
            run.observe("stress", stress)
            run.check("stress_without_errors", all(x["errors"] == 0 and x["completed"] == x["requests"] for x in stress),
                      json.dumps([[x["model"], x["stream"], x["completed"], x["errors"], x["error_kinds"], x["raw"]] for x in stress])[:400])
            run.check("process_survives_stress", gateway.alive())
        finally:
            bench_mock.terminate()
            try:
                bench_mock.wait(timeout=10)
            except subprocess.TimeoutExpired:
                bench_mock.kill()
                bench_mock.wait(timeout=10)

    # -- database outage and recovery without a gateway restart
    outage_team = "During outage " + run.id
    run.pg.stop()
    time.sleep(1)
    status = safe_call(base, "POST", "/api/v1/admin/teams", {"name": outage_team}, cookie=cookie, csrf=csrf, timeout=20)[0]
    run.check("database_outage_fails_closed", status >= 500, str(status))
    run.check("process_survives_database_outage", gateway.alive())
    run.pg.resume()
    status, deadline = 0, time.monotonic() + 30
    while time.monotonic() < deadline and status != 201:
        status, _, after = safe_call(base, "POST", "/api/v1/admin/teams", {"name": "After outage " + run.id}, cookie=cookie, csrf=csrf, timeout=5)
        time.sleep(0.5)
    run.check("recovers_after_database_returns", status == 201, str(status))

    # -- SIGTERM (Windows: CTRL_BREAK) drains an in-flight request
    slow = {}
    calls_before = mock.calls
    def slow_call():
        slow["status"] = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-slow", "messages": [{"role": "user", "content": "slow"}]}, bearer=client, timeout=30)[0]
    thread = threading.Thread(target=slow_call)
    thread.start()
    deadline = time.monotonic() + 10
    while mock.calls == calls_before and time.monotonic() < deadline:
        time.sleep(0.05)
    run.check(f"slow_request_reached_provider_before_{sem.drain_name}", mock.calls > calls_before)
    run.before_stop(gateway)
    t0 = time.monotonic()
    gateway.signal(sem.drain)
    time.sleep(0.5)
    draining = safe_call(base, "GET", "/health/ready", timeout=2)[0]
    code = gateway.wait(40)
    thread.join(timeout=30)
    run.observe(f"{sem.drain_name}_exit_seconds", round(time.monotonic() - t0, 2))
    run.check("readiness_turns_503_while_draining", draining == 503, str(draining))
    run.check(f"in_flight_request_completes_on_{sem.drain_name}", slow.get("status") == 200, str(slow.get("status")))
    run.check(f"{sem.drain_name}_exits_zero", code == 0, f"exit={code}")
    run.after_stop(gateway)
    gateway.kill()

    # -- restart keeps state and applies no new migration
    gateway = launcher.start(env)
    if run.check("restart_ready_on_existing_database", wait_ready(base, gateway), gateway.logs()[-400:]):
        status, cookie, csrf = login(base, admin)
        status, items = teams(base, cookie)
        names = {i.get("name") for i in items}
        run.check("state_survives_restart", status == 200 and any(i.get("id") == team_id for i in items), str(status))
        run.check("write_refused_during_outage_never_lands", status == 200 and outage_team not in names)
        again = (run.psql(LATEST_MIGRATION), run.psql(GATEWAY_TABLES))
        run.check("restart_is_idempotent_on_schema", again == (schema, tables), f"{(schema, tables)}->{again}")
        # A second instance on the same port is refused instead of hiding the conflict.
        started = time.monotonic()
        code, out, err = launcher.run_beside(gateway, env)
        run.check("occupied_port_fails", code == 1 and time.monotonic() - started < 35 and sem.in_use in (out + err),
                  f"exit={code} {(out + err)[-200:]}")
        run.check("first_instance_survives_the_conflict", gateway.alive() and safe_call(base, "GET", "/health/ready")[0] == 200)
        run.before_stop(gateway)
        gateway.signal(sem.stop)
        code = gateway.wait(40)
        run.check(f"{sem.stop_name}_exits_zero", code == 0, f"exit={code}")
        run.after_stop(gateway)
    gateway.kill()

    # -- upgrade: an earlier build of the same platform owns a database, then this build takes it over
    if a.upgrade_from:
        run.psql("CREATE DATABASE cert_upgrade")
        if getattr(launcher, "image", None):
            old = launcher.with_artifact(a.upgrade_from)  # an image reference
        else:
            old_path = run.work / "install" / ("gateway-previous" + EXE)
            shutil.copy2(a.upgrade_from, old_path)
            old_path.chmod(0o755)
            old = launcher.with_artifact(old_path)
        upgrade_env = launcher.env(secrets_env, {"GATEWAY_DATABASE_URL": launcher.dsn.replace("/cert?", "/cert_upgrade?")})
        previous = old.start({**upgrade_env, "GATEWAY_CONFIG": config_beside("previous.yaml")}, "previous")
        if run.check("previous_build_ready", wait_ready(base, previous), previous.logs()[-400:]):
            status, cookie, csrf = login(base, admin)
            status, _, team = safe_call(base, "POST", "/api/v1/admin/teams", {"name": "Before upgrade " + run.id}, cookie=cookie, csrf=csrf)
            old_team = team.get("id", "") if isinstance(team, dict) else ""
            run.check("previous_build_writes_state", status == 201 and old_team.startswith("team_"), str(status))
            run.before_stop(previous)
            previous.signal(sem.drain)
            run.check("previous_build_stops_cleanly", previous.wait(40) == 0)
            run.after_stop(previous)
            previous.kill()
            before = run.psql(LATEST_MIGRATION, "cert_upgrade")
            upgraded = launcher.start(upgrade_env, "upgraded")
            if run.check("upgraded_build_ready_on_previous_database", wait_ready(base, upgraded), upgraded.logs()[-400:]):
                status, cookie, csrf = login(base, admin)
                status, items = teams(base, cookie)
                run.check("state_survives_upgrade", status == 200 and any(i.get("id") == old_team for i in items))
                after = run.psql(LATEST_MIGRATION, "cert_upgrade")
                run.observe("upgrade_schema", {"previous_build": before, "after_upgrade": after, "fresh_install": schema})
                version = lambda v: int(v.split("/")[0]) if v.split("/")[0].isdigit() else -1
                run.check("upgrade_applies_new_migrations", 0 < version(before) < version(after) and after == schema, f"{before}->{after} (fresh {schema})")
                run.before_stop(upgraded)
                upgraded.signal(sem.drain)
                run.check("upgraded_build_stops_cleanly", upgraded.wait(40) == 0)
                run.after_stop(upgraded)
            upgraded.kill()
        previous.kill()

    if getattr(launcher, "image", None):
        image_boots(run, launcher, base, admin, client, mock, secrets_env)
    if isinstance(launcher, HostLauncher):
        host_mounted_files(run, launcher, base, admin, client, mock, secrets_env)

    written = run.written + launcher.written_paths()
    run.check("no_files_written_outside_postgresql", not written, ", ".join(written[:5]))


def image_contract(run, launcher, platform):
    """The image as built: metadata, contents and the absence of a shell.

    The reference is resolved to its ID once, so every later container runs the
    exact image these checks describe even if the tag is rebuilt meanwhile."""
    # With the containerd image store, the top-level ID names the image (an index
    # for a multi-platform build) and `--platform` selects the manifest; the
    # manifest's own digest is not a runnable reference.
    top = docker("image", "inspect", "--format", "{{.Id}}", launcher.image, check=False).stdout.strip()
    raw = docker("image", "inspect", "--platform", platform, top, check=False) if top else None
    rows = json.loads(raw.stdout) if raw is not None and raw.returncode == 0 else []
    if not top.startswith("sha256:") or len(rows) != 1:
        raise Failed("the image is not present locally for " + platform)
    info = rows[0]
    descriptor = docker("image", "inspect", "--platform", platform, "--format", "{{json .Descriptor}}", top, check=False).stdout.strip()
    launcher.image = launcher.ref = top
    config = info.get("Config") or {}
    shown = ("GATEWAY_CONFIG", "SSL_CERT_FILE")  # values of other variables are never recorded
    run.observe("image", {"reference": run.args.image, "id": top, "platform_id": info["Id"], "platform_descriptor": json.loads(descriptor) if descriptor.startswith("{") else None,
                          "repo_digests": info.get("RepoDigests"), "pushed": False, "os": info.get("Os"),
                          "architecture": info.get("Architecture"), "size_bytes": info.get("Size"),
                          "user": config.get("User"), "entrypoint": config.get("Entrypoint"), "cmd": config.get("Cmd"),
                          "env": [e if e.split("=", 1)[0] in shown else e.split("=", 1)[0] + "=<not recorded>" for e in config.get("Env") or [] if not e.startswith("PATH=")],
                          "exposed_ports": sorted((config.get("ExposedPorts") or {}).keys()),
                          "volumes": config.get("Volumes"), "workdir": config.get("WorkingDir"),
                          "healthcheck": config.get("Healthcheck"), "layers": len((info.get("RootFS") or {}).get("Layers") or [])})
    run.check("image_platform_matches", f"{info.get('Os')}/{info.get('Architecture')}" == platform, f"{info.get('Os')}/{info.get('Architecture')}")
    run.check("image_runs_as_non_root_65532", config.get("User") == "65532:65532", str(config.get("User")))
    run.check("image_entrypoint_is_the_gateway", config.get("Entrypoint") == ["/gateway"] and not config.get("Cmd"), f"{config.get('Entrypoint')} {config.get('Cmd')}")
    run.check("image_selects_its_shipped_profile", "GATEWAY_CONFIG=/etc/gateway/config.yaml" in (config.get("Env") or []))
    run.check("image_declares_no_volume", not config.get("Volumes"), str(config.get("Volumes")))
    run.check("image_exposes_8080_only", sorted((config.get("ExposedPorts") or {}).keys()) == ["8080/tcp"])
    # Contents, from the exported filesystem of a container that never starts.
    name = f"gwcert-{run.id}-export"
    archive = run.work / "image.tar"
    docker("create", "--name", name, "--label", f"{LABEL}={run.id}", "--platform", platform, launcher.image)
    try:
        exported = docker("export", "--output", str(archive), name, check=False, timeout=300)
        binary = run.work / "install" / "gateway"
        copied = docker("cp", name + ":/gateway", str(binary), check=False)
    finally:
        docker("rm", "-f", name, check=False)
    entries, programs, scripts = [], [], {}
    if exported.returncode == 0:
        with tarfile.open(archive) as tar:
            for member in tar:
                entries.append(member.name.rstrip("/"))
                if member.isfile():
                    head = tar.extractfile(member).read(256)
                    if head[:4] == b"\x7fELF":
                        programs.append(member.name)
                    elif head[:2] == b"#!":
                        line = head[2:].split(b"\n", 1)[0].decode(errors="replace").strip()
                        scripts[member.name] = line.split()[0].lstrip("/") if line else ""
    archive.unlink(missing_ok=True)
    # A script runs only through its interpreter; one whose interpreter the image
    # lacks is inert (the distroless base carries such Debian leftovers).
    present = set(entries)
    programs += [name for name, interpreter in scripts.items() if interpreter in present]
    inert = sorted(name for name, interpreter in scripts.items() if interpreter not in present)
    run.observe("image_contents", {"entries": len(entries), "top_level": sorted({f.split("/")[0] for f in entries if f}),
                                   "gateway_files": sorted(f for f in entries if f.startswith("etc/gateway")),
                                   "programs": programs, "inert_scripts": inert})
    if run.check("image_contents_listed", exported.returncode == 0 and len(entries) > 10, f"{len(entries)} entries"):
        run.check("image_holds_the_gateway_and_its_profile", {"gateway", "etc/gateway/config.yaml", "etc/gateway/edition-defaults.json"} <= set(entries))
        run.check("image_has_no_program_but_the_gateway", programs == ["gateway"], ", ".join(programs[:8]))
        run.check("image_has_no_documentation_site", not any("docs-site" in f or f.startswith("docs/") or f.endswith("llms-full.txt") for f in entries))
    started = docker("run", "--rm", "--label", f"{LABEL}={run.id}", "--platform", platform, "--entrypoint", "/bin/sh", launcher.image, "-c", "true", check=False)
    run.check("image_cannot_start_a_shell", started.returncode == 127 and "/bin/sh: no such file or directory" in started.stderr, f"exit={started.returncode}")
    if copied.returncode != 0:
        raise Failed("could not copy /gateway out of the image")
    binary.chmod(0o755)
    return binary


def image_boots(run, launcher, base, admin, client, mock, secrets_env):
    """Image-only boots: the shipped profile under `docker stop`, and secrets from files."""
    # 1. The image's own profile, with only the documented operator variables.
    run.psql("CREATE DATABASE cert_default")
    admin_hash = hashlib.sha256(admin.encode()).hexdigest()
    shipped = {"GATEWAY_DATABASE_URL": launcher.dsn.replace("/cert?", "/cert_default?"),
               "GATEWAY_UI_ADMIN_SHA256": admin_hash,
               "GATEWAY_UI_VIEWER_SHA256": hashlib.sha256(secrets.token_bytes(32)).hexdigest(),
               "GATEWAY_UI_SESSION_KEY": secrets.token_hex(32),
               "GATEWAY_PROVIDER_ENCRYPTION_KEY": secrets.token_hex(32),
               "GATEWAY_CLIENT_KEY_SHA256": hashlib.sha256(client.encode()).hexdigest(),
               "OPENAI_API_KEY": "synthetic-never-called"}
    run.secrets += [shipped["GATEWAY_UI_SESSION_KEY"], shipped["GATEWAY_PROVIDER_ENCRYPTION_KEY"], shipped["GATEWAY_DATABASE_URL"]]
    code, out, err = launcher.run(["validate"], shipped)
    run.check("shipped_profile_validates_with_operator_variables", code == 0 and out.strip() == "configuration valid", (err or out)[-200:])
    gateway = launcher.start(shipped, "shipped")
    if run.check("shipped_profile_ready", wait_ready(base, gateway), gateway.logs()[-400:]):
        status, cookie, csrf = login(base, admin)
        run.check("shipped_profile_console_login", status == 200 and bool(csrf))
        code, _, _ = launcher.exec(gateway, ["healthcheck"])
        run.check("shipped_profile_healthcheck_in_image", code == 0, f"exit={code}")
        run.before_stop(gateway)
        t0 = time.monotonic()
        stopped = docker("stop", "-t", "30", gateway.name, check=False, timeout=60)
        exit_code = gateway.wait(10)
        run.observe("docker_stop_seconds", round(time.monotonic() - t0, 2))
        run.check("idle_docker_stop_exits_zero", stopped.returncode == 0 and exit_code == 0 and time.monotonic() - t0 < 30, f"exit={exit_code}")
        run.after_stop(gateway)
    gateway.kill()

    # 2. Credentials from files (secret_files), the Docker and Kubernetes secret pattern.
    secret_dir = run.config_dir / "secrets"
    secret_dir.mkdir()
    secret_dir.chmod(0o755)
    from_file = {"GATEWAY_DATABASE_URL": launcher.dsn, "CERT_ADMIN_HASH": admin_hash,
                 "CERT_SESSION_KEY": secrets_env["CERT_SESSION_KEY"], "CERT_MOCK_KEY": mock.key}
    for name, value in from_file.items():
        path = secret_dir / name.lower()
        path.write_text(value + "\n")
        path.chmod(0o644)
    yaml = (run.config_dir / "gateway.yaml").read_text().replace("features:\n", "features:\n  secret_files: true\n", 1)
    (run.config_dir / "secret-files.yaml").write_text(yaml)
    (run.config_dir / "secret-files.yaml").chmod(0o644)
    env = {k: v for k, v in secrets_env.items() if k not in from_file}
    env["GATEWAY_CONFIG"] = launcher.config_path.replace("gateway.yaml", "secret-files.yaml")
    env.update({k + "_FILE": "/etc/certify/secrets/" + k.lower() for k in from_file})
    calls = mock.calls
    gateway = launcher.start(env, "files")
    if run.check("secret_files_boot_ready", wait_ready(base, gateway), gateway.logs()[-400:]):
        status, cookie, csrf = login(base, admin)
        run.check("secret_file_admin_hash_used", status == 200 and bool(csrf))
        status, _, body = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-chat", "messages": [{"role": "user", "content": "files"}]}, bearer=client)
        run.check("secret_file_provider_key_used", status == 200 and mock.calls > calls, str(status))
        run.before_stop(gateway)
        gateway.signal(signal.SIGTERM)
        run.check("secret_files_boot_stops_cleanly", gateway.wait(40) == 0)
        run.after_stop(gateway)
    gateway.kill()


def host_mounted_files(run, launcher, base, admin, client, mock, secrets_env):
    """Credentials from <NAME>_FILE files and a CA from network.ca_file_env,
    both through the mounted-file reader, on the host itself. On Windows that
    reader also enforces the access-control contract, so a file another
    account may change must be refused there by validate: the CA with its
    reason and SID, a secret file as a missing credential."""
    sem = launcher.semantics
    mounted = run.config_dir / "mounted"
    mounted.mkdir()
    ca = mounted / "trust.pem"
    ca.write_text(TRUST_FIXTURE_PEM)
    from_file = {"GATEWAY_DATABASE_URL": launcher.dsn, "CERT_ADMIN_HASH": hashlib.sha256(admin.encode()).hexdigest(),
                 "CERT_SESSION_KEY": secrets_env["CERT_SESSION_KEY"], "CERT_MOCK_KEY": mock.key}
    for name, value in from_file.items():
        (mounted / name.lower()).write_text(value + "\n")
    yaml = (run.config_dir / "gateway.yaml").read_text().replace("features:\n", "features:\n  secret_files: true\n", 1)
    yaml += "network:\n  ca_file_env: CERT_TRUST_FILE\n"
    (run.config_dir / "mounted-files.yaml").write_text(yaml)
    env = launcher.env({k: v for k, v in secrets_env.items() if k not in from_file},
                       {"GATEWAY_CONFIG": str(run.config_dir / "mounted-files.yaml"), "CERT_TRUST_FILE": str(ca),
                        **{k + "_FILE": str(mounted / k.lower()) for k in from_file}})
    code, out, err = launcher.run(["validate"], env)
    run.check("mounted_files_validate", code == 0 and out.strip() == "configuration valid", (err or out)[-300:])
    calls = mock.calls
    gateway = launcher.start(env, "mounted")
    if run.check("mounted_files_boot_ready", wait_ready(base, gateway), gateway.logs()[-400:]):
        status, cookie, csrf = login(base, admin)
        run.check("mounted_file_admin_hash_used", status == 200 and bool(csrf))
        status, _, body = safe_call(base, "POST", "/v1/chat/completions", {"model": "cert-chat", "messages": [{"role": "user", "content": "files"}]}, bearer=client)
        run.check("mounted_file_provider_key_used", status == 200 and mock.calls > calls, str(status))
        run.before_stop(gateway)
        gateway.signal(sem.drain)
        run.check("mounted_files_boot_stops_cleanly", gateway.wait(40) == 0)
        run.after_stop(gateway)
    gateway.kill()
    if not WINDOWS:
        return
    grant_everyone_write(ca)
    code, out, err = launcher.run(["validate"], env)
    text = out + err
    run.check("untrusted_writable_certificate_refused",
              code == 1 and "not protected from untrusted accounts" in text and "S-1-1-0" in text and str(ca) not in text,
              f"exit={code} {text[-300:]}")
    fresh = mounted / "trust-trusted.pem"  # a protected CA, so only the secret file is at fault
    fresh.write_text(TRUST_FIXTURE_PEM)
    database_file = mounted / "gateway_database_url"
    grant_everyone_write(database_file)
    code, out, err = launcher.run(["validate"], launcher.env({**env, "CERT_TRUST_FILE": str(fresh)}))
    text = out + err
    # A refused <NAME>_FILE reads as a missing credential (Secret fails closed
    # with ""), so the proof is the missing-database error, not the SID.
    run.check("untrusted_writable_secret_file_refused", code == 1 and "GATEWAY_DATABASE_URL" in text and launcher.dsn not in text,
              f"exit={code} {text[-300:]}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, help="the executable to certify (host, rosetta, container)")
    parser.add_argument("--image", help="the image to certify (image launcher), by tag or ID")
    parser.add_argument("--launcher", choices=["host", "rosetta", "container", "image"], required=True)
    parser.add_argument("--platform", required=True, help="expected os/arch, e.g. linux/arm64")
    parser.add_argument("--expect-file-type", required=True, help="substring(s) of `file -b`, separated by |")
    parser.add_argument("--upgrade-from", help="an earlier build of the same platform: an executable, or an image for the image launcher")
    parser.add_argument("--gwbench", type=Path, help="a built cmd/gwbench, to add the stress phase")
    parser.add_argument("--stress-requests", type=int, default=20000)
    parser.add_argument("--stress-concurrency", type=int, default=256)
    parser.add_argument("--requests", type=int, default=2000)
    parser.add_argument("--concurrency", type=int, default=64)
    parser.add_argument("--allow-dirty-build", action="store_true", help="development runs only: waive the clean-commit requirement; the result is development-only and the exit code 3")
    parser.add_argument("--expect-revision", help="the commit the executable must report; default: HEAD of this checkout")
    parser.add_argument("--output", type=Path, required=True, help="sanitized JSON report")
    parser.add_argument("--postgres", choices=["docker", "native"], help="where the owned PostgreSQL runs: the pinned image (default), "
                        "or a cluster from native binaries (default on Windows, which has no Linux containers)")
    parser.add_argument("--postgres-bin", type=Path, help="native: the directory holding initdb, pg_ctl, pg_isready, psql and postgres")
    args = parser.parse_args()
    if (args.launcher == "image") != bool(args.image) or (args.launcher != "image" and not args.binary):
        parser.error("--image goes with --launcher image; every other launcher needs --binary")
    args.postgres = args.postgres or ("native" if WINDOWS else "docker")
    if args.postgres == "native" and (args.launcher not in ("host", "rosetta") or not args.postgres_bin):
        parser.error("--postgres native needs a host launcher and --postgres-bin")
    if WINDOWS and (args.launcher != "host" or args.postgres != "native"):
        parser.error("on Windows only --launcher host with --postgres native runs")
    if WINDOWS and not sys.flags.utf8_mode:
        parser.error("run with python -X utf8: the gateway's output is UTF-8, the Windows default code page is not")
    if not args.expect_revision:
        args.expect_revision = subprocess.run(["git", "-C", str(Path(__file__).resolve().parent), "rev-parse", "HEAD"],
                                              capture_output=True, text=True).stdout.strip()
    run = Run(args)
    if WINDOWS:
        run.observe("console", ensure_console())
    work = Path(tempfile.mkdtemp(prefix="gwcert-"))
    mock = None
    try:
        for name in ("cwd", "home", "tmp", "logs", "env", "install", "config", "bench-home"):
            (work / name).mkdir()
        (work / "env").chmod(0o700)
        run.work = work
        run.config_dir = work / "config"
        run.config_dir.chmod(0o755)
        installed = work / "install" / ("gateway" + EXE)
        if args.postgres == "native":
            run.pg = NativePostgres(run, args.postgres_bin)
            run.uses_docker = False  # a host launcher with native PostgreSQL touches no Docker
        else:
            run.pg = DockerPostgres(run)
        if args.binary:
            shutil.copy2(args.binary, installed)
            installed.chmod(0o755)
        if args.launcher == "image":
            launcher = ContainerLauncher(installed, args.platform, work, run.id, image=args.image)
        elif args.launcher == "host":
            launcher = HostLauncher(installed, [], work)
        elif args.launcher == "rosetta":
            launcher = HostLauncher(installed, ["arch", "-x86_64"], work)
        else:
            launcher = ContainerLauncher(installed, args.platform, work, run.id)
        mock = Mock(secrets.token_hex(24))
        threading.Thread(target=mock.serve_forever, daemon=True).start()
        try:
            certify(run, launcher, mock, installed)
        except Exception as error:  # any harness failure is a failed run, never a silent stop
            run.check("harness", False, f"{type(error).__name__}: {error}")
        try:
            logs = [p.logs() for p in run.processes]
            run.check("output_never_contains_generated_secrets",
                      not any(s in text for s in run.secrets for text in logs + run.outputs))
        except Exception as error:
            run.check("output_never_contains_generated_secrets", False, f"logs unreadable: {type(error).__name__}")
    finally:
        if mock is not None:
            mock.shutdown()
            run.observe("mock_provider_calls", mock.calls)
        left = run.cleanup()
        shutil.rmtree(work, ignore_errors=True)
        run.check("owned_resources_removed", not left and not work.exists(), " ".join(left))
    run.report["failed"] = run.failures
    run.report["waived"] = run.waived
    # A waived requirement makes the run development evidence only, never a certification.
    run.report["result"] = "failed" if run.failures else ("development-only" if run.waived else "passed")
    run.report["finished_at"] = datetime.now(timezone.utc).isoformat()
    encoded = run.scrub(json.dumps(run.report, indent=2, sort_keys=True))
    if any(s in encoded for s in run.secrets):  # unreachable after scrub; kept as the last guard
        raise SystemExit("report still holds a secret; nothing written")
    args.output.write_text(encoded + "\n")
    print(f"{len(run.report['checks'])} checks, failed: {run.failures}, waived: {run.waived}, result: {run.report['result']}")
    return 1 if run.failures else (3 if run.waived else 0)


def _self_test():
    import struct
    import tempfile
    import unittest
    from pathlib import Path

    cr = sys.modules[__name__]

    def pe_bytes(machine=0x8664, magic=0x20B, subsystem=3):
        head = bytearray(512)
        head[0:2] = b"MZ"
        pe = 0x80
        struct.pack_into("<I", head, 0x3C, pe)
        head[pe:pe + 4] = b"PE\0\0"
        struct.pack_into("<H", head, pe + 4, machine)
        struct.pack_into("<H", head, pe + 24, magic)
        struct.pack_into("<H", head, pe + 24 + 68, subsystem)
        return bytes(head)

    class DescribeExecutable(unittest.TestCase):

        def describe(self, data):
            with tempfile.NamedTemporaryFile(delete=False) as f:
                f.write(data)
            try:
                return cr.pe_description(Path(f.name))
            finally:
                Path(f.name).unlink()

        def test_reads_the_wording_file_prints(self):
            # `file -b` on the Go windows/amd64 build prints exactly this prefix.
            self.assertEqual(self.describe(pe_bytes()), "PE32+ executable (console) x86-64, for MS Windows")
            self.assertEqual(self.describe(pe_bytes(machine=0xAA64, subsystem=2)), "PE32+ executable (GUI) Aarch64, for MS Windows")
            self.assertEqual(self.describe(pe_bytes(magic=0x10B, machine=0x14C)), "PE32 executable (console) Intel 80386, for MS Windows")

        def test_anything_else_never_matches_a_pe_expectation(self):
            for data in (b"\x7fELF" + bytes(60), b"MZ" + bytes(10), pe_bytes()[:0x90], b""):
                self.assertNotIn("PE32", self.describe(data))

    suite = unittest.TestSuite([
        DescribeExecutable('test_anything_else_never_matches_a_pe_expectation'),
        DescribeExecutable('test_reads_the_wording_file_prints'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
