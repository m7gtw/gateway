"""Hermetic controls for the installed NPX artifact verifier."""
import importlib.util
import json
import os
import signal
import time
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import URLError

PATH = Path(__file__).with_name("certify-npx.py")
SPEC = importlib.util.spec_from_file_location("certify_npx", PATH)
module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(module)


class InstalledArtifactControls(unittest.TestCase):
    def test_windows_native_processes_are_scoped_to_the_install_by_absolute_powershell(self):
        # The certifier's PATH lacks the PowerShell directory, and
        # a host-wide image-name match would report or stop another gateway.
        calls = []

        def run(args, **_kwargs):
            calls.append(args)
            return subprocess.CompletedProcess(args, 0, stdout="4242\r\nnoise\r\n", stderr="")

        with patch.object(module, "WINDOWS", True), patch.object(module, "INSTALL", [Path(r"C:\run\it's\installed")]), \
                patch.dict(os.environ, {"SystemRoot": r"C:\Windows"}), patch.object(module.subprocess, "run", run):
            self.assertEqual(module.native_pids(), ["4242"])
            self.assertTrue(module.native_alive(None))
            module.kill_all(type("Launcher", (), {"pid": 7})(), native=True)
        self.assertEqual(calls[0][0], os.path.join(r"C:\Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe"))
        self.assertIn("it''s\\installed", calls[0][-1].replace("\\\\", "\\"))
        self.assertIn("windows-amd64.exe", calls[0][-1])
        self.assertNotIn("/IM", [part for call in calls for part in call])
        self.assertIn(["taskkill", "/F", "/PID", "4242"], calls)
        with patch.object(module, "INSTALL", [None]), patch.object(module.subprocess, "run", run):
            calls.clear()
            self.assertEqual(module.native_pids(), [])
            self.assertEqual(calls, [])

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

    def test_child_does_not_inherit_owner_credentials_or_npm_configuration(self):
        with tempfile.TemporaryDirectory() as temporary, patch.dict(os.environ, {"OPENAI_API_KEY": "PRIVATE_OWNER_KEY", "GATEWAY_CONFIG": "PRIVATE_PATH", "NPM_CONFIG_USERCONFIG": "PRIVATE_NPM", "HTTPS_PROXY": "PRIVATE_PROXY", "NODE_OPTIONS": "--require PRIVATE_MODULE"}, clear=True):
            env, admin, client = module.child_environment(Path(temporary), "postgres://fixture")
            self.assertFalse(any("PRIVATE" in value for value in env.values()))
            self.assertNotIn("GATEWAY_CONFIG", env)
            self.assertNotIn("NODE_OPTIONS", env)
            self.assertNotEqual(admin, client)
            self.assertEqual(Path(env["npm_config_userconfig"]).read_text(), "")
            self.assertEqual(env["npm_config_offline"], "true")
            self.assertEqual(env["npm_config_ignore_scripts"], "true")

    def test_command_status_is_preserved_but_private_output_is_not_error_detail(self):
        with tempfile.TemporaryDirectory() as temporary:
            args = [sys.executable, "-c", "print('PRIVATE_OUTPUT');raise SystemExit(7)"]
            result = module.command(args, cwd=temporary, env={}, expected=7)
            self.assertIn(b"PRIVATE_OUTPUT", result)
            with self.assertRaises(module.CertificationError) as failure:
                module.command(args, cwd=temporary, env={})
            self.assertNotIn("PRIVATE", str(failure.exception))
            # The step and both statuses are named, so a failure is diagnosable.
            self.assertIn(f"{Path(sys.executable).name}: 7, expected 0", str(failure.exception))

    def test_command_timeout_is_bounded_and_reaps_its_process(self):
        with tempfile.TemporaryDirectory() as temporary:
            with self.assertRaisesRegex(module.CertificationError, "bounded artifact command failed"):
                module.command([sys.executable, "-c", "import time;time.sleep(60)"], cwd=temporary, env={}, timeout=0.05)

    def test_successful_wrapper_exit_cannot_hide_a_surviving_native_child(self):
        with tempfile.TemporaryDirectory() as temporary:
            work = Path(temporary)
            ready = work / "native-ready"
            launcher = work / "broken-launcher"
            child = "import signal; print('ready',flush=True); signal.pause()"
            launcher.write_text(
                "#!" + sys.executable + "\n"
                "import signal,subprocess,sys\nfrom pathlib import Path\n"
                "signal.signal(signal.SIGTERM,lambda *_:sys.exit(0))\n"
                "child=subprocess.Popen([sys.executable,'-c'," + repr(child) + "],stdout=subprocess.PIPE)\n"
                "assert child.stdout.readline()==b'ready\\n'\n"
                "Path(" + repr(str(ready)) + ").write_text(str(child.pid))\n"
                "while True: signal.pause()\n"
            )
            launcher.chmod(0o755)
            def readiness(*_args, **_kwargs):
                # The child's pipe handshake is the synchronization point;
                # no elapsed time decides which process received TERM.
                if not ready.exists():
                    raise URLError("controlled fixture not ready")
                return 200, {}, b""
            native_pid = None
            try:
                with patch.object(module, "request", readiness):
                    with self.assertRaisesRegex(module.CertificationError, "surviving native process group"):
                        with module.running(launcher, work, {}, "http://127.0.0.1", 1):
                            native_pid = int(ready.read_text())
                            os.kill(native_pid, 0)
                self.assertIsNotNone(native_pid)
            finally:
                if native_pid is None and ready.exists():
                    native_pid = int(ready.read_text())
                if native_pid is not None:
                    try:
                        os.kill(native_pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass

    def test_a_detached_native_child_that_outlives_the_launcher_is_found(self):
        # The gateway no longer shares the launcher's process group, so
        # an empty launcher group proves nothing; the native process recorded
        # at readiness must still be found after the launcher exits.
        with tempfile.TemporaryDirectory() as temporary:
            work = Path(temporary)
            ready = work / "native-ready"
            launcher = work / "detaching-launcher"
            child = "import signal; print('ready',flush=True); signal.pause()"
            launcher.write_text(
                "#!" + sys.executable + "\n"
                "import signal,subprocess,sys\nfrom pathlib import Path\n"
                "signal.signal(signal.SIGTERM,lambda *_:sys.exit(0))\n"
                "child=subprocess.Popen([sys.executable,'-c'," + repr(child) + "],stdout=subprocess.PIPE,start_new_session=True)\n"
                "assert child.stdout.readline()==b'ready\\n'\n"
                "Path(" + repr(str(ready)) + ").write_text(str(child.pid))\n"
                "while True: signal.pause()\n"
            )
            launcher.chmod(0o755)

            def readiness(*_args, **_kwargs):
                if not ready.exists():
                    raise URLError("controlled fixture not ready")
                return 200, {}, b""
            native_pid = None
            try:
                with patch.object(module, "request", readiness):
                    with self.assertRaisesRegex(module.CertificationError, "surviving native process group"):
                        with module.running(launcher, work, {}, "http://127.0.0.1", 1):
                            native_pid = int(ready.read_text())
                            self.assertIn(native_pid, module.descendants(os.getpid()))
                self.assertIsNotNone(native_pid)
                # running() killed the survivor it found, group and all.
                for _ in range(200):
                    if not module.alive(native_pid):
                        break
                    time.sleep(0.01)
                self.assertFalse(module.alive(native_pid))
            finally:
                if native_pid is None and ready.exists():
                    native_pid = int(ready.read_text())
                if native_pid is not None:
                    try:
                        os.kill(native_pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass

    def terminal_fixture(self, work, forwards_twice):
        """A fake launcher on a pseudo-terminal and its fake gateway.

        As the real launcher, it starts the gateway in a session of its own
        and forwards each stop once (SIGHUP as SIGTERM); with forwards_twice
        it sends a second copy once the drain started, which the fake gateway,
        like the gateway before its repeated-signal window, dies of. It holds
        the write end of a lifeline whose end drains the fake gateway, as the
        real pair does. Files are the synchronization points: no elapsed time
        decides the outcome."""
        started, draining, served, forwarded = (work / name for name in ("started", "draining", "served", "forwarded"))
        gateway = work / "gateway.py"
        gateway.write_text(
            "import os,signal,sys,time\n"
            "def drain(*_):\n"
            "    signal.signal(signal.SIGINT, signal.SIG_DFL)\n"
            "    signal.signal(signal.SIGTERM, signal.SIG_DFL)\n"
            "    try:\n"
            "        print('{\"msg\":\"gateway draining\"}', flush=True)\n"
            "    except OSError:  # a terminal hung up with its session leader\n"
            "        pass\n"
            "    open(" + repr(str(draining)) + ", 'w').close()\n"
            "signal.signal(signal.SIGINT, drain)\n"
            "signal.signal(signal.SIGTERM, drain)\n"
            "def lifeline(fd):\n"
            "    while os.read(fd, 4096): pass\n"
            "    os.kill(os.getpid(), signal.SIGTERM)  # handlers run on the main thread\n"
            "import threading\n"
            "threading.Thread(target=lifeline, args=(int(os.environ['GATEWAY_PARENT_LIFELINE_FD']),), daemon=True).start()\n"
            "open(" + repr(str(started)) + ", 'w').close()\n"
            "while not os.path.exists(" + repr(str(served)) + "): time.sleep(0.01)\n"
            "sys.exit(0)\n")
        launcher = work / "launcher"
        again = ("    while not os.path.exists(" + repr(str(draining)) + "): time.sleep(0.01)\n"
                 "    child.send_signal(sent)\n"
                 "    open(" + repr(str(forwarded)) + ", 'w').close()\n") if forwards_twice else ""
        launcher.write_text(
            "#!" + sys.executable + "\n"
            "import os,signal,subprocess,sys,time\n"
            "end,keep=os.pipe()\n"
            "child=subprocess.Popen([sys.executable," + repr(str(gateway)) + "],start_new_session=True,pass_fds=(end,),"
            "env=dict(os.environ,GATEWAY_PARENT_LIFELINE_FD=str(end)))\n"
            "os.close(end)\n"
            "def forward(number, _frame):\n"
            "    sent = signal.SIGTERM if number == signal.SIGHUP else number\n"
            "    child.send_signal(sent)\n"
            + again +
            "for number in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):\n"
            "    signal.signal(number, forward)\n"
            "code=child.wait()\n"
            "sys.exit(code if code >= 0 else 128 - code)\n")
        launcher.chmod(0o755)

        def request(_base, path, **_kwargs):
            # With a double-forwarding launcher the drain is observed only
            # once the second copy was sent, so the fake gateway cannot finish
            # first.
            if not started.exists():
                raise URLError("controlled fixture not ready")
            if path == "/health/ready":
                if not draining.exists() or (forwards_twice and not forwarded.exists()):
                    return 200, {}, b""
                return 503, {}, b""
            if draining.exists():
                served.touch()
            return 200, {}, b""
        return launcher, request

    def test_terminal_stops_pass_when_the_gateway_gets_each_once(self):
        # group_sigkill: the fake launcher holds the lifeline as the real one
        # does, so its fake gateway drains when the kernel closes it.
        for stop in ("ctrl_c", "launcher_sigint", "launcher_sigterm", "launcher_sighup", "group_sigkill"):
            with self.subTest(stop=stop), tempfile.TemporaryDirectory() as temporary:
                work = Path(temporary)
                launcher, request = self.terminal_fixture(work, forwards_twice=False)
                with patch.object(module, "request", request):
                    module.interrupted_in_terminal([str(launcher)], work, {"PATH": os.environ.get("PATH", "")}, "http://127.0.0.1", "client", stop=stop)

    def test_terminal_ctrl_c_fails_when_the_gateway_dies_of_a_second_copy(self):
        with tempfile.TemporaryDirectory() as temporary:
            work = Path(temporary)
            launcher, request = self.terminal_fixture(work, forwards_twice=True)
            with patch.object(module, "request", request), \
                    self.assertRaisesRegex(module.CertificationError, "did not exit cleanly after a terminal stop \\(ctrl_c\\)"):
                module.interrupted_in_terminal([str(launcher)], work, {"PATH": os.environ.get("PATH", "")}, "http://127.0.0.1", "client")

    def test_every_terminal_stop_is_a_named_check(self):
        self.assertEqual(set(module.TERMINAL_STOPS.values()), {"ctrl_c", "launcher_sigint", "launcher_sigterm", "group_sigterm", "launcher_sighup", "ctrl_c_twice", "group_sigkill"})
        self.assertGreater(module.SECOND_PRESS_AFTER, 1.0)  # beyond the gateway's repeatedSignalWindow
        # The forced check's drain outlasts the second press by seconds.
        self.assertGreaterEqual(float(module.FORCED_DRAIN_DELAY.rstrip("s")) - module.SECOND_PRESS_AFTER, 2.0)
        with self.assertRaisesRegex(module.CertificationError, "unknown terminal stop"):
            module.interrupted_in_terminal(["/nonexistent"], Path("."), {}, "http://127.0.0.1", "client", stop="kill")

    def test_missing_runner_cli_reports_sanitized_failure_without_installing(self):
        result = subprocess.run([sys.executable, str(PATH), "/PRIVATE_PATH/package.tgz"], capture_output=True, env={"GATEWAY_TEST_DATABASE_URL": "PRIVATE_DATABASE"}, timeout=5)
        self.assertEqual(result.returncode, 1)
        receipt = json.loads(result.stderr)
        self.assertEqual(receipt["result"], "fail")
        self.assertNotIn("PRIVATE", result.stderr.decode())
        self.assertEqual(result.stdout, b"")


if __name__ == "__main__":
    unittest.main()
