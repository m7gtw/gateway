#!/usr/bin/env python3
"""Run one command with owned local fixtures; never reuse an operator's database."""

import argparse
from contextlib import ExitStack
import json
import os
from pathlib import Path
import shlex
import signal
import subprocess
import sys
import time
import uuid

from test_process import (
    Cancellation, CleanupError, RunCancelled, run_owned, DEFAULT_PROCESS_GRACE,
    PARENT_SHUTDOWN_BUDGET, SHUTDOWN_MARGIN, ShutdownBudgetError, require_parent_budget,
)

from test_services import (
    ROOT, RUN_ID, SERVICE_ENV, FixtureError, LocalDocker, TestServices, event, gate_lock,
    reject_shared_endpoints, reject_paid_opt_ins,
)


def bounded_seconds(value):
    try:
        parsed = int(value)
    except ValueError:
        raise argparse.ArgumentTypeError("expected whole seconds") from None
    if not 1 <= parsed <= 86400:
        raise argparse.ArgumentTypeError("seconds must be between 1 and 86400")
    return parsed


def run_child(command, env, timeout, grace, cancellation=None, on_exit=None):
    try:
        completed = run_owned(command, env=env, timeout=timeout, grace=grace, cancellation=cancellation, on_exit=on_exit)
        return 128 - completed.returncode if completed.returncode < 0 else completed.returncode
    except OSError:
        if cancellation is not None and cancellation.signum is not None:
            raise RunCancelled(cancellation.signum) from None
        raise FixtureError("test command lifecycle failed") from None
    except subprocess.TimeoutExpired:
        raise FixtureError("test command or teardown deadline exceeded") from None


# The command passed and the services it used could not be removed: the
# tests' result stands, the cleanup is owed. A gate records the section as
# passed and fails for the cleanup alone (sysexits' EX_TEMPFAIL).
CLEANUP_OWED = 75
# A teardown that Docker did not answer in time is tried again: the tests
# already ran, and a loaded machine answers a moment later.
CLEANUP_BACKOFF = (2, 5)
PENDING_ENV = "GATEWAY_TEST_PENDING_CLEANUPS"
# An isolated runner has no Docker socket: its launcher starts the test
# services on the runner's own loopback and names a file holding their
# addresses here. The runner then uses them instead of
# starting any, and owes no cleanup (the launcher removes them).
PROVIDED_ENV = "GATEWAY_TEST_SERVICES_FILE"
PROVIDER = "m7gtw isolated runner"
# A gate names a file here; the runner writes it when, and only when, it
# exits CLEANUP_OWED, so a command that happens to exit 75 itself is never
# taken for "passed, cleanup owed".
OWED_FILE_ENV = "GATEWAY_TEST_CLEANUP_OWED_FILE"


def provided_services(environ=None):
    """The services the isolated runner's launcher started, or None. The
    file must come from that launcher, name every service variable, and
    point at loopback only: never a shared or remote endpoint."""
    environ = os.environ if environ is None else environ
    named = environ.get(PROVIDED_ENV, "").strip()
    if not named:
        return None
    try:
        data = json.loads(Path(named).read_text(encoding="utf-8"))
        provided = data["env"]
        if data.get("provider") != PROVIDER or not RUN_ID.fullmatch(str(data.get("run_id", ""))):
            raise ValueError
    except (OSError, ValueError, KeyError, TypeError):
        raise FixtureError("the provided test services file is unreadable or not the isolated runner's") from None
    missing = [key for key in SERVICE_ENV if not provided.get(key)]
    if missing:
        raise FixtureError("the provided test services lack " + ", ".join(missing))
    for key in ("GATEWAY_TEST_MEMCACHED_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_ADDRESS"):
        if not str(provided[key]).startswith("127.0.0.1:"):
            raise FixtureError("provided test services must be on loopback: " + key)
    for key, marker in (("GATEWAY_TEST_DATABASE_URL", "@127.0.0.1:"), ("GATEWAY_TEST_REDIS_URL", "//127.0.0.1:")):
        if marker not in str(provided[key]):
            raise FixtureError("provided test services must be on loopback: " + key)
    return {key: str(value) for key, value in provided.items() if key.startswith("GATEWAY_TEST_")}


def pending_directory(environ=None):
    """Where a cleanup that could not finish is recorded for the next run:
    beside the gate's records, wherever those are kept (a volume for the
    clean-Linux container, a cache for a pull request, else the repository's
    own Git directory, shared by its worktrees), so the record outlives the
    checkout that made it exactly as the recorded pass does."""
    environ = os.environ if environ is None else environ
    configured = environ.get(PENDING_ENV, "").strip()
    if configured:
        return Path(configured)
    records = environ.get("GATEWAY_GATE_RECORDS", "").strip()
    if records:
        return Path(records) / "pending-cleanups"
    found = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"], cwd=ROOT,
                           capture_output=True, text=True)
    if found.returncode or not found.stdout.strip():
        return None
    return Path(found.stdout.strip()) / "m7gtw-gate-records" / "pending-cleanups"


