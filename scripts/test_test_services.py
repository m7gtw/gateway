"""Deterministic ownership/failure regressions; real isolation is exercised separately."""

from contextlib import contextmanager, redirect_stderr
import importlib.util
import io
import json
import os
import re
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

import test_services as services
import test_process as processes
import verify_npx_package as npx_package

spec = importlib.util.spec_from_file_location("fixture_cli", Path(__file__).with_name("with-test-services.py"))
cli = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cli)
preview_spec = importlib.util.spec_from_file_location("preview_cli", Path(__file__).with_name("with-console-preview.py"))
preview = importlib.util.module_from_spec(preview_spec)
preview_spec.loader.exec_module(preview)
RUN = "1" * 32


class GateEntrypointTests(unittest.TestCase):
    def invoke_entrypoint(self, arguments, child_exit="0"):
        with tempfile.TemporaryDirectory(prefix="m7gtw-entrypoint-test-") as folder:
            directory = Path(folder)
            record = directory / "argv.json"
            # The runner's view: the entry point names uname and the harness
            # by absolute path; a copy of it, next to the real scripts' names,
            # points them at a Linux uname and a marker.
            (directory / "uname").write_text("#!/bin/sh\necho Linux\n")
            (directory / "uname").chmod(0o755)
            (directory / "marker").touch()
            entry = directory / "root/scripts/quality-gate.sh"
            entry.parent.mkdir(parents=True)
            entry.write_text((services.ROOT / "scripts/quality-gate.sh").read_text(encoding="utf-8")
                             .replace("/usr/bin/uname", str(directory / "uname"))
                             .replace("/harness/runner.sh", str(directory / "marker")), encoding="utf-8")
            shim = directory / "python3"
            shim.write_text(
                "#!" + sys.executable + "\n"
                "import json, os, signal, sys\n"
                "with open(os.environ['GATE_ENTRYPOINT_RECORD'], 'a') as target:\n"
                "    json.dump(sys.argv[1:], target)\n"
                "    target.write('\\n')\n"
                "status = os.environ.get('GATE_ENTRYPOINT_EXIT', '0')\n"
                "if status == 'term':\n"
                "    os.kill(os.getpid(), signal.SIGTERM)\n"
                "sys.exit(int(status))\n"
            )
            shim.chmod(0o700)
            # The public gate exports GATEWAY_GATE_PROFILE=public to every
            # test it runs; setting it here proves no other mode inherits the
            # public budget from it.
            env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ.get("PATH", ""),
                       GATE_ENTRYPOINT_RECORD=str(record), GATE_ENTRYPOINT_EXIT=child_exit,
                       GATEWAY_GATE_PROFILE="public",
                       # The isolated runner's marks: on the host the entry
                       # point starts the runner instead (AGENTS.md rule 16).
                       CI_SANDBOX="1")
            result = subprocess.run(
                ["sh", str(entry), *arguments],
                cwd=directory, env=env, text=True, capture_output=True, timeout=10,
            )
            forwarded = None
            if record.exists():
                invocations = record.read_text().splitlines()
                self.assertEqual(len(invocations), 1, "entrypoint retried its child")
                # The copy's root stands for the repository's.
                forwarded = [arg.replace(str(directory / "root"), str(services.ROOT))
                             for arg in json.loads(invocations[0])]
        self.assertFalse(directory.exists())
        return result, forwarded

    def test_supported_profiles_forward_finite_aggregate_budget_and_exact_worker(self):
        for arguments, mode, budget in (([], "fast", "1800"), (["fast"], "fast", "1800"),
                                        (["full"], "full", "14400"), (["release"], "release", "14400"),
                                        (["changed"], "changed", "1800"), (["public"], "fast", "4800")):
            with self.subTest(mode=mode, arguments=arguments):
                result, forwarded = self.invoke_entrypoint(arguments)
                self.assertEqual(result.returncode, 0)
                # fast and changed ask the runner to raise the floor to what
                # earlier runs took; the public, full and release budgets are fixed.
                estimated = ["--budget-from-records"] if arguments in ([], ["fast"], ["changed"]) else []
                self.assertEqual(forwarded, [
                    str(services.ROOT / "scripts/with-test-services.py"), "--gate-mode", mode,
                    "--command-timeout-seconds", budget, *estimated, "--", "sh",
                    str(services.ROOT / "scripts/quality-gate-checks.sh"), mode,
                ])
                self.assertTrue(1 <= int(budget) <= 86400)

    def test_an_inherited_stage_set_is_refused_outside_ci(self):
        """Left in a shell, it would make every gate run one stage and print
        passed."""
        with patch.dict(os.environ, {"GATEWAY_GATE_STAGES": "static"}):
            os.environ.pop("CI", None)
            result, forwarded = self.invoke_entrypoint(["fast"])
            self.assertEqual(result.returncode, 2)
            self.assertIsNone(forwarded)
            self.assertIn("would run only part of itself", result.stderr)
            # A CI job sets it on purpose.
            with patch.dict(os.environ, {"CI": "true"}):
                result, forwarded = self.invoke_entrypoint(["public"])
                self.assertEqual(result.returncode, 0)
                self.assertIsNotNone(forwarded)

    def test_invalid_mode_or_extra_arguments_never_start_the_runner(self):
        for arguments in (["unknown"], ["full", "extra"], ["full", "--command-timeout-seconds", "0"]):
            with self.subTest(arguments=arguments):
                result, forwarded = self.invoke_entrypoint(arguments)
                self.assertEqual(result.returncode, 2)
                self.assertIsNone(forwarded)
                self.assertIn("usage:", result.stderr)

    def test_exec_preserves_failure_and_term_without_retry(self):
        for status, expected in (("17", 17), ("term", -signal.SIGTERM)):
            with self.subTest(status=status):
                result, forwarded = self.invoke_entrypoint(["full"], status)
                self.assertEqual(result.returncode, expected)
                self.assertIsNotNone(forwarded)

    def test_generic_runner_default_and_explicit_override_keep_shutdown_contract(self):
        for arguments, expected in (([], 1800), (["--command-timeout-seconds", "37"], 37)):
            fixture = Mock()
            fixture.start.return_value = {}
            docker = Mock(context="unit-local", daemon_id="unit-daemon")

            def child(command, env, timeout, grace, *_):
                self.assertEqual(command, ["unit-command"])
                self.assertEqual(timeout, expected)
                self.assertEqual(grace, 30)
                self.assertEqual(env[processes.PARENT_SHUTDOWN_BUDGET], "30")
                return 0

            with tempfile.TemporaryDirectory() as folder, patch.dict(os.environ, {}, clear=True), \
                    patch.object(cli, "ROOT", Path(folder)), patch.object(cli, "LocalDocker", return_value=docker), \
                    patch.object(cli, "TestServices", return_value=fixture), patch.object(cli, "run_child", side_effect=child):
                self.assertEqual(cli.main([*arguments, "--", "unit-command"]), 0)
            fixture.cleanup.assert_called_once_with()


