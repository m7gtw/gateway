"""Validate the local package offline with an owned disposable npm cache."""

import hashlib
import json
from pathlib import Path
import shutil
import os
import subprocess
import tempfile
import signal
import time

def verify_launcher():
    """An unset selection must reach the binary; explicit operator paths stay exact."""
    launcher = Path(__file__).resolve().parents[1] / "deploy/npx/bin/gateway.mjs"
    node = shutil.which("node")
    if not node:
        raise RuntimeError("node is required for the launcher regression")
    with tempfile.TemporaryDirectory(prefix="m7gtw-launcher-") as temporary:
        root = Path(temporary)
        (root / "bin").mkdir()
        (root / "binaries").mkdir()
        shutil.copyfile(launcher, root / "bin/gateway.mjs")
        shutil.copyfile(launcher.with_name("target.mjs"), root / "bin/target.mjs")
        module = (root / "bin/target.mjs").as_uri()
        mapping = json.loads(subprocess.check_output([node, "--input-type=module", "-e",
            f"import {{binaryName}} from {json.dumps(module)}; console.log(JSON.stringify(["
            "binaryName('darwin','x64'),binaryName('darwin','arm64'),"
            "binaryName('linux','x64'),binaryName('linux','arm64'),binaryName('win32','x64'),"
            "binaryName('win32','arm64'),binaryName('linux','riscv64'),binaryName('freebsd','x64')]));"], text=True))
        assert mapping == ["darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64.exe", None, None, None]
        selected_name = subprocess.check_output([node, "--input-type=module", "-e",
            f"import {{binaryName}} from {json.dumps(module)}; console.log(binaryName(process.platform,process.arch));"], text=True).strip()
        if selected_name == "null":
            raise RuntimeError("launcher execution regression needs a supported host")
        binary = root / "binaries" / selected_name
        binary.write_text(f"#!{node}\n" +
                          "console.log(JSON.stringify({config:process.env.GATEWAY_CONFIG??null,args:process.argv.slice(2)}));\n")
        binary.chmod(0o755)
        # A stale packaged companion must not silently become an explicit selection.
        (root / "config").mkdir()
        (root / "config/gateway.yaml").write_text("invalid: [")
        for selected in (None, "", "/operator/explicit config.yaml"):
            env = {"PATH": os.environ.get("PATH", "")}
            if selected is not None:
                env["GATEWAY_CONFIG"] = selected
            output = subprocess.check_output([node, str(root / "bin/gateway.mjs"), "validate", "path with spaces", "--literal=$value"],
                                             env=env, cwd=root, text=True, timeout=10)
            assert json.loads(output) == {"config": selected, "args": ["validate", "path with spaces", "--literal=$value"]}


        # Execute real Node child lifecycle, not an imitation of its exit events.
        for body, expected in [("process.exit(37);", 37),
                               ("process.kill(process.pid, 'SIGKILL');", 128 + signal.SIGKILL)]:
            binary.write_text(f"#!{node}\n" + body + "\n")
            outcome = subprocess.run([node, str(root / "bin/gateway.mjs")], env=env,
                                     cwd=root, capture_output=True, timeout=10)
            assert outcome.returncode == expected, (outcome.returncode, expected)
        verify_terminal_signals(node, root, binary, env)
        binary.unlink()
        missing = subprocess.run([node, str(root / "bin/gateway.mjs")], env=env,
                                 cwd=root, capture_output=True, text=True, timeout=10)
        assert missing.returncode == 1 and "not packaged" in missing.stderr


