#!/usr/bin/env python3
"""Exercise one installed local NPX artifact against owned PostgreSQL.

No npm publication, public registry, provider call or arbitrary database fallback.
Run through with-test-services.py; output is a sanitized JSON receipt.
"""
from __future__ import annotations

import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import build_opener, HTTPRedirectHandler, ProxyHandler, Request


class CertificationError(Exception):
    pass


# The last step entered, so a sanitized failure still says where it happened.
STAGE = ["start"]


def stage(name):
    STAGE[0] = name


# Windows: no process groups or signals. A launcher gets a process group
# of its own (CREATE_NEW_PROCESS_GROUP) and CTRL_BREAK_EVENT where POSIX gets
# SIGTERM; the native child is found and stopped by its packaged image name.
WINDOWS = os.name == "nt"
NATIVE_IMAGE = "windows-amd64.exe"


def spawn(args, **options):
    if WINDOWS:
        options["creationflags"] = subprocess.CREATE_NEW_PROCESS_GROUP
    else:
        options["start_new_session"] = True
    return subprocess.Popen(args, **options)


# The installed package's directory, once known: on Windows the native
# processes are found by executable path under it, so another gateway on the
# host is never reported or stopped.
INSTALL = [None]


def native_pids():
    if INSTALL[0] is None:
        return []
    script = ("Get-CimInstance Win32_Process -Filter \"Name='%s'\" | Where-Object { $_.ExecutablePath -and "
              "$_.ExecutablePath.StartsWith('%s', [StringComparison]::OrdinalIgnoreCase) } | "
              "ForEach-Object { $_.ProcessId }") % (NATIVE_IMAGE, str(INSTALL[0]).replace("'", "''"))
    # By absolute path: the certifier's PATH holds System32 but not the
    # PowerShell directory under it.
    powershell = os.path.join(os.environ.get("SystemRoot", os.environ.get("SYSTEMROOT", r"C:\Windows")),
                              "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
    listing = subprocess.run([powershell, "-NoProfile", "-NonInteractive", "-Command", script],
                             capture_output=True, text=True, timeout=60).stdout
    return [line.strip() for line in listing.splitlines() if line.strip().isdigit()]


def descendants(pid):
    """POSIX: the live descendants of pid, from /proc on Linux, ps elsewhere.

    The POSIX launcher starts the gateway in a session and process group of
    its own, so the launcher's group no longer holds it; its process
    ID, taken while the launcher runs, is what finds it afterwards."""
    parents = {}
    if os.path.isdir("/proc/self"):
        for entry in os.listdir("/proc"):
            if not entry.isdigit():
                continue
            try:
                with open("/proc/%s/stat" % entry, "rb") as stat:
                    # The command name is parenthesized and may hold spaces.
                    parents[int(entry)] = int(stat.read().rsplit(b")", 1)[1].split()[1])
            except (OSError, IndexError, ValueError):
                continue
    else:
        listing = subprocess.run(["ps", "-A", "-o", "pid=", "-o", "ppid="], capture_output=True, text=True, timeout=10).stdout
        for line in listing.splitlines():
            fields = line.split()
            if len(fields) == 2 and all(field.isdigit() for field in fields):
                parents[int(fields[0])] = int(fields[1])
    found, frontier = [], [pid]
    while frontier:
        children = [child for child, parent in parents.items() if parent in frontier and child not in found]
        found += children
        frontier = children
    return found


def alive(pid):
    """Whether pid, or a process group it leads, still exists. An orphaned
    gateway is adopted by PID 1, which in the Linux certifier's container is
    this process: reap it here, and count a zombie as gone."""
    try:
        os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        pass
    try:
        with open("/proc/%d/stat" % pid, "rb") as stat:
            if stat.read().rsplit(b")", 1)[1].split()[0] == b"Z":
                return False
    except (OSError, IndexError):
        pass
    for probe in (os.kill, os.killpg):
        try:
            probe(pid, 0)
            return True
        except ProcessLookupError:
            continue
        except PermissionError:  # another user's process reusing the ID
            return False
    return False


def native_alive(process, natives=()):
    """Whether the launcher's native gateway outlived it: a process of the
    launcher's group, or one of the natives recorded while it ran."""
    if WINDOWS:
        return bool(native_pids())
    try:
        os.killpg(process.pid, 0)
        return True
    except ProcessLookupError:
        return any(alive(pid) for pid in natives)


def kill_all(process, native=False, natives=()):
    """The process and its children; with native=True on Windows, also this
    install's gateway left running, which the launcher may have orphaned.
    Only for the long-running launcher: a short command's cleanup must not
    stop the gateway that is being exercised meanwhile. On POSIX, the
    launcher's descendants and the natives recorded earlier, with their
    groups: the gateway does not share the launcher's."""
    if WINDOWS:
        subprocess.run(["taskkill", "/F", "/T", "/PID", str(process.pid)], capture_output=True, timeout=30)
        if native:
            for pid in native_pids():
                subprocess.run(["taskkill", "/F", "/PID", pid], capture_output=True, timeout=30)
        return
    targets = descendants(process.pid) if process.poll() is None else []
    for pid in [process.pid, *targets, *natives]:
        for kill in (os.killpg, os.kill):
            try:
                kill(pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                pass


def stop_gracefully(process):
    if WINDOWS:
        process.send_signal(signal.CTRL_BREAK_EVENT)
    else:
        process.terminate()


def require(ok, message):
    if not ok:
        raise CertificationError(message)


def owned_database(environment):
    """Only the local runner's explicitly selected, per-run fixture is admitted."""
    require(bool(re.fullmatch(r"[0-9a-f]{32}", environment.get("GATEWAY_TEST_RUN_ID", ""))),
            "run through scripts/with-test-services.py (owned run ID required)")
    raw = environment.get("GATEWAY_TEST_DATABASE_URL", "")
    try:
        address = urlsplit(raw)
        valid = address.scheme in ("postgres", "postgresql") and address.hostname in ("127.0.0.1", "localhost", "::1") and address.port
    except ValueError:
        valid = False
    require(bool(valid), "owned loopback PostgreSQL endpoint required")
    return raw


def child_environment(work, database):
    """Never inherit provider credentials, npm hooks, proxies or owner config."""
    env = {name: os.environ[name] for name in ("PATH", "SYSTEMROOT", "WINDIR", "TMPDIR", "PATHEXT", "COMSPEC", "SYSTEMDRIVE") if name in os.environ}
    env.update({"HOME": str(work / "home"), "npm_config_cache": str(work / "npm-cache"),
                "npm_config_userconfig": str(work / "empty.npmrc"), "npm_config_globalconfig": str(work / "empty-global.npmrc"),
                "npm_config_offline": "true", "npm_config_ignore_scripts": "true", "NO_PROXY": "127.0.0.1,localhost,::1",
                "GATEWAY_DATABASE_URL": database})
    (work / "home").mkdir()
    if WINDOWS:
        (work / "tmp").mkdir()
        env.update({"USERPROFILE": str(work / "home"), "APPDATA": str(work / "home"), "LOCALAPPDATA": str(work / "home"),
                    "TEMP": str(work / "tmp"), "TMP": str(work / "tmp")})
    for name in ("empty.npmrc", "empty-global.npmrc"):
        (work / name).write_text("")
    admin, client = (secrets.token_hex(32) for _ in range(2))
    env.update({"GATEWAY_UI_ADMIN_SHA256": hashlib.sha256(admin.encode()).hexdigest(),
                "GATEWAY_UI_VIEWER_SHA256": hashlib.sha256(secrets.token_bytes(32)).hexdigest(),
                "GATEWAY_CLIENT_KEY_SHA256": hashlib.sha256(client.encode()).hexdigest(),
                "GATEWAY_UI_SESSION_KEY": secrets.token_hex(32), "GATEWAY_PROVIDER_ENCRYPTION_KEY": secrets.token_hex(32),
                "OPENAI_API_KEY": secrets.token_hex(32)})
    return env, admin, client


def command(args, *, cwd, env, expected=0, timeout=45):
    process = None
    try:
        process = spawn(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        out, err = process.communicate(timeout=timeout)
        # Name the program, a plain-word sub-command and both statuses, never
        # the output or free-form arguments (they may carry private values): a
        # stale tarball or a wrong expectation must be told apart without
        # rerunning by hand.
        words = [Path(str(args[0])).name] + [Path(str(a)).name for a in args[1:3]]
        step = " ".join([words[0], *(w for w in words[1:] if re.fullmatch(r"[a-z][a-z0-9.-]{0,23}", w))])
        require(process.returncode == expected,
                f"artifact command returned unexpected status ({step}: {process.returncode}, expected {expected})")
        require(len(out) + len(err) <= 2 * 1024 * 1024, "artifact command output exceeded budget")
        return out
    except (OSError, subprocess.TimeoutExpired):
        raise CertificationError("bounded artifact command failed") from None
    finally:
        if process is not None:
            kill_all(process)
            process.wait(timeout=3)
            if process.stdout is not None:
                process.stdout.close()
            if process.stderr is not None:
                process.stderr.close()


def free_address():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return "127.0.0.1:" + str(listener.getsockname()[1])


def configuration(address):
    return {
        "version": 1, "listen": address,
        "lifecycle": {"drain_delay": "0s", "shutdown_timeout": "5s"},
        "features": {name: True for name in ("ui", "admin_viewer", "console_users", "identity_management", "team_management", "chat_completions")},
        "storage": {"database_url_env": "GATEWAY_DATABASE_URL", "database": {"max_connections": 8, "min_connections": 0, "connect_timeout": "1s", "acquire_timeout": "1s", "startup_timeout": "1s", "migration_timeout": "60s", "tls": {"mode": "disable"}}},
        "admin": {"token_sha256_env": "GATEWAY_UI_ADMIN_SHA256", "viewer_token_sha256_env": "GATEWAY_UI_VIEWER_SHA256", "session_key_env": "GATEWAY_UI_SESSION_KEY", "allow_insecure_http": True},
        "keys": [{"id": "npx-fixture", "principal": "npx-fixture", "team": "npx-fixture", "kind": "service_account", "sha256_env": "GATEWAY_CLIENT_KEY_SHA256", "allowed_models": ["npx-model"], "scopes": ["route:models"]}],
        "providers": [{"id": "npx-disabled-origin", "protocol": "openai", "base_url": "http://127.0.0.1:9/v1", "api_key_env": "OPENAI_API_KEY"}],
        "models": [{"id": "npx-model", "capabilities": ["chat"], "targets": [{"provider": "npx-disabled-origin", "model": "synthetic"}]}],
    }


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None


OPENER = build_opener(ProxyHandler({}), NoRedirect())


def request(base, path, *, method="GET", payload=None, bearer="", cookie="", csrf=""):
    headers = {"Content-Type": "application/json"}
    for name, value in (("Authorization", "Bearer " + bearer if bearer else ""), ("Cookie", cookie), ("X-CSRF-Token", csrf)):
        if value:
            headers[name] = value
    body = json.dumps(payload).encode() if payload is not None else None
    try:
        response = OPENER.open(Request(base + path, data=body, method=method, headers=headers), timeout=2)
    except HTTPError as error:
        response = error
    with response:
        raw = response.read(4 * 1024 * 1024 + 1)
        require(len(raw) <= 4 * 1024 * 1024, "HTTP response exceeded budget")
        return response.status, response.headers, raw


@contextmanager
def running(entry, work, env, base, index, sensitive=()):
    path = work / ("gateway-%d.log" % index)
    with path.open("wb") as output:
        process = spawn(entry, cwd=work, env=env, stdout=output, stderr=output)
        natives = []
        try:
            deadline = time.monotonic() + 30
            while True:
                require(process.poll() is None, "installed gateway failed before readiness")
                try:
                    if request(base, "/health/ready")[0] == 200:
                        break
                except (URLError, OSError):
                    pass
                require(time.monotonic() < deadline, "installed gateway readiness deadline exceeded")
                time.sleep(0.03)
            if not WINDOWS:
                natives += descendants(process.pid)
            yield process
        finally:
            if process.poll() is None:
                # POSIX: TERM to the launcher, which must forward it. Windows:
                # CTRL_BREAK to the console group, which the gateway receives
                # itself; the launcher must outlive its drain.
                stop_gracefully(process)
            try:
                process.wait(timeout=10)
                # A successful wrapper exit must mean its native child finished.
                # Cleanup must never turn a missing signal forward into a pass.
                if native_alive(process, natives):
                    raise CertificationError("installed launcher exited with a surviving native process group")
            except subprocess.TimeoutExpired:
                kill_all(process, native=True, natives=natives)
                process.wait(timeout=3)
                raise CertificationError("installed launcher failed bounded graceful shutdown") from None
            finally:
                # Even a failed Node launcher must not leave its native child alive.
                kill_all(process, native=True, natives=natives)
        require(process.returncode == 0, "installed launcher did not exit cleanly after TERM")
    require(path.stat().st_size <= 4 * 1024 * 1024, "gateway log exceeded budget")
    log = path.read_text(errors="replace")
    forbidden = [env.get(name, "") for name in ("GATEWAY_DATABASE_URL", "GATEWAY_UI_SESSION_KEY", "GATEWAY_PROVIDER_ENCRYPTION_KEY", "OPENAI_API_KEY")]
    require(all(value not in log for value in [*forbidden, *sensitive] if value), "gateway log exposed a synthetic credential")


# How the stop reaches the launcher in each terminal check, and what
# the gateway must do: drain and exit 0, or, for a second Ctrl+C after its
# repeated-signal window, exit at once with 130.
TERMINAL_STOPS = {
    # The terminal sends ^C to its foreground group, the launcher's.
    "terminal_ctrl_c_single_drain": "ctrl_c",
    # An IDE or supervisor that signals one PID; npm forwarding SIGINT.
    "launcher_sigint_drain": "launcher_sigint",
    "launcher_sigterm_drain": "launcher_sigterm",
    # systemd's default KillMode=control-group signals every process of the
    # unit: the gateway directly and the launcher, whose group it then
    # signals too; the gateway gets the stop twice and drains once.
    "group_and_cgroup_sigterm_single_drain": "group_sigterm",
    # A closed terminal or a supervisor's hangup, forwarded as SIGTERM.
    "launcher_sighup_drain": "launcher_sighup",
    "second_ctrl_c_after_window_forces_exit": "ctrl_c_twice",
    # Nothing can be forwarded (`timeout -k`, `kill -9 -PGID`, a test
    # runner's group kill): the end of the gateway's parent lifeline must
    # drain it; nothing may be left running.
    "launcher_group_sigkill_lifeline_drain": "group_sigkill",
}
# The second Ctrl+C comes this long after the first: beyond the gateway's
# one-second repeated-signal window and well inside the longer drain delay
# that check runs with (FORCED_DRAIN_DELAY), also on an emulated host.
SECOND_PRESS_AFTER = 1.4
FORCED_DRAIN_DELAY = "4s"


def interrupted_in_terminal(entry, work, env, base, client, sensitive=(), stop="ctrl_c"):
    """One stop of the installed gateway on a pseudo-terminal.

    The launcher is the session leader of a pseudo-terminal, so a ^C written
    to it reaches the launcher's foreground group as in a real terminal; the
    gateway runs in a session of its own and gets each stop from the launcher
    only. A draining stop must keep requests served while readiness answers
    503 for the drain delay, log one drain, and end with the launcher's 0; a
    second ^C after the window ends it at once with 130. A SIGKILL of the
    launcher's group must still drain the gateway through its lifeline; its
    log lines are lost with the hung-up terminal, so the drain is observed by
    HTTP and the gateway must be gone afterwards. Either way no process of
    the launcher's group or the gateway's is left."""
    import pty
    import select
    require(stop in TERMINAL_STOPS.values(), "unknown terminal stop")
    pid, terminal = pty.fork()
    if pid == 0:
        try:
            os.chdir(str(work))
            os.execve(entry[0], entry, env)
        finally:
            os._exit(127)
    output = bytearray()
    status = [None]

    def read_output():
        while select.select([terminal], [], [], 0)[0]:
            try:
                chunk = os.read(terminal, 65536)
            except OSError:  # EIO on Linux once every writer is gone
                return
            if not chunk:
                return
            output.extend(chunk)
            require(len(output) <= 4 * 1024 * 1024, "gateway terminal output exceeded budget")

    def exited():
        if status[0] is None:
            done, raw = os.waitpid(pid, os.WNOHANG)
            if done:
                status[0] = os.waitstatus_to_exitcode(raw)
        return status[0] is not None

    served = False
    natives = []
    try:
        deadline = time.monotonic() + 30
        while True:
            read_output()
            require(not exited(), "installed gateway failed before readiness in a terminal")
            try:
                if request(base, "/health/ready")[0] == 200:
                    break
            except (URLError, OSError):
                pass
            require(time.monotonic() < deadline, "installed gateway readiness deadline exceeded in a terminal")
            time.sleep(0.03)
        natives += descendants(pid)
        require(bool(natives), "installed launcher has no native child in a terminal")
        if stop in ("ctrl_c", "ctrl_c_twice"):
            os.write(terminal, b"\x03")
        elif stop == "group_sigterm":
            for native in natives:
                os.kill(native, signal.SIGTERM)
            os.killpg(pid, signal.SIGTERM)
        elif stop == "group_sigkill":
            os.killpg(pid, signal.SIGKILL)
        else:
            os.kill(pid, {"launcher_sigint": signal.SIGINT, "launcher_sigterm": signal.SIGTERM, "launcher_sighup": signal.SIGHUP}[stop])
        pressed = time.monotonic()
        second = stop == "ctrl_c_twice"
        deadline = time.monotonic() + 15

        def finished():
            # After a group SIGKILL the launcher is gone at once; the orphaned
            # gateway's own end is what decides.
            return exited() and (stop != "group_sigkill" or not any(alive(native) for native in natives))
        while not finished():
            read_output()
            if not served:
                try:
                    served = request(base, "/health/ready")[0] == 503 and request(base, "/v1/models", bearer=client)[0] == 200
                except (URLError, OSError):
                    pass
            if second and served and time.monotonic() - pressed >= SECOND_PRESS_AFTER:
                os.write(terminal, b"\x03")
                second = False
            require(time.monotonic() < deadline, "installed launcher did not exit after a terminal stop (%s)" % stop)
            time.sleep(0.03)
        read_output()
        forced = output.count(b'"msg":"gateway forced exit"')
        # The status first: a gateway killed by a second delivery may exit
        # before its drain was observed, and the cause must be what fails.
        if stop == "ctrl_c_twice":
            require(not second, "installed gateway ended before the second Ctrl+C")
            require(status[0] == 130 and forced == 1, "a second Ctrl+C after the window did not force the exit with 130")
        elif stop == "group_sigkill":
            require(status[0] == -signal.SIGKILL, "installed launcher was not ended by the group SIGKILL")
        else:
            require(status[0] == 0 and forced == 0, "installed launcher did not exit cleanly after a terminal stop (%s)" % stop)
        require(served, "installed gateway did not serve through its drain after a terminal stop (%s)" % stop)
        if stop != "group_sigkill":
            require(output.count(b'"msg":"gateway draining"') == 1, "installed gateway did not log exactly one drain after a terminal stop (%s)" % stop)
        if stop == "group_sigterm":
            require(b'"msg":"gateway stop signal repeated, ignored"' in output, "installed gateway did not report the repeated SIGTERM it ignored")
        try:
            os.killpg(pid, 0)
            raise CertificationError("installed launcher exited with a surviving native process group")
        except ProcessLookupError:
            require(not any(alive(native) for native in natives), "installed launcher exited with a surviving native process group")
    finally:
        for target in [pid, *natives]:
            for kill in (os.killpg, os.kill):
                try:
                    kill(target, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
        if status[0] is None:
            os.waitpid(pid, 0)
        os.close(terminal)
    forbidden = [env.get(name, "") for name in ("GATEWAY_DATABASE_URL", "GATEWAY_UI_SESSION_KEY", "GATEWAY_PROVIDER_ENCRYPTION_KEY", "OPENAI_API_KEY")]
    require(all(value.encode() not in output for value in [*forbidden, *sensitive] if value), "gateway log exposed a synthetic credential")


def certify(archive):
    database = owned_database(os.environ)
    require(os.name == "posix" or WINDOWS, "a POSIX or Windows host is required")
    archive = Path(archive)
    require(archive.is_absolute() and archive.is_file() and archive.suffix == ".tgz", "absolute local .tgz required")
    with tarfile.open(archive, "r:gz") as package:
        member = package.getmember("package/package.json")
        require(member.isfile() and member.size <= 65536, "package manifest is missing or oversized")
        manifest = json.load(package.extractfile(member))
    name = manifest.get("name", "")
    require(bool(re.fullmatch(r"(?:@[a-z0-9._-]+/)?[a-z0-9._-]+", name)), "invalid package name")
    require(isinstance(manifest.get("version"), str), "package version missing")
    checks = []
    # Windows releases a stopped process's files a moment after it exits, so
    # the directory is removed with retries below instead of on exit.
    # ignore_cleanup_errors exists from Python 3.10; a POSIX host may run 3.9.
    options = {"ignore_cleanup_errors": True} if WINDOWS else {}
    work = None
    try:
        with tempfile.TemporaryDirectory(prefix="m7gtw-npx-cert-", **options) as temporary:
            work = Path(temporary)
            env, admin, client = child_environment(work, database)
            install = work / "installed"
            # The long form: Win32_Process reports executable paths that way,
            # and a TEMP with an 8.3 short-name part would never match.
            INSTALL[0] = Path(os.path.realpath(install)) if WINDOWS else install
            stage("install")
            npm = shutil.which("npm") or "npm"  # npm.cmd on Windows
            command([npm, "install", "--offline", "--ignore-scripts", "--no-audit", "--no-fund", "--prefix", str(install), str(archive)], cwd=work, env=env)
            shim = install / ("node_modules/.bin/m7gtw" + (".cmd" if WINDOWS else ""))
            require(shim.is_file(), "installed gateway bin shim missing")
            info = json.loads(command([str(shim), "version"], cwd=work, env=env))
            require(info.get("version") == manifest["version"], "package/native version mismatch")
            # One command name: no earlier name is installed.
            require(sorted(manifest["bin"]) == ["m7gtw"], "the package installs one command, m7gtw")
            # Windows: the bin shim is a cmd.exe script, and cmd.exe answers a
            # console control event with "Terminate batch job (Y/N)?"; the checks
            # run the launcher the shim runs, under node, so the gateway's own
            # handling of CTRL_BREAK is what they observe.
            launcher = install / "node_modules" / name / manifest["bin"]["m7gtw"]
            entry = [shutil.which("node") or "node", str(launcher)] if WINDOWS else [str(shim)]
            require(launcher.is_file(), "installed launcher missing")
            require(json.loads(command([*entry, "version"], cwd=work, env=env)) == info, "launcher and bin shim disagree")
            npm_info = json.loads(command([npm, "exec", "--offline", "--prefix", str(install), "--", "m7gtw", "version"], cwd=work, env=env))
            require(npm_info == info, "npm exec selected a different executable")
            checks += ["offline_install_outside_checkout", "native_and_npm_exec_version"]
            stage("validation")
            command([*entry, "validate"], cwd=work, env=env)
            checks.append("embedded_default_validation")
            address = free_address()
            config = work / "operator configuration.json"
            config.write_text(json.dumps(configuration(address)))
            config.chmod(0o600)
            explicit = dict(env, GATEWAY_CONFIG=str(config))
            command([*entry, "validate"], cwd=work, env=explicit)
            command([*entry, "--not-a-command"], cwd=work, env=explicit, expected=2)
            invalid = work / "invalid.yaml"
            invalid.write_text("version: [")
            command([*entry, "validate"], cwd=work, env=dict(env, GATEWAY_CONFIG=str(invalid)), expected=1)
            command([*entry, "validate"], cwd=work, env=dict(env, GATEWAY_CONFIG=str(work / "missing.yaml")), expected=1)
            missing_db = dict(explicit)
            del missing_db["GATEWAY_DATABASE_URL"]
            command(entry, cwd=work, env=missing_db, expected=1)
            command(entry, cwd=work, env=dict(explicit, GATEWAY_DATABASE_URL="postgres://synthetic:synthetic@127.0.0.1:1/absent?sslmode=disable"), expected=1, timeout=10)
            checks += ["exact_explicit_configuration_and_arguments", "invalid_and_missing_configuration_refused", "missing_and_unavailable_postgres_refused"]
            base = "http://" + address
            team_id = ""
            for index in (1, 2):
                stage("run %d" % index)
                with running(entry, work, explicit, base, index, (admin, client)):
                    require(request(base, "/health/live")[0] == 200, "liveness unavailable")
                    command([*entry, "healthcheck"], cwd=work, env=explicit)
                    status, headers, page = request(base, "/ui")
                    require(status == 200 and b"<html" in page[:2000].lower() and headers.get("Content-Security-Policy"), "embedded console unavailable")
                    for source in re.findall(rb'<script[^>]+src="([^"]+)"', page):
                        path = source.decode()
                        require(path.startswith("/ui/") and request(base, path)[0] == 200, "embedded console script unavailable")
                    require(request(base, "/openapi.yaml")[0] == 200, "embedded OpenAPI unavailable")
                    require(request(base, "/v1/models")[0] == 401, "anonymous inference access accepted")
                    status, _, raw = request(base, "/v1/models", bearer=client)
                    require(status == 200 and any(model.get("id") == "npx-model" for model in json.loads(raw).get("data", [])), "authenticated model catalog unavailable")
                    status, headers, raw = request(base, "/api/v1/admin/login", method="POST", payload={"token": admin})
                    cookie = headers.get("Set-Cookie", "").split(";", 1)[0]
                    csrf = json.loads(raw).get("csrf_token", "")
                    require(status == 200 and cookie and csrf, "console authentication failed")
                    if index == 1:
                        status, _, raw = request(base, "/api/v1/admin/teams", method="POST", payload={"name": "NPX certification " + os.environ["GATEWAY_TEST_RUN_ID"]}, cookie=cookie, csrf=csrf)
                        team_id = json.loads(raw).get("id", "")
                        require(status == 201 and team_id.startswith("team_"), "PostgreSQL mutation failed")
                    else:
                        status, _, raw = request(base, "/api/v1/admin/teams", cookie=cookie)
                        require(status == 200 and any(team.get("id") == team_id for team in json.loads(raw).get("data", [])), "team lost across launcher restart")
            checks += ["embedded_assets_and_health", "authenticated_api_and_anonymous_denial", "team_persistence_across_restart", "launcher_term_forwarding_and_clean_exit"]
            if not WINDOWS:
                # Windows has no pseudo-terminal; its console events are the
                # CTRL_BREAK runs above.
                configs = {}
                for delay in ("2s", FORCED_DRAIN_DELAY):
                    draining = configuration(address)
                    draining["lifecycle"]["drain_delay"] = delay
                    configs[delay] = work / ("terminal configuration %s.json" % delay)
                    configs[delay].write_text(json.dumps(draining))
                    configs[delay].chmod(0o600)
                for check, stop in TERMINAL_STOPS.items():
                    stage("terminal " + stop)
                    config_path = configs[FORCED_DRAIN_DELAY if stop == "ctrl_c_twice" else "2s"]
                    interrupted_in_terminal(entry, work, dict(env, GATEWAY_CONFIG=str(config_path)), base, client, (admin, client), stop)
                    checks.append(check)
            stage("cleanup")
    finally:
        # Also after a failure: nothing of the run stays on the host.
        for _ in range(10 if work is not None else 0):
            if not work.exists():
                break
            shutil.rmtree(work, ignore_errors=True)
            time.sleep(1)
    require(not work.exists(), "temporary files could not be removed")
    return {"check": "npx_installed_artifact", "result": "pass", "scope": "local installed tarball, not npm publication", "version": manifest["version"], "platform": info.get("platform"), "archive_sha256": hashlib.sha256(archive.read_bytes()).hexdigest(), "checks": checks, "owned_processes_and_temp_files_cleaned": True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", help="absolute path to the local package .tgz")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, lambda *_: (_ for _ in ()).throw(KeyboardInterrupt()))
    try:
        print(json.dumps(certify(args.archive), sort_keys=True))
        return 0
    except CertificationError as error:
        print(json.dumps({"check": "npx_installed_artifact", "result": "fail", "detail": str(error)}), file=sys.stderr)
        return 1
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.SubprocessError) as error:
        # Never print a command environment, a DSN, HTTP body or exception
        # detail: the stage and the exception's class say where it broke.
        print(json.dumps({"check": "npx_installed_artifact", "result": "fail", "detail": "installed artifact certification failed; no credentials or response bodies are emitted",
                          "stage": STAGE[0], "error_type": type(error).__name__}), file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print(json.dumps, file=sys.stderr)
        return 130


def _self_test():
    import sys
    import unittest

    module = sys.modules[__name__]

    class InstalledArtifactControls(unittest.TestCase):

        def test_requires_owned_loopback_database_without_leaking_input(self):
            cases = [
                {},
                {"GATEWAY_TEST_RUN_ID": "a" * 32},
                {"GATEWAY_TEST_RUN_ID": "a" * 32, "GATEWAY_TEST_DATABASE_URL": "postgres://PRIVATE@cloud.example:5432/db"},
                {"GATEWAY_TEST_RUN_ID": "a" * 32, "GATEWAY_TEST_DATABASE_URL": "postgres://PRIVATE@127.0.0.1:broken/db"},
                {"GATEWAY_TEST_RUN_ID": "shared", "GATEWAY_TEST_DATABASE_URL": "postgres://PRIVATE@127.0.0.1:5432/db"},
            ]
            for env in cases:
                with self.subTest(env=env), self.assertRaises(module.CertificationError) as failure:
                    module.owned_database(env)
                self.assertNotIn("PRIVATE", str(failure.exception))
            raw = "postgres://synthetic:synthetic@127.0.0.1:12345/owned"
            self.assertEqual(module.owned_database({"GATEWAY_TEST_RUN_ID": "a" * 32, "GATEWAY_TEST_DATABASE_URL": raw}), raw)

    suite = unittest.TestSuite([
        InstalledArtifactControls('test_requires_owned_loopback_database_without_leaking_input'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