def record_pending(run_id, docker):
    directory = pending_directory()
    if directory is None:
        return None
    try:
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / (run_id + ".json")
        path.write_text(json.dumps({"run_id": run_id, "docker_context": docker.context, "daemon_id": docker.daemon_id},
                                   sort_keys=True) + "\n", encoding="utf-8")
        return path
    except OSError:
        return None


def cleanup_with_retries(scope, run_id, cancelled):
    """The teardown, tried again after a pause when it could not finish;
    each attempt has the whole cleanup timeout. A cancelled run gets one
    attempt: its parent's shutdown budget has no room for more. Raises the
    last failure."""
    attempts = 1 if cancelled else 1 + len(CLEANUP_BACKOFF)
    for attempt in range(attempts):
        try:
            scope.cleanup()
            if attempt:
                event("test_cleanup_recovered", run_id=run_id, attempts=attempt + 1)
            return
        except Exception as error:
            if attempt + 1 == attempts:
                raise
            event("test_cleanup_retry", run_id=run_id, attempt=attempt + 1, wait_seconds=CLEANUP_BACKOFF[attempt],
                  error_type=type(error).__name__)
            time.sleep(CLEANUP_BACKOFF[attempt])  # Backoff of a teardown, never of a test.


def retry_pending(directory, docker_timeout):
    """Finishes the cleanups earlier runs owed. 0 when none is left."""
    if directory is None or not directory.is_dir():
        return 0
    left = 0
    for path in sorted(directory.glob("*.json")):
        try:
            owed = json.loads(path.read_text(encoding="utf-8"))
            run_id, context, daemon = owed["run_id"], owed["docker_context"], owed["daemon_id"]
            if not RUN_ID.fullmatch(run_id):
                raise ValueError
        except (OSError, ValueError, KeyError, TypeError):
            event("test_cleanup_pending_unreadable", file=path.name)
            left += 1
            continue
        try:
            docker = LocalDocker(timeout=docker_timeout, context=context)
            if docker.daemon_id != daemon:
                # The daemon that held the services is gone (a reset, another
                # engine): nothing of that run can be removed here, and a
                # record that can never be settled must not block every gate.
                path.unlink()
                event("test_cleanup_pending_dropped", run_id=run_id, reason="Docker daemon identity changed",
                      recorded_daemon_id=daemon, daemon_id=docker.daemon_id)
                continue
            scope = TestServices(docker, run_id)
            scope.may_have_resources = True
            cleanup_with_retries(scope, run_id, False)
            path.unlink()
            event("test_cleanup_pending_done", run_id=run_id)
        except Exception as error:
            left += 1
            event("test_cleanup_pending_failed", run_id=run_id,
                  reason=str(error) if isinstance(error, FixtureError) else "owned resource cleanup failed",
                  recovery=shlex.join(["python3", "scripts/with-test-services.py", "--cleanup-run", run_id,
                                       "--docker-context", context, "--expected-daemon-id", daemon]))
    return 1 if left else 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    # changed is the fast gate over a selection: no fixture either.
    parser.add_argument("--gate-mode", choices=("fast", "full", "release", "changed"))
    parser.add_argument("--cleanup-run", help="remove only one interrupted owned run (32 hex digits)")
    parser.add_argument("--docker-context", help="explicit local Docker context; never changes the selected global context")
    parser.add_argument("--expected-daemon-id", help="required recovery binding from the original run event")
    # Three minutes of headroom; the four services are ready in 3 to 6 s on
    # the public CI's 4-vCPU runners. ClickHouse "still starting at 60 s"
    # (run 47975233845) and "unhealthy" (run 48013393694) were one defect,
    # not slowness: its health check put the run's password on the client's
    # command line, and one starting with "-" never passed (see the
    # health check in deploy/validation/test-services/compose.yaml). A
    # service that never gets healthy fails here, with its logs printed.
    parser.add_argument("--startup-timeout-seconds", type=bounded_seconds, default=180)
    parser.add_argument("--command-timeout-seconds", type=bounded_seconds, default=1800)
    parser.add_argument("--budget-from-records", action="store_true",
                        help="with a fast or changed gate: raise the command budget to what the times of earlier "
                             "runs and the machine's load call for, and print the estimate first")
    parser.add_argument("--cleanup-timeout-seconds", type=bounded_seconds, default=30)
    parser.add_argument("--shutdown-grace-seconds", type=bounded_seconds, default=30)
    parser.add_argument("--docker-timeout-seconds", type=bounded_seconds, default=15)
    parser.add_argument("--retry-pending-cleanups", action="store_true",
                        help="finish the cleanups earlier runs could not (their tests passed; only the removal is owed)")
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args(argv)
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if args.retry_pending_cleanups:
        if command or args.cleanup_run or args.gate_mode:
            parser.error("retry-pending-cleanups takes no command")
        return retry_pending(pending_directory(), args.docker_timeout_seconds)
    if bool(command) == bool(args.cleanup_run) or args.cleanup_run and args.gate_mode:
        parser.error("supply either --cleanup-run or -- followed by the test command")
    if args.cleanup_run and not RUN_ID.fullmatch(args.cleanup_run):
        parser.error("cleanup-run requires 32 lowercase hexadecimal characters")
    if args.cleanup_run and not (args.docker_context and args.expected_daemon_id):
        parser.error("cleanup-run requires the captured --docker-context and --expected-daemon-id")
    if args.expected_daemon_id and not args.cleanup_run:
        parser.error("expected-daemon-id is only used with cleanup-run")
    if args.budget_from_records and args.gate_mode not in ("fast", "changed"):
        parser.error("budget-from-records is for the fast and changed gates")
    if args.budget_from_records:
        # A run that cannot finish inside its budget is known now, not when
        # the budget ends: the estimate is printed, and the budget follows
        # it. Without records the given budget stands.
        try:
            import gate_records
            args.command_timeout_seconds = max(args.command_timeout_seconds, gate_records.run_estimate(args.gate_mode))
        except Exception as error:  # never a reason not to run the gate
            print(f"gate estimate unavailable ({type(error).__name__}); budget {args.command_timeout_seconds // 60} min", file=sys.stderr)
    run_id = args.cleanup_run or uuid.uuid4().hex
    scope = None
    result = 1
    handlers = {}
    cancellation = Cancellation()

    def observed_exit(status):
        nonlocal result
        result = 128 - status if status < 0 else status

    try:
        if os.name != "posix":
            raise FixtureError("validation runner requires Linux, macOS or WSL; native gateway support is separate")
        required = SHUTDOWN_MARGIN + (2 * args.shutdown_grace_seconds if command else 0)
        if args.gate_mode not in ("fast", "changed"):
            required += args.cleanup_timeout_seconds + 2 * DEFAULT_PROCESS_GRACE
        require_parent_budget(os.environ, required)
        if not args.cleanup_run:
            reject_shared_endpoints(os.environ)
        if args.gate_mode:
            reject_paid_opt_ins(os.environ)
        for signum in (signal.SIGINT, signal.SIGTERM):
            handlers[signum] = signal.signal(signum, cancellation.request)
        with ExitStack() as stack:
            if args.gate_mode:
                stack.enter_context(gate_lock(ROOT / ".quality-gate.lock"))
            child_env = dict(os.environ)
            provided = None if args.cleanup_run else provided_services()
            if provided is not None and args.gate_mode not in ("fast", "changed"):
                child_env.update(provided)
                event("test_services_provided", run_id=provided.get("GATEWAY_TEST_RUN_ID", ""))
            elif args.gate_mode not in ("fast", "changed"):
                docker = LocalDocker(timeout=args.docker_timeout_seconds,
                                     cancellation=cancellation, context=args.docker_context)
                if args.expected_daemon_id and docker.daemon_id != args.expected_daemon_id:
                    raise FixtureError("Docker daemon identity changed; refusing recovery")
                event("test_run_started", run_id=run_id, docker_context=docker.context, daemon_id=docker.daemon_id)
                scope = TestServices(docker, run_id, startup_timeout=args.startup_timeout_seconds,
                                     cleanup_timeout=args.cleanup_timeout_seconds)
                if args.cleanup_run:
                    scope.may_have_resources = True
                    result = 0
                else:
                    child_env = scope.start()
            child_env.pop("GATEWAY_GATE_RUNNER", None)
            if args.gate_mode:
                child_env["GATEWAY_GATE_RUNNER"] = args.gate_mode
            if command:
                child_env[PARENT_SHUTDOWN_BUDGET] = str(args.shutdown_grace_seconds)
                result = run_child(command, child_env, args.command_timeout_seconds,
                                   args.shutdown_grace_seconds, cancellation, observed_exit)
    except RunCancelled as error:
        result = 128 + error.signum
        event("test_run_cancelled", run_id=run_id, signal=error.signum)
    except CleanupError as error:
        status = error.observed_returncode
        result = (128 - status if status < 0 else status) if status else 1
        if cancellation.signum is not None:
            result = 128 + cancellation.signum
            event("test_run_cancelled", run_id=run_id, signal=cancellation.signum,
                  cleanup_error_type=error.cause_type)
        else:
            event("test_run_failed", run_id=run_id, reason="test process cleanup failed",
                  cleanup_error_type=error.cause_type)
    except (FixtureError, ShutdownBudgetError) as error:
        result = result or 1
        event("test_run_failed", run_id=run_id, reason=str(error))
    except OSError as error:
        result = result or 1
        event("test_run_failed", run_id=run_id, reason="runner lifecycle failed", error_type=type(error).__name__)
    finally:
        # Handlers only record intent; Docker teardown ignores cancellation
        # and remains bounded, so a second interrupt cannot cut it short.
        if scope is not None:
            try:
                cleanup_with_retries(scope, run_id, cancellation.signum is not None)
            except Exception as error:
                # The command's own result is kept apart from the cleanup's:
                # a command that passed is reported as passed, with the
                # cleanup owed, and the next run finishes it.
                passed = result == 0 and bool(command)
                result = CLEANUP_OWED if passed else (result or 1)
                pending = record_pending(run_id, scope.docker)
                marker = os.environ.get(OWED_FILE_ENV, "").strip()
                if passed and marker:
                    try:
                        Path(marker).write_text(run_id + "\n", encoding="utf-8")
                    except OSError:
                        result = 1  # without its marker the pass cannot be told apart
                reason = str(error) if isinstance(error, FixtureError) else "owned resource cleanup failed"
                event("test_cleanup_failed", run_id=run_id, reason=reason, error_type=type(error).__name__,
                      command="passed" if passed else "did not pass",
                      pending=str(pending) if pending else "",
                      recovery=shlex.join(["python3", "scripts/with-test-services.py", "--cleanup-run", run_id,
                                           "--docker-context", scope.docker.context,
                                           "--expected-daemon-id", scope.docker.daemon_id]))
        for signum, handler in handlers.items():
            signal.signal(signum, handler)
        if cancellation.signum is not None:
            result = 128 + cancellation.signum
    return result