def verify_terminal_signals(node, root, binary, env):
    """Every stop reaches the gateway exactly once, from the launcher.

    The launcher runs as the session leader of a pseudo-terminal, so the
    kernel's line discipline sends ^C and ^\\ to its foreground process group,
    as a real terminal does. The fake gateway handles SIGINT and SIGTERM only,
    as the real one does, counts them and, once the check releases it, exits
    with 40 + INTs + 10 x TERMs. It must lead a process group of its own, so
    neither the terminal nor a group signal reaches it beside the launcher's
    forward: one delivery too many, or a SIGHUP forwarded as such (which
    would kill it), changes the launcher's status. As the real gateway, it
    drains (here: records it in a file and exits) when its parent lifeline
    ends, which is what saves it from a SIGKILL of the launcher's group."""
    release = root / "release"
    lifeline = root / "lifeline-ended"
    binary.write_text(f"#!{node}\n" +
        "const fs=require('fs');let ints=0,terms=0;\n"
        "process.on('SIGINT',()=>{ints++;console.log('int '+ints);});\n"
        "process.on('SIGTERM',()=>{terms++;console.log('term '+terms);});\n"
        f"setInterval(()=>{{if(fs.existsSync({json.dumps(str(release))}))process.exit(40+ints+10*terms);}},20);\n"
        "const fd=process.env.GATEWAY_PARENT_LIFELINE_FD;\n"
        "if(fd){const s=new (require('net').Socket)({fd:Number(fd),readable:true,writable:false});"
        f"s.on('end',()=>{{fs.writeFileSync({json.dumps(str(lifeline))},'');process.exit(0);}});s.resume();}}\n"
        "console.log('ready '+process.pid+' lifeline='+fd);\n")

    def press(keys):
        return lambda terminal, _launcher, _expect: os.write(terminal, keys)

    def send(number, group=False):
        return lambda _terminal, launcher, _expect: (os.killpg if group else os.kill)(launcher, number)

    def press_twice(terminal, _launcher, expect):
        # The launcher has no window of its own: the gateway decides what a
        # second interrupt means, so both must reach it.
        os.write(terminal, b"\x03")
        expect(b"int 1")
        os.write(terminal, b"\x03")

    for name, stop, marker, expected in [
        ("terminal Ctrl+C", press(b"\x03"), b"int 1", 41),
        ("second terminal Ctrl+C", press_twice, b"int 2", 42),
        ("SIGINT to the launcher alone", send(signal.SIGINT), b"int 1", 41),
        ("SIGTERM to the launcher alone", send(signal.SIGTERM), b"term 1", 50),
        ("SIGTERM to the launcher's process group", send(signal.SIGTERM, group=True), b"term 1", 50),
        ("SIGHUP to the launcher, forwarded as SIGTERM", send(signal.SIGHUP), b"term 1", 50),
        # Unhandled, as in the real gateway: the forwarded SIGQUIT ends it.
        ("terminal Ctrl+\\", press(b"\x1c"), None, 128 + signal.SIGQUIT),
        # Nothing can be forwarded (`timeout -k`, `kill -9 -PGID`, a test
        # runner's group kill): the lifeline's end must stop the gateway.
        ("SIGKILL to the launcher's process group", send(signal.SIGKILL, group=True), None, -signal.SIGKILL),
    ]:
        run_terminal_stop(node, root, env, release, lifeline, name, stop, marker, expected)


def gone(pid):
    """Whether pid has exited. An orphan is reaped by whoever adopted it; in
    a container this check may be PID 1 itself, so reap it here, and count a
    zombie as gone."""
    try:
        os.waitpid(pid, os.WNOHANG)
    except ChildProcessError:
        pass
    try:
        with open("/proc/%d/stat" % pid, "rb") as stat:
            if stat.read().rsplit(b")", 1)[1].split()[0] == b"Z":
                return True
    except (OSError, IndexError):
        pass
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    return False