class TeardownTests(unittest.TestCase):
    """A teardown Docker did not answer in time (a loaded machine) is tried
    again; when it still fails, the command's pass is kept apart from the
    cleanup that is owed, and the next run finishes the cleanup."""

    def run_main(self, cleanup, child=0, arguments=(), cancel=None):
        fixture = Mock()
        fixture.start.return_value = {}
        fixture.cleanup.side_effect = cleanup
        fixture.docker = Mock(context="unit-local", daemon_id="unit-daemon")
        self.fixture = fixture
        self.pending = Path(tempfile.mkdtemp(prefix="pending-"))
        self.addCleanup(__import__("shutil").rmtree, self.pending, ignore_errors=True)
        log = io.StringIO()
        pauses = []

        def run_child(command, env, timeout, grace, cancellation=None, on_exit=None):
            if cancel is not None:
                cancellation.request(cancel, None)
            return child

        keep = {cli.OWED_FILE_ENV: os.environ[cli.OWED_FILE_ENV]} if cli.OWED_FILE_ENV in os.environ else {}
        with tempfile.TemporaryDirectory() as folder, patch.dict(os.environ, {cli.PENDING_ENV: str(self.pending), **keep}, clear=True), \
                patch.object(cli, "ROOT", Path(folder)), patch.object(cli, "LocalDocker", return_value=fixture.docker), \
                patch.object(cli, "TestServices", return_value=fixture), patch.object(cli, "run_child", side_effect=run_child), \
                patch.object(cli.time, "sleep", side_effect=pauses.append), redirect_stderr(log):
            status = cli.main([*arguments, "--", "unit-command"])
        events = [json.loads(line) for line in log.getvalue().splitlines() if line.startswith("{")]
        return status, events, pauses

    def test_a_teardown_that_answers_on_a_later_attempt_is_not_a_failure(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        status, events, pauses = self.run_main([slow, slow, None])
        self.assertEqual(status, 0)
        self.assertEqual(self.fixture.cleanup.call_count, 3)
        self.assertEqual(pauses, list(cli.CLEANUP_BACKOFF))
        names = [event["event"] for event in events]
        self.assertEqual(names.count("test_cleanup_retry"), 2)
        self.assertIn("test_cleanup_recovered", names)
        self.assertNotIn("test_cleanup_failed", names)
        self.assertEqual(list(self.pending.iterdir()), [])

    def test_a_passed_command_is_reported_apart_from_the_cleanup_it_is_owed(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        status, events, _ = self.run_main([slow, slow, slow])
        self.assertEqual(status, cli.CLEANUP_OWED)
        self.assertNotIn(status, (0, 1))
        failed = next(event for event in events if event["event"] == "test_cleanup_failed")
        self.assertEqual(failed["command"], "passed")
        self.assertIn("--cleanup-run", failed["recovery"])
        owed = [json.loads(path.read_text()) for path in self.pending.iterdir()]
        self.assertEqual(len(owed), 1)
        self.assertEqual(owed[0]["run_id"], failed["run_id"])
        self.assertEqual((owed[0]["docker_context"], owed[0]["daemon_id"]), ("unit-local", "unit-daemon"))

    def test_a_failed_command_keeps_its_own_status(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        status, events, _ = self.run_main([slow, slow, slow], child=17)
        self.assertEqual(status, 17)
        failed = next(event for event in events if event["event"] == "test_cleanup_failed")
        self.assertEqual(failed["command"], "did not pass")

    def test_a_cancelled_run_gets_one_attempt(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        status, events, pauses = self.run_main([slow, slow, slow], cancel=signal.SIGTERM)
        self.assertEqual(status, 128 + signal.SIGTERM)
        self.assertEqual(self.fixture.cleanup.call_count, 1)
        self.assertEqual(pauses, [])

    def pending_run(self, cleanup, daemon="unit-daemon"):
        directory = Path(tempfile.mkdtemp(prefix="pending-"))
        self.addCleanup(__import__("shutil").rmtree, directory, ignore_errors=True)
        (directory / (RUN + ".json")).write_text(json.dumps({"run_id": RUN, "docker_context": "unit-local", "daemon_id": "unit-daemon"}))
        fixture = Mock()
        fixture.cleanup.side_effect = cleanup
        log = io.StringIO()
        with patch.object(cli, "LocalDocker", return_value=Mock(context="unit-local", daemon_id=daemon)) as docker, \
                patch.object(cli, "TestServices", return_value=fixture) as made, patch.object(cli.time, "sleep"), redirect_stderr(log):
            status = cli.retry_pending(directory, 15)
        return status, directory, fixture, made, [json.loads(line) for line in log.getvalue().splitlines()]

    def test_the_next_run_finishes_an_owed_cleanup_and_only_that(self):
        status, directory, fixture, made, events = self.pending_run([None])
        self.assertEqual(status, 0)
        self.assertEqual(list(directory.iterdir()), [])
        self.assertEqual(made.call_args.args[1], RUN)
        self.assertTrue(fixture.may_have_resources)
        self.assertEqual(events[-1]["event"], "test_cleanup_pending_done")
        # Nothing owed: nothing to do, and no Docker needed.
        with patch.object(cli, "LocalDocker", side_effect=AssertionError("Docker asked for")):
            self.assertEqual(cli.retry_pending(directory, 15), 0)
            self.assertEqual(cli.retry_pending(directory / "absent", 15), 0)

    def test_an_owed_cleanup_that_still_fails_stays_owed(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        status, directory, _, _, events = self.pending_run([slow, slow, slow])
        self.assertEqual(status, 1)
        self.assertEqual(len(list(directory.iterdir())), 1)
        self.assertIn("--cleanup-run " + RUN, events[-1]["recovery"])
        # Another daemon never receives the removal, and a record that can
        # never be settled (the daemon was reset) is dropped, said out loud,
        # instead of blocking every gate from then on.
        status, directory, fixture, _, events = self.pending_run([None], daemon="another-daemon")
        self.assertEqual(status, 0)
        fixture.cleanup.assert_not_called()
        self.assertEqual(events[-1]["event"], "test_cleanup_pending_dropped")
        self.assertEqual((events[-1]["recorded_daemon_id"], events[-1]["daemon_id"]), ("unit-daemon", "another-daemon"))
        self.assertEqual(list(directory.iterdir()), [])

    def test_the_owed_record_lives_with_the_gate_records(self):
        """In the clean-Linux container and in a pull request's CI the pass
        is kept in a volume or a cache: the cleanup owed must be kept there
        too, not in a clone that is thrown away."""
        self.assertEqual(cli.pending_directory({"GATEWAY_GATE_RECORDS": "/records"}), Path("/records/pending-cleanups"))
        self.assertEqual(cli.pending_directory({"GATEWAY_GATE_RECORDS": "/records", cli.PENDING_ENV: "/owed"}), Path("/owed"))
        self.assertTrue(str(cli.pending_directory({})).endswith("m7gtw-gate-records/pending-cleanups"))

    def test_the_marker_is_written_only_for_a_pass_with_its_cleanup_owed(self):
        slow = services.FixtureError("Docker command unavailable or timed out")
        marker = Path(tempfile.mkdtemp(prefix="owed-")) / "cleanup-owed"
        self.addCleanup(__import__("shutil").rmtree, marker.parent, ignore_errors=True)
        with patch.dict(os.environ, {cli.OWED_FILE_ENV: str(marker)}):
            self.run_marked = True
            status, _, _ = self.run_main([slow, slow, slow], child=75)
            self.assertEqual(status, 75)  # the command's own exit status
            self.assertFalse(marker.exists())
            status, _, _ = self.run_main([slow, slow, slow])
            self.assertEqual(status, cli.CLEANUP_OWED)
            self.assertTrue(marker.is_file())


class StubPreview:
    clean = True

    def __init__(self, binary, directory, cancellation, **_):
        self.binary = binary
        self.directory = Path(directory)
        self.cancellation = cancellation

    def __enter__(self):
        return self

    def __exit__(self, *_):
        pass

    def start(self):
        return dict(os.environ, CONSOLE_PREVIEW_BINARY=self.binary,
                    CONSOLE_PREVIEW_STATE_FILE=str(self.directory / "state.json"),
                    PLAYWRIGHT_TEST_BASE_URL="http://127.0.0.1:12345")

    def check(self):
        self.cancellation.check()


class PreviewWrapperTests(unittest.TestCase):
    def setUp(self):
        # These cases drive the wrapper's process control with stubs; the
        # bundle freshness guard has its own tests (test_console_preview.py)
        # and must not make them depend on a built web/dist in the checkout.
        fresh = patch.object(preview, "stale_build_input", return_value="")
        fresh.start()
        self.addCleanup(fresh.stop)

    def test_stale_bundle_is_refused_before_build_or_private_resources(self):
        with patch.dict(os.environ, {}, clear=True), patch.object(preview, "stale_build_input", return_value="web/dist is missing"), patch.object(preview.os, "chdir"), patch.object(preview, "run_owned") as run, patch.object(preview.tempfile, "TemporaryDirectory") as temporary, redirect_stderr(io.StringIO()) as err:
            self.assertEqual(preview.main(["--", "playwright", "test"]), 1)
            run.assert_not_called()
            temporary.assert_not_called()
        self.assertIn("web/dist is missing", err.getvalue())

    def test_incompatible_parent_budget_is_rejected_before_build_or_private_resources(self):
        with patch.dict(os.environ, {processes.PARENT_SHUTDOWN_BUDGET: "5"}, clear=True), patch.object(preview, "run_owned") as run, patch.object(preview.tempfile, "TemporaryDirectory") as temporary, redirect_stderr(io.StringIO()):
            self.assertEqual(preview.main(["--", "playwright", "test"]), 1)
            run.assert_not_called()
            temporary.assert_not_called()

    def test_temp_cleanup_failure_preserves_an_observed_command_failure(self):
        real_temporary = tempfile.TemporaryDirectory

        class FailAfterCleanup:
            def __init__(self, **_):
                pass

            def __enter__(self):
                self.owned = real_temporary(prefix="m7gtw-cleanup-test-")
                return self.owned.__enter__()

            def __exit__(self, *args):
                self.owned.__exit__(*args)
                raise OSError("controlled cleanup failure after removal")

        for command_status in (0, 17):
            def invoke(command, **_):
                return subprocess.CompletedProcess(command, 0 if command[0] == "go" else command_status)
            with self.subTest(command_status=command_status), patch.object(preview.os, "chdir"), patch.object(preview.tempfile, "TemporaryDirectory", FailAfterCleanup), patch.object(preview, "PreviewProcess", StubPreview), patch.object(preview, "run_owned", side_effect=invoke), redirect_stderr(io.StringIO()):
                self.assertEqual(preview.main(["--", "playwright", "test"]), command_status or 1)

    def test_framework_zero_never_hides_server_or_cleanup_failure(self):
        class BadExit(StubPreview):
            clean = False

        class Gone(StubPreview):
            def check(self):
                raise preview.PreviewError("preview stopped unexpectedly")

        class BadCleanup(StubPreview):
            def __exit__(self, *_):
                raise OSError("synthetic cleanup failure")

        for server, expected in ((StubPreview, 0), (BadExit, 1), (Gone, 1), (BadCleanup, 1)):
            with self.subTest(server=server.__name__):
                directories = []

                def invoke(command, **options):
                    if command[0] == "go":
                        Path(command[3]).write_text("synthetic executable")
                        directories.append(Path(command[3]).parent)
                    return subprocess.CompletedProcess(command, 0)

                with patch.object(preview.os, "chdir"), patch.object(preview, "PreviewProcess", server), patch.object(preview, "run_owned", side_effect=invoke), redirect_stderr(io.StringIO()):
                    self.assertEqual(preview.main(["--", "playwright", "test"]), expected)
                self.assertTrue(all(not folder.exists() for folder in directories))

    def test_owned_binary_command_forwarding_cleanup_and_failure_status(self):
        calls = []

        def invoke(command, **options):
            calls.append((command, options))
            if command[0] == "go":
                Path(command[3]).write_text("synthetic executable")
                return subprocess.CompletedProcess(command, 0)
            self.assertEqual(command, ["playwright", "test", "filters.spec.mjs"])
            self.assertTrue(Path(options["env"]["CONSOLE_PREVIEW_BINARY"]).is_file())
            return subprocess.CompletedProcess(command, 17)

        with patch.object(preview.os, "chdir"), patch.object(preview, "PreviewProcess", StubPreview), patch.object(preview, "run_owned", side_effect=invoke):
            self.assertEqual(preview.main(["--", "playwright", "test", "filters.spec.mjs"]), 17)
        self.assertFalse(Path(calls[0][0][3]).parent.exists())
        self.assertIs(calls[0][1]["cancellation"], calls[1][1]["cancellation"].cancellation)

    def test_build_failure_never_starts_browser_and_preserves_signal(self):
        with patch.object(preview.os, "chdir"), patch.object(preview, "run_owned", return_value=subprocess.CompletedProcess([], -15)) as run:
            self.assertEqual(preview.main(["--", "playwright", "test"]), 143)
        self.assertEqual(run.call_count, 1)

    def test_cancellation_cleans_temporary_binary(self):
        paths = []

        def interrupted(command, **options):
            paths.append(Path(command[3]).parent)
            raise processes.RunCancelled(2)

        with patch.object(preview.os, "chdir"), patch.object(preview, "run_owned", side_effect=interrupted):
            self.assertEqual(preview.main(["--", "playwright", "test"]), 130)
        self.assertFalse(paths[0].exists())


class PackageCacheTests(unittest.TestCase):
    def test_each_validation_cache_is_owned_and_removed_on_success_and_failure(self):
        caches = []
        # validate_archive resolves the archive strictly, so it must exist.
        directory = tempfile.TemporaryDirectory(prefix="m7gtw-archive-test-")
        self.addCleanup(directory.cleanup)
        archive = Path(directory.name) / "local-archive.tgz"
        archive.write_bytes(b"synthetic archive")

        def npm(command, *, check, env, cwd, timeout):
            self.assertIn("--offline", command)
            self.assertEqual(command[command.index("--package") + 1], str(archive.resolve()))
            self.assertTrue(check)
            self.assertGreater(timeout, 0)
            cache = Path(env["npm_config_cache"])
            # npm runs inside the owned cache, never the checkout.
            self.assertEqual(Path(cwd), cache)
            caches.append(cache)
            self.assertTrue(cache.is_dir())
            (cache / "synthetic-entry").write_text("test")
            if len(caches) == 2:
                raise subprocess.CalledProcessError(23, ["npm"])

        with patch.object(npx_package.subprocess, "run", side_effect=npm):
            npx_package.validate_archive(str(archive))
            with self.assertRaises(subprocess.CalledProcessError) as failure:
                npx_package.validate_archive(str(archive))
            self.assertEqual(failure.exception.returncode, 23)
        self.assertNotEqual(caches[0], caches[1])
        self.assertTrue(all(not cache.exists() for cache in caches))


def valid_config():
    image = "example:1.2.3@sha256:" + "a" * 64
    return {
        "services": {
            name: {"image": image,
                   "ports": [{"target": port, "published": "0", "host_ip": "127.0.0.1"}],
                   "labels": {"io.m7gtw.test-run": RUN}}
            for name, port in services.SERVICE_PORTS.items()
        },
        "networks": {"default": {"name": "m7gtw-test-" + RUN + "_default"}},
        "volumes": {"data": {"name": "m7gtw-test-" + RUN + "_data"}},
    }


class FakeDocker:
    timeout = 1
    context = "unit-local"
    daemon_id = "unit-daemon"

    def __init__(self):
        self.env = {}
        self.cancellation = None
        self.config = valid_config()
        self.calls = []
        self.fail_up = False
        self.ps = ""
        self.remaining = False
        self.resources = {"container": [], "network": [], "volume": []}

    def partial_resources(self):
        project = "m7gtw-test-" + RUN
        labels = {"com.docker.compose.project": project, "io.m7gtw.test-run": RUN}
        self.resources["container"] = [{"Id": "c" * 64, "Name": "/" + project + "-postgres-1",
            "Config": {"Labels": {**labels, "com.docker.compose.service": "postgres"}}, "Mounts": []}]
        self.resources["network"] = [{"Id": "d" * 64, "Name": project + "_default", "Labels": labels,
            "Containers": {"c" * 64: {}}}]
        self.resources["volume"] = [{"Name": project + "_data", "Labels": labels}]

    def call(self, args, **kwargs):
        self.calls.append((args, kwargs))
        if args[:2] == ["info", "--format"]:
            return getattr(self, "reported_daemon_id", self.daemon_id)
        if "config" in args:
            return json.dumps(self.config)
        if args[:2] == ["image", "inspect"]:
            return "null"
        if "up" in args and self.fail_up:
            raise services.FixtureError("injected start failure")
        if "ps" in args and "json" in args:
            if self.ps is None:
                raise services.FixtureError("injected listing failure")
            return self.ps
        if args[0] == "compose" and "logs" in args:
            return getattr(self, "logs", "")
        if args[0] == "compose" and "ps" in args and "--quiet" in args:
            return "e" * 64 if getattr(self, "health", None) else ""
        if args[0] == "inspect":
            return self.health
        if "port" in args:
            return "127.0.0.1:54321"
        if "--filter" in args:
            if args[-1].startswith("volume="):
                return ""
            kind = "container" if args[0] == "ps" else args[0]
            return "\n".join(item["Name" if kind == "volume" else "Id"] for item in self.resources[kind])
        if len(args) > 1 and args[0] in self.resources:
            kind = args[0]
            if args[1] == "inspect":
                return json.dumps(self.resources[kind])
            if args[1] == "rm" and not self.remaining:
                self.resources[kind] = []
        return ""


class FixtureContracts(unittest.TestCase):
    def fixture(self):
        docker = FakeDocker()
        scope = services.TestServices(docker, RUN, startup_timeout=1, cleanup_timeout=1)
        self.addCleanup(scope.temp.cleanup)
        return scope, docker

    def test_shared_endpoint_rejection_does_not_echo_credentials(self):
        with self.assertRaises(services.FixtureError) as found:
            services.reject_shared_endpoints({"GATEWAY_TEST_DATABASE_URL": "unit-only-secret"})
        self.assertNotIn("unit-only-secret", str(found.exception))
        services.reject_shared_endpoints({})

    def test_profile_starts_exactly_postgres_redis_memcached_and_clickhouse(self):
        docker = FakeDocker()
        scope = services.TestServices(docker, RUN, startup_timeout=1, cleanup_timeout=1)
        self.addCleanup(scope.temp.cleanup)
        connection = Mock()
        connection.__enter__ = Mock(return_value=connection)
        connection.__exit__ = Mock(return_value=False)
        connection.makefile.return_value = io.BytesIO(b"VERSION 1.6.45\r\n")
        with patch.object(services.socket, "create_connection", return_value=connection):
            env = scope.start()
            scope.cleanup()
        self.assertTrue(env["GATEWAY_TEST_DATABASE_URL"])
        up = next(args for args, _ in docker.calls if "up" in args)
        self.assertEqual(up[-4:], ["postgres", "redis", "memcached", "clickhouse"])
        # The analytics store's tests get the owned server's address
        # and the run's own credentials, never a shared endpoint.
        self.assertEqual(env["GATEWAY_TEST_CLICKHOUSE_ADDRESS"], "127.0.0.1:54321")
        self.assertEqual(env["GATEWAY_TEST_CLICKHOUSE_USER"], "gateway_test")
        self.assertEqual(env["GATEWAY_TEST_CLICKHOUSE_PASSWORD"], scope.clickhouse_password)
        self.assertNotEqual(scope.clickhouse_password, scope.password)

    def test_a_start_that_does_not_finish_names_what_it_waited_on(self):
        """A stuck start fails with the service it waited on and its state,
        not only with "Docker command failed"."""
        row = lambda service, state, health="", code=0: json.dumps(
            {"Service": service, "State": state, "Health": health, "ExitCode": code, "Name": "ignored"})
        cases = {
            "lines": ("\n".join([row("postgres", "running", "healthy"), row("redis", "running", "healthy"),
                                 row("memcached", "running"), row("clickhouse", "running", "starting")]),
                      "test services not ready within 1 s: waited on clickhouse (running, health check starting)"),
            "array": ("[" + ",".join([row("postgres", "exited", "", 1), row("redis", "running", "healthy"),
                                      row("memcached", "running")]) + "]",
                      "test services not ready within 1 s: waited on postgres (exited 1), clickhouse (not created)"),
            "nothing created": ("", "test services not ready within 1 s: waited on postgres (not created), redis (not created), "
                                    "memcached (not created), clickhouse (not created)"),
            "all ready": ("\n".join(row(name, "running", "healthy") for name in services.SERVICE_PORTS),
                          "test services not ready within 1 s (every service reports ready; Docker did not answer in time)"),
            "unreadable": ("{not json", "test services not ready within 1 s (their state could not be read)"),
            "listing fails": (None, "test services not ready within 1 s (their state could not be read)"),
            # Only fixed words and service names: a state Docker made up is not echoed.
            "odd state": (row("postgres", "$(reboot) now", "x y"), "test services not ready within 1 s: waited on postgres (unknown state), "
                          "redis (not created), memcached (not created), clickhouse (not created)"),
        }
        for name, (listing, message) in cases.items():
            with self.subTest(case=name):
                scope, docker = self.fixture()
                docker.fail_up, docker.ps = True, listing
                with self.assertRaises(services.FixtureError) as found, redirect_stderr(io.StringIO()), \
                        patch.object(services.time, "monotonic", side_effect=[100.0, 101.0]):
                    scope.start()
                self.assertEqual(str(found.exception), message)

    def test_an_unhealthy_service_is_named_with_its_time_and_what_it_said(self):
        """Compose stops waiting when a health check reports unhealthy,
        long before the limit (public CI run 48013393694: 67 s of 180 s).
        The message says so, and the service's last log lines and health
        check outputs are printed, the run's passwords never among them."""
        docker = FakeDocker()
        scope = services.TestServices(docker, RUN, startup_timeout=180, cleanup_timeout=1)
        self.addCleanup(scope.temp.cleanup)
        docker.fail_up = True
        docker.ps = "\n".join(json.dumps({"Service": name, "State": "running", "Health": health}) for name, health in
                              (("postgres", "healthy"), ("redis", "healthy"), ("memcached", ""), ("clickhouse", "unhealthy")))
        docker.logs = "Application: Ready for connections.\x1b[0m\nuser gateway_test password " + scope.clickhouse_password
        docker.health = json.dumps({"Status": "unhealthy", "Log": [
            {"ExitCode": 1, "Output": "Bad arguments: unrecognised option '" + scope.clickhouse_password + "'\n"}] * 4})
        log = io.StringIO()
        with self.assertRaises(services.FixtureError) as found, redirect_stderr(log), \
                patch.object(services.time, "monotonic", side_effect=[1000.0, 1067.4]):
            scope.start()
        self.assertEqual(str(found.exception),
                         "test services not ready after 67 s of 180 s: waited on clickhouse (running, health check unhealthy)")
        printed = log.getvalue()
        self.assertIn("--- clickhouse: last 40 log lines ---\nApplication: Ready for connections.[0m", printed)
        self.assertEqual(printed.count("exit 1: Bad arguments: unrecognised option '[run password]'"), 3)
        self.assertNotIn(scope.clickhouse_password, printed)
        self.assertNotIn("\x1b", printed)
        self.assertNotIn("--- postgres", printed)  # only what the start waited on
        logs = next(args for args, _ in docker.calls if "logs" in args)
        self.assertEqual(logs[-6:], ["logs", "--no-color", "--no-log-prefix", "--tail", "40", "clickhouse"])

    def test_a_silent_memcached_is_named(self):
        scope, docker = self.fixture()
        with patch.object(services.socket, "create_connection", side_effect=OSError("refused")), \
                patch.object(services.time, "monotonic", side_effect=[0, 5, 5, 5]):
            with self.assertRaises(services.FixtureError) as found:
                scope.start()
        self.assertEqual(str(found.exception), "test services not ready within 1 s: waited on memcached (no answer to version on its port)")

    def test_shared_clickhouse_variables_are_refused(self):
        for key in ("GATEWAY_TEST_CLICKHOUSE_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_USER", "GATEWAY_TEST_CLICKHOUSE_PASSWORD"):
            with self.subTest(key=key), self.assertRaises(services.FixtureError) as found:
                services.reject_shared_endpoints({key: "unit-only-secret"})
            self.assertNotIn("unit-only-secret", str(found.exception))

    def test_versioned_compose_declares_every_owned_service(self):
        # Plain text: the system Python has no YAML parser. Each service the
        # runner owns is declared once, pinned by digest, on its port, and
        # each has a health check (Compose --wait waits on it).
        text = services.COMPOSE.read_text()
        declared = re.findall(r"^  ([a-z]+):\n", text.split("\nvolumes:\n")[0], re.M)
        self.assertEqual(declared, list(services.SERVICE_PORTS))
        blocks = re.split(r"^  (?=[a-z]+:\n)", text.split("\nvolumes:\n")[0], flags=re.M)[1:]
        for name, block in zip(declared, blocks):
            with self.subTest(service=name):
                image = re.search(r"image: \$\{[A-Z_]+:-([^}]+)\}", block)
                self.assertTrue(image and services.PINNED_IMAGE.fullmatch(image[1]))
                self.assertIn("target: " + str(services.SERVICE_PORTS[name]), block)
                if name == "memcached":  # Memcached is probed by the runner itself.
                    continue
                self.assertIn("healthcheck:", block)
                # A run's password on a health check's command line is
                # parsed by the client: one starting with "-" read as an
                # option made ClickHouse's check fail every time (public CI
                # run 48013393694). The clients read it from the environment.
                test = re.search(r"^      test: (.*)$", block, re.M)
                self.assertTrue(test and "PASSWORD" not in test[1] and "--password" not in test[1], test and test[1])

    def test_config_rejects_unsafe_resources_without_teardown(self):
        for mutation in (
            lambda x: x["services"]["postgres"].update(image="postgres:latest"),
            lambda x: x["services"]["redis"]["ports"][0].update(host_ip="0.0.0.0"),
            lambda x: x["services"]["redis"]["ports"][0].update(published="6379"),
            lambda x: x["services"]["redis"].update(privileged=True),
            lambda x: x["services"]["postgres"].update(volumes=[{"type": "bind", "source": "/"}]),
            lambda x: x["networks"]["default"].update(external=True),
            lambda x: x["volumes"]["data"].update(name="operator-data"),
        ):
            with self.subTest(mutation=mutation):
                scope, docker = self.fixture()
                mutation(docker.config)
                with self.assertRaises(services.FixtureError):
                    scope.start()
                scope.cleanup()
                self.assertFalse(any("up" in call or "down" in call for call, _ in docker.calls))

    def test_partial_start_cleanup_is_project_scoped(self):
        scope, docker = self.fixture()
        docker.fail_up = True
        docker.partial_resources()
        with self.assertRaises(services.FixtureError):
            scope.start()
        self.assertTrue(scope.may_have_resources)
        with redirect_stderr(io.StringIO()):
            scope.cleanup()
        removals = [args for args, _ in docker.calls if len(args) > 1 and args[1] == "rm"]
        self.assertEqual(len(removals), 3)
        self.assertIn("c" * 64, removals[0])
        self.assertIn("--volumes", removals[0])
        filters = [args for args, _ in docker.calls if "--filter" in args]
        self.assertEqual(len(filters), 7)
        self.assertTrue(all(args[-1] == "label=com.docker.compose.project=" + scope.project or args[-1].startswith("volume=" + scope.project + "_") for args in filters))
        self.assertFalse(any("prune" in args for args, _ in docker.calls))
        self.assertFalse(any("down" in args for args, _ in docker.calls))

    def test_cleanup_residue_is_not_success(self):
        scope, docker = self.fixture()
        scope.validate()
        scope.may_have_resources = True
        docker.partial_resources()
        docker.remaining = True
        with self.assertRaises(services.FixtureError):
            scope.cleanup()

    def test_automatic_cleanup_rechecks_daemon_before_any_resource_access(self):
        scope, docker = self.fixture()
        docker.partial_resources()
        scope.may_have_resources = True
        docker.reported_daemon_id = "different-daemon"
        original = json.dumps(docker.resources, sort_keys=True)
        with self.assertRaisesRegex(services.FixtureError, "daemon identity changed"):
            scope.cleanup()
        self.assertEqual(json.dumps(docker.resources, sort_keys=True), original)
        self.assertEqual([args for args, _ in docker.calls], [["info", "--format", "{{.ID}}"]])

    def test_foreign_or_unlabelled_orphan_is_never_removed(self):
        for wrong in (None, "2" * 32):
            scope, docker = self.fixture()
            docker.partial_resources()
            labels = docker.resources["container"][0]["Config"]["Labels"]
            if wrong is None:
                labels.pop("io.m7gtw.test-run")
            else:
                labels["io.m7gtw.test-run"] = wrong
            scope.may_have_resources = True
            with self.assertRaises(services.FixtureError):
                scope.cleanup()
            self.assertFalse(any(len(a) > 1 and a[1] == "rm" for a, _ in docker.calls))

    def test_foreign_network_member_blocks_all_teardown(self):
        scope, docker = self.fixture()
        docker.partial_resources()
        docker.resources["network"][0]["Containers"]["e" * 64] = {}
        scope.may_have_resources = True
        with self.assertRaises(services.FixtureError):
            scope.cleanup()
        self.assertFalse(any(len(a) > 1 and a[1] == "rm" for a, _ in docker.calls))

    def test_image_anonymous_volume_is_rejected_before_start(self):
        scope, docker = self.fixture()
        original = docker.call
        def call(args, **kwargs):
            return '{"/unexpected":{}}' if args[:2] == ["image", "inspect"] else original(args, **kwargs)
        docker.call = call
        with self.assertRaises(services.FixtureError):
            scope.start()
        self.assertFalse(scope.may_have_resources)

    def test_child_environment_and_password_do_not_enter_arguments_or_events(self):
        scope, docker = self.fixture()
        connection = Mock()
        connection.__enter__ = Mock(return_value=connection)
        connection.__exit__ = Mock(return_value=False)
        connection.makefile.return_value = io.BytesIO(b"VERSION 1.6.45\r\n")
        log = io.StringIO()
        with patch.object(services.socket, "create_connection", return_value=connection), redirect_stderr(log):
            env = scope.start()
            scope.cleanup()
        self.assertTrue(all(env.get(key) for key in services.SERVICE_ENV))
        self.assertEqual(env["GATEWAY_TEST_COMPOSE_PROJECT"], scope.project)
        self.assertFalse(any(scope.password in arg for args, _ in docker.calls for arg in args))
        self.assertFalse(scope.password in log.getvalue())
        self.assertFalse(any(scope.clickhouse_password in arg for args, _ in docker.calls for arg in args))
        self.assertFalse(scope.clickhouse_password in log.getvalue())
        up = next(args for args, _ in docker.calls if "up" in args)
        self.assertEqual(up[up.index("--pull") + 1], "never")
        self.assertIn("--no-build", up)

    def test_endpoint_requires_one_loopback_port(self):
        scope, docker = self.fixture()
        for address in ("0.0.0.0:5432", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:5432\n127.0.0.1:5433"):
            with patch.object(docker, "call", return_value=address), self.assertRaises(services.FixtureError):
                scope.endpoint("postgres")
        self.assertEqual(scope.endpoint("postgres"), "127.0.0.1:54321")

    def test_context_is_local_and_transport_errors_are_sanitized(self):
        def result(stdout="", code=0):
            return subprocess.CompletedProcess([], code, stdout, "unit-only-secret")
        for endpoint in ("ssh://operator@remote", "tcp://remote:2375", "npipe:////remote/pipe/docker"):
            with patch.object(services, "run_owned", side_effect=[result("test"), result(json.dumps(endpoint))]):
                with self.assertRaises(services.FixtureError):
                    services.LocalDocker(env={})
        with patch.object(services, "run_owned", return_value=result(code=1)):
            with self.assertRaises(services.FixtureError) as found:
                services.LocalDocker(env={})
            self.assertNotIn("unit-only-secret", str(found.exception))

    def test_lock_refuses_overlap_links_and_releases_on_exit(self):
        with tempfile.TemporaryDirectory() as directory:
            lock = Path(directory) / "gate.lock"
            with services.gate_lock(lock):
                with self.assertRaises(services.FixtureError):
                    with services.gate_lock(lock):
                        self.fail("overlapping gate admitted")
            with services.gate_lock(lock):
                pass
            alias = Path(directory) / "alias"
            alias.symlink_to(lock)
            with self.assertRaises(services.FixtureError):
                with services.gate_lock(alias):
                    self.fail("symlink admitted")
            alias.unlink()
            os.link(lock, alias)
            with self.assertRaises(services.FixtureError):
                with services.gate_lock(lock):
                    self.fail("hardlink admitted")


class CommandContracts(unittest.TestCase):
    def test_observed_real_child_failure_survives_cleanup_errors_in_both_owners(self):
        real_run = processes.run_owned
        real_lock = cli.gate_lock
        real_temporary = tempfile.TemporaryDirectory

        @contextmanager
        def bad_lock(path):
            with real_lock(path):
                yield
            raise OSError("controlled lock cleanup failure")

        class BadTemporary:
            def __init__(self, **_):
                self.owned = real_temporary(prefix="m7gtw-observed-status-")

            def __enter__(self):
                return self.owned.__enter__()

            def __exit__(self, *args):
                self.owned.__exit__(*args)
                raise OSError("controlled temporary cleanup failure")

        for owner in ("services", "preview"):
            for status in (0, 17):
                for outer_failure in (False, True):
                    command = [sys.executable, "-c", "raise SystemExit(" + str(status) + ")"]
                    with self.subTest(owner=owner, status=status, outer_failure=outer_failure), real_temporary() as folder, patch.dict(os.environ, {}, clear=True), patch.object(processes, "terminate_group", side_effect=PermissionError("controlled cleanup denial")), redirect_stderr(io.StringIO()):
                        if owner == "services":
                            with patch.object(cli, "ROOT", Path(folder)), patch.object(cli, "gate_lock", bad_lock if outer_failure else real_lock):
                                result = cli.main(["--gate-mode", "fast", "--", *command])
                        else:
                            def invoke(argv, **options):
                                if argv[0] == "go":
                                    Path(argv[3]).write_text("synthetic executable")
                                    return subprocess.CompletedProcess(argv, 0)
                                return real_run(argv, **options)
                            with patch.object(preview.os, "chdir"), patch.object(preview, "stale_build_input", return_value=""), patch.object(preview, "PreviewProcess", StubPreview), patch.object(preview, "run_owned", side_effect=invoke), patch.object(preview.tempfile, "TemporaryDirectory", BadTemporary if outer_failure else real_temporary):
                                result = preview.main(["--", *command])
                        self.assertEqual(result, status or 1)

    def test_group_probe_error_still_kills_and_reaps_before_propagation(self):
        child = Mock(pid=54321)
        def signal_group(_pid, signum):
            if signum == 0:
                raise PermissionError("controlled probe denial")
        with patch.object(processes.os, "killpg", side_effect=signal_group) as kill, patch.object(processes.time, "monotonic", side_effect=[0, 0, 0, 1, 1, 1, 1, 2]), patch.object(processes.time, "sleep"):
            with self.assertRaises(PermissionError):
                processes.terminate_group(child, 1)
        self.assertIn((54321, cli.signal.SIGKILL), [call.args for call in kill.call_args_list])
        self.assertGreaterEqual(child.wait.call_count, 2)

    def test_remaining_group_after_kill_cannot_be_reported_as_clean(self):
        child = Mock(pid=54321)
        with patch.object(processes.os, "killpg"), patch.object(processes.time, "monotonic", side_effect=[0, 0, 0, 1, 1, 1, 1, 2]), patch.object(processes.time, "sleep"):
            with self.assertRaises(subprocess.TimeoutExpired):
                processes.terminate_group(child, 1)

    def test_capture_pipes_close_even_when_group_teardown_fails(self):
        child = Mock(stdout=io.StringIO(), stderr=io.StringIO(), returncode=0)
        child.communicate.return_value = ("", "")
        with patch.object(processes.subprocess, "Popen", return_value=child), patch.object(processes, "terminate_group", side_effect=PermissionError("controlled teardown denial")):
            with self.assertRaises(processes.CleanupError) as failed:
                processes.run_owned(["unit-command"], env={}, timeout=1, capture=True)
        self.assertEqual(failed.exception.observed_returncode, 0)
        self.assertEqual(failed.exception.cause_type, "PermissionError")
        self.assertTrue(child.stdout.closed and child.stderr.closed)

    def test_transient_probe_uncertainty_requires_verified_group_absence(self):
        child = Mock(pid=54321)
        probes = iter((PermissionError("transition"), ProcessLookupError()))
        def signal_group(_pid, signum):
            if signum == 0:
                raise next(probes)
        with patch.object(processes.os, "killpg", side_effect=signal_group) as kill, patch.object(processes.time, "monotonic", side_effect=[0, 0, 0, 0.5]), patch.object(processes.time, "sleep"):
            processes.terminate_group(child, 1)
        self.assertFalse(any(call.args[1] == cli.signal.SIGKILL for call in kill.call_args_list))

    def test_group_cleanup_covers_reaped_leader_and_term_ignoring_descendants(self):
        for running in (False, True):
            child = Mock(pid=54321)
            child.wait.side_effect = [subprocess.TimeoutExpired([], 1), 0, 0] if running else [0, 0]
            ticks = [0, 0, 0, 0, 1, 1, 1] if running else [0, 0, 0, 1, 1, 1]
            killed = False
            def signal_group(_pid, signum):
                nonlocal killed
                if signum == cli.signal.SIGKILL:
                    killed = True
                elif signum == 0 and killed:
                    raise ProcessLookupError()
            with patch.object(processes.os, "killpg", side_effect=signal_group) as kill, patch.object(processes.time, "monotonic", side_effect=ticks), patch.object(processes.time, "sleep") as pause:
                processes.terminate_group(child, 1)
            self.assertEqual([call.args for call in kill.call_args_list if call.args[1] != 0],
                             [(54321, cli.signal.SIGTERM), (54321, cli.signal.SIGKILL)])
            pause.assert_called_once_with(0.05)

    def test_cancellation_during_spawn_retains_and_reaps_the_handle(self):
        cancellation = processes.Cancellation()
        original = subprocess.Popen
        captured = []
        def spawn(*args, **kwargs):
            child = original(*args, **kwargs)
            captured.append(child)
            cancellation.request(cli.signal.SIGTERM)
            return child
        with patch.object(processes.subprocess, "Popen", side_effect=spawn):
            with self.assertRaises(processes.RunCancelled):
                processes.run_owned([sys.executable, "-c", "import threading; threading.Event().wait()"],
                                    env=dict(os.environ), timeout=5, grace=1, cancellation=cancellation)
        self.assertEqual(len(captured), 1)
        self.assertIsNotNone(captured[0].poll())

    def test_docker_calls_use_the_owned_process_supervisor(self):
        outputs = [subprocess.CompletedProcess([], 0, "test", ""),
                   subprocess.CompletedProcess([], 0, '"unix:///test.sock"', ""),
                   subprocess.CompletedProcess([], 0, "unit-daemon", "")]
        with patch.object(services, "run_owned", side_effect=outputs) as run:
            services.LocalDocker(env={})
        self.assertTrue(all(c.kwargs.get("capture") for c in run.call_args_list))

    def test_paid_opt_ins_fail_gate_before_docker_or_child(self):
        with patch.dict(os.environ, {"GATEWAY_TEST_REAL_BEDROCK": "1"}, clear=True), patch.object(cli, "LocalDocker") as docker, patch.object(cli, "run_child") as child, redirect_stderr(io.StringIO()):
            self.assertEqual(cli.main(["--gate-mode", "full", "--", "unit-command"]), 1)
            docker.assert_not_called()
            child.assert_not_called()

    def test_generic_runner_cannot_authorize_the_internal_gate_worker(self):
        fixture = Mock()
        fixture.start.return_value = {"GATEWAY_GATE_RUNNER": "full"}
        docker = Mock(context="unit-local", daemon_id="unit-daemon")
        def child(_command, env, *_args):
            self.assertNotIn("GATEWAY_GATE_RUNNER", env)
            return 0
        with patch.dict(os.environ, {"GATEWAY_GATE_RUNNER": "full"}, clear=True), patch.object(cli, "LocalDocker", return_value=docker), patch.object(cli, "TestServices", return_value=fixture), patch.object(cli, "run_child", side_effect=child), redirect_stderr(io.StringIO()):
            self.assertEqual(cli.main(["--", "unit-command"]), 0)

    def test_unit_gate_worker_marker_matches_its_locked_mode(self):
        def child(_command, env, *_args):
            self.assertEqual(env["GATEWAY_GATE_RUNNER"], "fast")
            return 0
        with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.dict(os.environ, {}, clear=True), patch.object(cli, "run_child", side_effect=child):
            self.assertEqual(cli.main(["--gate-mode", "fast", "--", "unit-command"]), 0)

    def test_managed_parent_budgets_are_checked_before_resources_and_advertised(self):
        with patch.dict(os.environ, {processes.PARENT_SHUTDOWN_BUDGET: "5"}, clear=True), patch.object(cli, "LocalDocker") as docker, patch.object(cli, "run_child") as child, redirect_stderr(io.StringIO()):
            self.assertEqual(cli.main(["--", "unit-command"]), 1)
            docker.assert_not_called()
            child.assert_not_called()
        def child(_command, env, grace_timeout, grace, *_args):
            self.assertEqual(env[processes.PARENT_SHUTDOWN_BUDGET], "7")
            self.assertEqual(grace, 7)
            return 0
        with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.dict(os.environ, {processes.PARENT_SHUTDOWN_BUDGET: "200"}, clear=True), patch.object(cli, "run_child", side_effect=child):
            self.assertEqual(cli.main(["--gate-mode", "fast", "--shutdown-grace-seconds", "7", "--", "unit-command"]), 0)

    def test_default_outer_grace_admits_default_browser_complete_teardown(self):
        def child(_command, env, *_args):
            processes.require_parent_budget(env, 4 * 5 + processes.SHUTDOWN_MARGIN)
            return 0
        with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.dict(os.environ, {}, clear=True), patch.object(cli, "run_child", side_effect=child):
            self.assertEqual(cli.main(["--gate-mode", "fast", "--", "unit-command"]), 0)

    def test_parent_budget_parser_and_composed_reap_bound(self):
        processes.require_parent_budget({}, 22)
        processes.require_parent_budget({processes.PARENT_SHUTDOWN_BUDGET: "22"}, 22)
        for value in ("21", "0", "86401", "invalid"):
            with self.subTest(value=value), self.assertRaises(processes.ShutdownBudgetError):
                processes.require_parent_budget({processes.PARENT_SHUTDOWN_BUDGET: value}, 22)

    def test_failed_child_status_is_preserved(self):
        self.assertEqual(cli.run_child([sys.executable, "-c", "raise SystemExit(17)"], dict(os.environ), 5, 1), 17)

    def test_os_error_during_known_cancellation_reports_the_signal(self):
        def interrupted(_command, **options):
            options["cancellation"].request(15)
            raise OSError("controlled lifecycle interruption")
        log = io.StringIO()
        with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.dict(os.environ, {}, clear=True), patch.object(cli, "run_owned", side_effect=interrupted), redirect_stderr(log):
            self.assertEqual(cli.main(["--gate-mode", "fast", "--", "unit-command"]), 143)
        recorded = json.loads(log.getvalue())
        self.assertEqual(recorded["event"], "test_run_cancelled")
        self.assertEqual(recorded["signal"], 15)

    def test_hanging_child_is_terminated_on_deadline(self):
        with self.assertRaises(services.FixtureError):
            cli.run_child([sys.executable, "-c", "import threading; threading.Event().wait()"], dict(os.environ), 0.1, 1)

    def test_cleanup_failure_cannot_produce_green_or_hide_command_status(self):
        for status in (0, 17):
            for error in (services.FixtureError("injected cleanup failure"), PermissionError("private path must not be logged")):
                with self.subTest(status=status, error=type(error).__name__):
                    fixture = Mock()
                    fixture.docker.context = "unit-local"
                    fixture.docker.daemon_id = "unit-daemon"
                    fixture.start.return_value = {}
                    fixture.cleanup.side_effect = error
                    docker = Mock(context="unit-local", daemon_id="unit-daemon")
                    log = io.StringIO()
                    with tempfile.TemporaryDirectory() as owed, patch.dict(os.environ, {cli.PENDING_ENV: owed}, clear=True), patch.object(cli, "LocalDocker", return_value=docker), patch.object(cli, "TestServices", return_value=fixture), patch.object(cli, "run_child", return_value=status), patch.object(cli.time, "sleep"), redirect_stderr(log):
                        # Never green: the command's own failure, or, when it
                        # passed, the status that says only the cleanup is owed.
                        self.assertEqual(cli.main(["--", "unit-command"]), status or cli.CLEANUP_OWED)
                    recorded = json.loads(log.getvalue().splitlines()[-1])
                    self.assertIn("--docker-context unit-local", recorded["recovery"])
                    self.assertIn("--expected-daemon-id unit-daemon", recorded["recovery"])
                    self.assertNotIn("private path", log.getvalue())

    def test_recovery_refuses_a_different_daemon_before_resource_access(self):
        docker = Mock(context="unit-local", daemon_id="actual")
        with patch.dict(os.environ, {}, clear=True), patch.object(cli, "LocalDocker", return_value=docker), patch.object(cli, "TestServices") as scope, redirect_stderr(io.StringIO()):
            code = cli.main(["--cleanup-run", RUN, "--docker-context", "unit-local", "--expected-daemon-id", "other"])
            self.assertEqual(code, 1)
            scope.assert_not_called()

    def test_no_docker_for_unit_gate_and_shared_inputs_fail_before_start(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.object(cli, "LocalDocker") as docker, patch.dict(os.environ, {}, clear=True):
            with patch.object(cli, "run_child", return_value=0):
                self.assertEqual(cli.main(["--gate-mode", "fast", "--", "unit-command"]), 0)
            docker.assert_not_called()
            with patch.dict(os.environ, {"GATEWAY_TEST_DATABASE_URL": "unit-only-secret"}), redirect_stderr(io.StringIO()):
                self.assertEqual(cli.main(["--", "unit-command"]), 1)
            docker.assert_not_called()


if __name__ == "__main__":
    unittest.main()
