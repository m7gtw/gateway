"""Owned local integration fixtures. This module is development tooling only."""

from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import secrets
import socket
import stat
import subprocess
import tempfile
import time
from urllib.parse import quote, urlsplit

from test_process import CleanupError, run_owned


ROOT = Path(__file__).resolve().parent.parent
COMPOSE = ROOT / "deploy/validation/test-services/compose.yaml"
SERVICE_PORTS = {"postgres": 5432, "redis": 6379, "memcached": 11211, "clickhouse": 9000}
# The analytics store's tests read the ClickHouse address, user and password
#; a shared value of any of them would point a gate at a server it
# does not own.
CLICKHOUSE_ENV = (
    "GATEWAY_TEST_CLICKHOUSE_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_USER",
    "GATEWAY_TEST_CLICKHOUSE_PASSWORD",
)
SERVICE_ENV = (
    "GATEWAY_TEST_DATABASE_URL", "GATEWAY_TEST_REDIS_URL",
    "GATEWAY_TEST_MEMCACHED_ADDRESS", *CLICKHOUSE_ENV,
)
RUN_ID = re.compile(r"[a-f0-9]{32}")
PINNED_IMAGE = re.compile(r"[a-z0-9][a-z0-9./:_-]*:[0-9][a-zA-Z0-9._-]*@sha256:[a-f0-9]{64}")


class FixtureError(Exception):
    """Safe diagnostic: never include a raw subprocess error or environment."""


def event(name, **fields):
    import sys
    print(json.dumps({"event": name, **fields}, sort_keys=True), file=sys.stderr, flush=True)


def reject_shared_endpoints(env):
    present = [key for key in SERVICE_ENV if env.get(key)]
    if present:
        raise FixtureError("unset shared test endpoint variables; the runner supplies owned fixtures: " + ", ".join(present))


def reject_paid_opt_ins(env):
    present = sorted(key for key, value in env.items() if key.startswith("GATEWAY_TEST_REAL_") and value)
    if present:
        raise FixtureError("real-provider test opt-ins are not allowed in gates: " + ", ".join(present))


@contextmanager
def gate_lock(path):
    """A stable per-checkout inode prevents races in generated site/UI artifacts."""
    if Path(path).is_symlink():
        raise FixtureError("gate lock cannot be a symbolic link")
    flags = os.O_RDWR | os.O_CREAT | getattr(os, "O_NOFOLLOW", 0)
    try:
        fd = os.open(path, flags, 0o600)
    except OSError:
        raise FixtureError("cannot open the checkout gate lock") from None
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise FixtureError("gate lock must be a single regular file")
        try:
            if os.name == "nt":
                import msvcrt
                if info.st_size == 0:
                    os.write(fd, b"0")
                os.lseek(fd, 0, os.SEEK_SET)
                msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            raise FixtureError("another gate owns this checkout; use a separate worktree") from None
        yield
    finally:
        # Do not unlink: replacing an in-use lock inode would allow a second gate.
        os.close(fd)


class LocalDocker:
    def __init__(self, timeout=15, env=None, cancellation=None, context=None):
        self.timeout = timeout
        self.env = dict(os.environ if env is None else env)
        self.cancellation = cancellation
        context = context or self.call(["context", "show"])
        if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", context):
            raise FixtureError("invalid Docker context name")
        raw = self.call(["context", "inspect", context, "--format", "{{json .Endpoints.docker.Host}}"])
        try:
            endpoint = json.loads(raw)
        except (ValueError, TypeError):
            raise FixtureError("invalid Docker context endpoint") from None
        if not isinstance(endpoint, str):
            raise FixtureError("invalid Docker context endpoint")
        parsed = urlsplit(endpoint)
        if not (parsed.scheme == "unix" and not parsed.netloc) and not (
            parsed.scheme == "npipe" and not parsed.netloc and parsed.path.startswith("//./pipe/")
        ) and not (
            parsed.scheme == "tcp" and parsed.hostname in ("localhost", "127.0.0.1", "::1")
        ):
            raise FixtureError("test fixtures require a local Docker endpoint")
        self.context = context
        self.env.pop("DOCKER_HOST", None)
        self.env["DOCKER_CONTEXT"] = context
        self.daemon_id = self.call(["info", "--format", "{{.ID}}"])
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9:_-]{0,127}", self.daemon_id):
            raise FixtureError("invalid Docker daemon identity")

    def call(self, args, *, env=None, timeout=None, allow_cancel=True):
        prefix = ["docker"]
        if hasattr(self, "context"):
            prefix += ["--context", self.context]
        try:
            result = run_owned(
                prefix + list(args), env=self.env if env is None else env,
                capture=True, timeout=timeout or self.timeout,
                cancellation=self.cancellation if allow_cancel else None,
            )
        except (OSError, subprocess.TimeoutExpired, CleanupError):
            raise FixtureError("Docker command unavailable or timed out") from None
        if result.returncode:
            raise FixtureError("Docker command failed (exit " + str(result.returncode) + ")")
        return result.stdout.strip()