def run_terminal_stop(node, root, env, release, lifeline, name, stop, marker, expected):
    import pty
    import re
    import select
    for stale in (release, lifeline):
        if stale.exists():
            stale.unlink()
    pid, terminal = pty.fork()
    if pid == 0:
        try:
            os.chdir(root)
            os.execve(node, [node, str(root / "bin/gateway.mjs")], env)
        finally:
            os._exit(127)
    seen = b""

    def read(deadline):
        nonlocal seen
        remaining = deadline - time.monotonic()
        assert remaining > 0, (name, "terminal output deadline", seen[-400:])
        if select.select([terminal], [], [], remaining)[0]:
            try:
                chunk = os.read(terminal, 4096)
            except OSError:  # EIO once every writer is gone (Linux)
                chunk = b""
            assert chunk, (name, "terminal closed", seen[-400:])
            seen += chunk

    def expect(wanted):
        deadline = time.monotonic() + 10
        while wanted not in seen:
            read(deadline)

    status = None
    gateway = None
    try:
        deadline = time.monotonic() + 10
        ready = rb"ready (\d+) lifeline=(\S*)\r?\n"
        while not re.search(ready, seen):
            read(deadline)
        gateway, descriptor = re.search(ready, seen).groups()
        gateway = int(gateway)
        assert descriptor == b"3", (name, "the launcher must name the gateway's lifeline", descriptor)
        assert os.getpgid(gateway) == gateway != os.getpgid(pid), (name, "the gateway must lead a process group of its own")
        stop(terminal, pid, expect)
        if marker is not None:
            expect(marker)
            # Room for a delivery too many to show before the release; the
            # passing outcome never depends on this pause.
            time.sleep(0.2)
            release.touch()
        deadline = time.monotonic() + 10
        while status is None and time.monotonic() < deadline:
            done, raw = os.waitpid(pid, os.WNOHANG)
            if done:
                status = os.waitstatus_to_exitcode(raw)
            else:
                time.sleep(0.02)
        assert status == expected, (name, "the launcher must exit with the gateway's status", status, expected, seen[-400:])
        if expected == -signal.SIGKILL:
            deadline = time.monotonic() + 10
            while not gone(gateway):
                assert time.monotonic() < deadline, (name, "the gateway outlived its killed launcher")
                time.sleep(0.02)
            assert lifeline.exists(), (name, "the gateway ended without seeing its lifeline end")
        else:
            assert not lifeline.exists(), (name, "the lifeline ended while the launcher was alive")
        for target in (pid, gateway):
            try:
                os.killpg(target, 0)
                raise AssertionError((name, "a process outlived the launcher", target))
            except ProcessLookupError:
                pass
    finally:
        if status is None:
            for target in (pid, gateway):
                try:
                    if target is not None:
                        os.killpg(target, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    # macOS answers EPERM for a group left with only zombies.
                    pass
            os.waitpid(pid, 0)
        os.close(terminal)


def validate_archive(archive):
    archive = str(Path(archive).resolve(strict=True))
    env = {"PATH": os.environ.get("PATH", "")}
    env.update({
        "GATEWAY_UI_ADMIN_SHA256": hashlib.sha256(b"admin-test").hexdigest(),
        "GATEWAY_UI_VIEWER_SHA256": hashlib.sha256(b"viewer-test").hexdigest(),
        "GATEWAY_CLIENT_KEY_SHA256": hashlib.sha256(b"client-test").hexdigest(),
        "GATEWAY_UI_SESSION_KEY": "test-session-key-with-at-least-32-characters",
        "GATEWAY_PROVIDER_ENCRYPTION_KEY": "ab" * 32,
        "GATEWAY_DATABASE_URL": "postgres://gateway:test@localhost:5432/gateway?sslmode=disable",
        "OPENAI_API_KEY": "test-provider-key",
    })
    with tempfile.TemporaryDirectory(prefix="m7gtw-package-cache-") as cache:
        env["npm_config_cache"] = cache
        env["HOME"] = cache
        env["npm_config_userconfig"] = str(Path(cache) / "empty-npmrc")
        Path(env["npm_config_userconfig"]).write_text("")
        env["npm_config_ignore_scripts"] = "true"
        subprocess.run([
            "npm", "exec", "--offline", "--yes", "--package",
            archive, "--", "m7gtw", "validate"
        ], check=True, env=env, cwd=cache, timeout=60)


if __name__ == "__main__":
    import sys
    if sys.argv[1:] == ["--check-launcher"]:
        verify_launcher()
        raise SystemExit(0)
    if len(sys.argv) != 2:
        raise SystemExit("usage: verify_npx_package.py local-package.tgz")
    verify_launcher()
    validate_archive(sys.argv[1])
