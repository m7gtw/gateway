#!/usr/bin/env python3
"""Run one command with owned local fixtures; never reuse an operator's database."""

import argparse
from contextlib import ExitStack
import os
import shlex
import signal
import subprocess
import sys
import uuid

from test_process import (
    Cancellation, CleanupError, RunCancelled, run_owned, DEFAULT_PROCESS_GRACE,
    PARENT_SHUTDOWN_BUDGET, SHUTDOWN_MARGIN, ShutdownBudgetError, require_parent_budget,
)

from test_services import (
    ROOT, RUN_ID, FixtureError, LocalDocker, TestServices, event, gate_lock,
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


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    # changed is the fast gate over a selection: no fixture either.
    parser.add_argument("--gate-mode", choices=("fast", "full", "release", "changed"))
    parser.add_argument("--cleanup-run", help="remove only one interrupted owned run (32 hex digits)")
    parser.add_argument("--docker-context", help="explicit local Docker context; never changes the selected global context")
    parser.add_argument("--expected-daemon-id", help="required recovery binding from the original run event")
    parser.add_argument("--startup-timeout-seconds", type=bounded_seconds, default=60)
    parser.add_argument("--command-timeout-seconds", type=bounded_seconds, default=1800)
    parser.add_argument("--cleanup-timeout-seconds", type=bounded_seconds, default=30)
    parser.add_argument("--shutdown-grace-seconds", type=bounded_seconds, default=30)
    parser.add_argument("--docker-timeout-seconds", type=bounded_seconds, default=15)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args(argv)
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if bool(command) == bool(args.cleanup_run) or args.cleanup_run and args.gate_mode:
        parser.error("supply either --cleanup-run or -- followed by the test command")
    if args.cleanup_run and not RUN_ID.fullmatch(args.cleanup_run):
        parser.error("cleanup-run requires 32 lowercase hexadecimal characters")
    if args.cleanup_run and not (args.docker_context and args.expected_daemon_id):
        parser.error("cleanup-run requires the captured --docker-context and --expected-daemon-id")
    if args.expected_daemon_id and not args.cleanup_run:
        parser.error("expected-daemon-id is only used with cleanup-run")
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
            if args.gate_mode not in ("fast", "changed"):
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
                scope.cleanup()
            except Exception as error:
                result = result or 1
                reason = str(error) if isinstance(error, FixtureError) else "owned resource cleanup failed"
                event("test_cleanup_failed", run_id=run_id, reason=reason, error_type=type(error).__name__,
                      recovery=shlex.join(["python3", "scripts/with-test-services.py", "--cleanup-run", run_id,
                                           "--docker-context", scope.docker.context,
                                           "--expected-daemon-id", scope.docker.daemon_id]))
        for signum, handler in handlers.items():
            signal.signal(signum, handler)
        if cancellation.signum is not None:
            result = 128 + cancellation.signum
    return result


if __name__ == "__main__":
    sys.exit(main())