def _self_test():
    from contextlib import contextmanager, redirect_stderr
    import io
    import json
    import os
    from pathlib import Path
    import sys
    import tempfile
    import unittest
    from unittest.mock import Mock, patch
    import test_services as services

    cli = sys.modules[__name__]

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

        def test_a_failed_command_keeps_its_own_status(self):
            slow = services.FixtureError("Docker command unavailable or timed out")
            status, events, _ = self.run_main([slow, slow, slow], child=17)
            self.assertEqual(status, 17)
            failed = next(event for event in events if event["event"] == "test_cleanup_failed")
            self.assertEqual(failed["command"], "did not pass")

    class CommandContracts(unittest.TestCase):

        def test_paid_opt_ins_fail_gate_before_docker_or_child(self):
            with patch.dict(os.environ, {"GATEWAY_TEST_REAL_BEDROCK": "1"}, clear=True), patch.object(cli, "LocalDocker") as docker, patch.object(cli, "run_child") as child, redirect_stderr(io.StringIO()):
                self.assertEqual(cli.main(["--gate-mode", "full", "--", "unit-command"]), 1)
                docker.assert_not_called()
                child.assert_not_called()

        def test_no_docker_for_unit_gate_and_shared_inputs_fail_before_start(self):
            with tempfile.TemporaryDirectory() as folder, patch.object(cli, "ROOT", Path(folder)), patch.object(cli, "LocalDocker") as docker, patch.dict(os.environ, {}, clear=True):
                with patch.object(cli, "run_child", return_value=0):
                    self.assertEqual(cli.main(["--gate-mode", "fast", "--", "unit-command"]), 0)
                docker.assert_not_called()
                with patch.dict(os.environ, {"GATEWAY_TEST_DATABASE_URL": "unit-only-secret"}), redirect_stderr(io.StringIO()):
                    self.assertEqual(cli.main(["--", "unit-command"]), 1)
                docker.assert_not_called()

    suite = unittest.TestSuite([
        CommandContracts('test_no_docker_for_unit_gate_and_shared_inputs_fail_before_start'),
        CommandContracts('test_paid_opt_ins_fail_gate_before_docker_or_child'),
        TeardownTests('test_a_failed_command_keeps_its_own_status'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    # Nothing of m7gtw runs on the development machine itself (AGENTS.md
    # rule 15): called directly on macOS, this refuses; scripts/quality-gate.sh
    # runs it in the isolated runner.
    import platform
    if platform.system() == "Darwin":
        sys.exit("with-test-services.py: refused on this machine (AGENTS.md rule 15); run it through scripts/quality-gate.sh, which uses the isolated runner")
    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