class TestServices:
    def __init__(self, docker, run_id, *, startup_timeout=60, cleanup_timeout=30):
        if not RUN_ID.fullmatch(run_id):
            raise FixtureError("run ID must be 32 lowercase hexadecimal characters")
        self.docker = docker
        self.run_id = run_id
        self.project = "m7gtw-test-" + run_id
        self.startup_timeout = startup_timeout
        self.cleanup_timeout = cleanup_timeout
        self.services = tuple(SERVICE_PORTS)
        self.validated = False
        self.may_have_resources = False
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-test-config-")
        folder = Path(self.temp.name)
        self.compose_file = folder / "compose.yaml"
        self.empty_env = folder / "empty.env"
        self.empty_env.write_text("")
        self.password = secrets.token_urlsafe(24)
        self.clickhouse_password = secrets.token_urlsafe(24)
        self.env = {k: v for k, v in docker.env.items() if not k.startswith("COMPOSE_")}
        self.env.update(GATEWAY_TEST_RUN_ID=run_id, GATEWAY_TEST_POSTGRES_PASSWORD=self.password,
                        GATEWAY_TEST_CLICKHOUSE_PASSWORD=self.clickhouse_password)

    def compose(self, *args, timeout=None):
        if not self.compose_file.exists():
            self.compose_file.write_bytes(COMPOSE.read_bytes())
        return self.docker.call([
            "compose", "--project-name", self.project,
            "--project-directory", str(self.compose_file.parent),
            "--env-file", str(self.empty_env), "--file", str(self.compose_file),
            *args,
        ], env=self.env, timeout=timeout)

    def validate(self):
        try:
            config = json.loads(self.compose("config", "--format", "json"))
        except (ValueError, TypeError):
            raise FixtureError("invalid test Compose configuration") from None
        services = config.get("services", {})
        if set(services) != set(SERVICE_PORTS):
            raise FixtureError("test Compose must contain exactly the owned fixture services")
        for name, service in services.items():
            if not PINNED_IMAGE.fullmatch(service.get("image", "")):
                raise FixtureError("test service images require exact versions and sha256 digests")
            ports = service.get("ports", [])
            if len(ports) != 1 or ports[0].get("host_ip") != "127.0.0.1" or str(ports[0].get("published")) != "0" or ports[0].get("target") != SERVICE_PORTS[name]:
                raise FixtureError("test ports must be dynamic and loopback-only")
            if service.get("network_mode") or service.get("privileged"):
                raise FixtureError("test services cannot use host networking or privilege")
            if any(v.get("type") != "volume" for v in service.get("volumes", [])):
                raise FixtureError("test services cannot mount host files")
            if service.get("labels", {}).get("io.m7gtw.test-run") != self.run_id:
                raise FixtureError("test service ownership label missing")
            if name not in self.services:
                continue
            try:
                image_volumes = json.loads(self.docker.call([
                    "image", "inspect", service["image"], "--format", "{{json .Config.Volumes}}",
                ])) or {}
            except (ValueError, TypeError):
                raise FixtureError("invalid image volume declaration") from None
            targets = {v["target"] for v in service.get("volumes", [])}
            if not set(image_volumes).issubset(targets):
                raise FixtureError("image requires undeclared anonymous volumes")
        for kind in ("networks", "volumes"):
            for resource in config.get(kind, {}).values():
                if resource.get("external") or not resource.get("name", "").startswith(self.project + "_"):
                    raise FixtureError("test networks/volumes must belong to this project")
        self.validated = True

    def endpoint(self, name):
        value = self.compose("port", name, str(SERVICE_PORTS[name]))
        match = re.fullmatch(r"127\.0\.0\.1:([0-9]{1,5})", value)
        if not match or not 0 < int(match[1]) <= 65535:
            raise FixtureError("invalid local test service port")
        return value

    def waited_on(self, elapsed):
        """What a start that did not finish was waiting on: every service
        that is not running and healthy, with its state, and the services
        that exist among them (their logs are worth reading). Only fixed
        words and the services' own names reach the message.

        Compose's --wait stops as soon as a health check reports unhealthy,
        well before its limit: the message says how long the start took,
        not only the limit it was given, so a service that failed is not
        read as one that was slow."""
        if elapsed >= self.startup_timeout:
            prefix = "test services not ready within " + str(self.startup_timeout) + " s"
        else:
            prefix = "test services not ready after " + str(int(elapsed)) + " s of " + str(self.startup_timeout) + " s"
        try:
            listing = self.compose("ps", "--all", "--format", "json")
            rows = []
            for chunk in ([listing] if listing.lstrip().startswith("[") else listing.splitlines()):
                parsed = json.loads(chunk) if chunk.strip() else []
                rows += parsed if isinstance(parsed, list) else [parsed]
        except (FixtureError, ValueError, TypeError):
            return prefix + " (their state could not be read)", []
        states = {}
        for row in rows:
            if not isinstance(row, dict) or row.get("Service") not in SERVICE_PORTS:
                continue
            state, health = str(row.get("State", "")), str(row.get("Health", ""))
            if state == "running" and health in ("", "healthy"):
                continue
            words = state if re.fullmatch(r"[a-z]{1,16}", state) else "unknown state"
            if state == "running" and re.fullmatch(r"[a-z]{1,16}", health):
                words += ", health check " + health
            elif state == "exited" and isinstance(row.get("ExitCode"), int):
                words += " " + str(row["ExitCode"])
            states[row["Service"]] = words
        seen = {row.get("Service") for row in rows if isinstance(row, dict)}
        waiting = [name + " (" + states.get(name, "not created") + ")" for name in self.services
                   if name in states or name not in seen]
        if not waiting:
            return prefix + " (every service reports ready; Docker did not answer in time)", []
        return prefix + ": waited on " + ", ".join(waiting), [name for name in self.services if name in states]

    def redact(self, text):
        """A service's own output, fit for a public log: the run's passwords
        replaced, control characters (terminal escapes) dropped, each line
        bounded."""
        for secret in (self.password, self.clickhouse_password):
            text = text.replace(secret, "[run password]")
        lines = ("".join(c for c in line if c == "\t" or c.isprintable())[:400] for line in text.splitlines())
        return "\n".join(lines)

    def show_logs(self, names, tail=40):
        """Print, on stderr, the last log lines and the last health check
        outputs of each service a failed start waited on: the cause is in
        them (a health check that cannot pass says why in its output), and
        a CI run's services are gone once it ends."""
        import sys
        for name in names:
            try:
                logs = self.redact(self.compose("logs", "--no-color", "--no-log-prefix", "--tail", str(tail), name))
            except FixtureError:
                logs = "(its logs could not be read)"
            checks = []
            try:
                ids = self.compose("ps", "--all", "--quiet", name).split()
                health = json.loads(self.docker.call(["inspect", "--format", "{{json .State.Health}}", ids[0]])) if ids else None
                for entry in ((health or {}).get("Log") or [])[-3:]:
                    checks.append("exit " + str(entry.get("ExitCode")) + ": " + self.redact(str(entry.get("Output", ""))).strip())
            except (FixtureError, ValueError, TypeError, AttributeError):
                checks.append("(its health checks could not be read)")
            print("--- " + name + ": last " + str(tail) + " log lines ---\n" + (logs or "(no output)"), file=sys.stderr)
            if checks:
                print("--- " + name + ": last health checks ---\n" + "\n".join(checks), file=sys.stderr)
            print("--- end of " + name + " ---", file=sys.stderr, flush=True)

    def start(self):
        self.validate()
        self.may_have_resources = True  # An interrupted up may have created resources.
        started = time.monotonic()
        deadline = started + self.startup_timeout
        try:
            self.compose("up", "--detach", "--wait", "--wait-timeout", str(self.startup_timeout),
                         "--pull", "never", "--no-build", *self.services, timeout=self.startup_timeout + self.docker.timeout)
        except FixtureError:
            # Fail with the cause: which service the start was waiting on,
            # not only that a Docker command failed, and what it said.
            message, failing = self.waited_on(time.monotonic() - started)
            self.show_logs(failing)
            raise FixtureError(message) from None
        addresses = {name: self.endpoint(name) for name in self.services}
        while True:
            if self.docker.cancellation is not None:
                self.docker.cancellation.check()
            try:
                with socket.create_connection(tuple(addresses["memcached"].split(":")), timeout=1) as conn:
                    conn.sendall(b"version\r\n")
                    with conn.makefile("rb") as stream:
                        response = stream.readline(256)
                    if not re.fullmatch(rb"VERSION [^\r\n]{1,80}\r\n", response):
                        raise FixtureError("unexpected Memcached readiness response")
                break
            except OSError:
                if time.monotonic() >= deadline:
                    raise FixtureError("test services not ready within " + str(self.startup_timeout)
                                       + " s: waited on memcached (no answer to version on its port)") from None
                time.sleep(0.05)  # Readiness polling, never a retry of a failed test.
        env = dict(self.docker.env)
        env.update({
            "GATEWAY_TEST_DATABASE_URL": "postgres://gateway_test:" + quote(self.password, safe="") + "@" + addresses["postgres"] + "/gateway_test?sslmode=disable",
            "GATEWAY_TEST_REDIS_URL": "redis://" + addresses["redis"] + "/0",
            "GATEWAY_TEST_MEMCACHED_ADDRESS": addresses["memcached"],
            "GATEWAY_TEST_CLICKHOUSE_ADDRESS": addresses["clickhouse"],
            "GATEWAY_TEST_CLICKHOUSE_USER": "gateway_test",
            "GATEWAY_TEST_CLICKHOUSE_PASSWORD": self.clickhouse_password,
            "GATEWAY_TEST_RUN_ID": self.run_id,
            "GATEWAY_TEST_COMPOSE_PROJECT": self.project,
        })
        event("test_services_ready", run_id=self.run_id, project=self.project,
              docker_context=self.docker.context, daemon_id=self.docker.daemon_id)
        return env

    def cleanup(self):
        """Scope teardown to this project and prove no labeled resource remains."""
        deadline = time.monotonic() + self.cleanup_timeout
        try:
            if not self.may_have_resources:
                return
            def call(args):
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise FixtureError("owned resource cleanup deadline exceeded")
                return self.docker.call(args, timeout=remaining, allow_cancel=False)

            def listed(command):
                return call([*command, "--filter", "label=com.docker.compose.project=" + self.project]).splitlines()

            # A named context can be retargeted after startup. An empty daemon
            # must never masquerade as proof that this run was cleaned.
            if call(["info", "--format", "{{.ID}}"]) != self.docker.daemon_id:
                raise FixtureError("Docker daemon identity changed; refusing cleanup")
            resources = {}
            owned_containers = set()
            for kind, command in (("container", ["ps", "--all", "--quiet", "--no-trunc"]),
                                  ("network", ["network", "ls", "--quiet", "--no-trunc"]),
                                  ("volume", ["volume", "ls", "--quiet"])):
                ids = listed(command)
                if len(ids) > 16:
                    raise FixtureError("unexpected number of owned test resources")
                try:
                    inspected = json.loads(call([kind, "inspect", *ids])) if ids else []
                except (ValueError, TypeError):
                    raise FixtureError("invalid owned resource inspection") from None
                if len(inspected) != len(ids):
                    raise FixtureError("incomplete owned resource inspection")
                resources[kind] = inspected
                for item in inspected:
                    labels = (item.get("Config", {}) if kind == "container" else item).get("Labels") or {}
                    if labels.get("com.docker.compose.project") != self.project or labels.get("io.m7gtw.test-run") != self.run_id:
                        raise FixtureError("foreign or missing run ownership; refusing destructive cleanup")
                    if kind == "container":
                        if labels.get("com.docker.compose.service") not in SERVICE_PORTS:
                            raise FixtureError("unexpected project member; refusing cleanup")
                        expected_name = "/" + self.project + "-" + labels["com.docker.compose.service"] + "-1"
                        if item.get("Name") != expected_name:
                            raise FixtureError("unexpected container name; refusing cleanup")
                        owned_containers.add(item["Id"])
                    elif not re.fullmatch(re.escape(self.project) + r"_[a-z0-9_-]+", item.get("Name", "")):
                        raise FixtureError("unexpected owned resource name")
                    if kind != "volume" and not re.fullmatch(r"[a-f0-9]{64}", item.get("Id", "")):
                        raise FixtureError("invalid immutable resource ID")
                if {item["Name" if kind == "volume" else "Id"] for item in inspected} != set(ids):
                    raise FixtureError("resource inspection changed identity")
            owned_volumes = {item["Name"] for item in resources["volume"]}
            for container in resources["container"]:
                if any(m.get("Type") != "volume" or m.get("Name") not in owned_volumes for m in container.get("Mounts", [])):
                    raise FixtureError("unowned container mount; refusing cleanup")
            for network in resources["network"]:
                if not set(network.get("Containers", {})).issubset(owned_containers):
                    raise FixtureError("foreign network member; refusing cleanup")
            for volume in resources["volume"]:
                users = call(["ps", "--all", "--quiet", "--no-trunc", "--filter", "volume=" + volume["Name"]]).splitlines()
                if not set(users).issubset(owned_containers):
                    raise FixtureError("foreign volume user; refusing cleanup")
            # Delete the inspected immutable IDs, never a dynamic orphan set.
            for item in resources["container"]:
                call(["container", "rm", "--force", "--volumes", item["Id"]])
            for item in resources["network"]:
                call(["network", "rm", item["Id"]])
            for item in resources["volume"]:
                call(["volume", "rm", item["Name"]])
            for command in (["ps", "--all", "--quiet"], ["network", "ls", "--quiet"], ["volume", "ls", "--quiet"]):
                if listed(command):
                    raise FixtureError("owned test resources remain after cleanup")
        finally:
            self.temp.cleanup()
        event("test_services_cleaned", run_id=self.run_id, project=self.project)
