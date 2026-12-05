"""Bounded POSIX process groups for local validation commands, not a sandbox."""

import os
import signal
import subprocess
import time

PARENT_SHUTDOWN_BUDGET = "GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS"
DEFAULT_PROCESS_GRACE = 5
SHUTDOWN_MARGIN = 2


class ShutdownBudgetError(Exception):
    """Nested managed cleanup cannot fit the advertised parent's grace."""


class CleanupError(Exception):
    def __init__(self, observed_returncode, cause_type):
        super().__init__("owned process cleanup failed")
        self.observed_returncode = observed_returncode
        self.cause_type = cause_type


def require_parent_budget(env, required):
    raw = env.get(PARENT_SHUTDOWN_BUDGET)
    if raw is None:
        return
    try:
        seconds = int(raw)
    except (TypeError, ValueError):
        raise ShutdownBudgetError("invalid parent shutdown budget") from None
    if not 1 <= seconds <= 86400:
        raise ShutdownBudgetError("invalid parent shutdown budget")
    if seconds < required:
        raise ShutdownBudgetError(f"parent shutdown grace {seconds}s is below the required {required}s")


class RunCancelled(Exception):
    def __init__(self, signum):
        self.signum = signum


class Cancellation:
    def __init__(self):
        self.signum = None

    def request(self, signum, _frame=None):
        # Never raise from a signal handler during Popen/handle assignment.
        if self.signum is None:
            self.signum = signum

    def check(self):
        if self.signum is not None:
            raise RunCancelled(self.signum)


def _wait_group(child, grace):
    """Reap the leader and prove group absence within one stage's budget."""
    deadline = time.monotonic() + grace
    probe_error = None
    while True:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            if probe_error is not None:
                raise probe_error
            return False
        try:
            child.wait(timeout=min(remaining, 0.05))
        except subprocess.TimeoutExpired:
            continue
        try:
            os.killpg(child.pid, 0)
            probe_error = None
        except ProcessLookupError:
            return True
        except PermissionError as error:
            # Unknown is not empty. Only later verified absence resolves it.
            probe_error = error
        remaining = deadline - time.monotonic()
        if remaining > 0:
            time.sleep(min(remaining, 0.05))


def terminate_group(child, grace):
    """Honor TERM grace for every member, then KILL/reap and prove absence."""
    group_gone = False
    try:
        try:
            os.killpg(child.pid, signal.SIGTERM)
        except ProcessLookupError:
            # The leader may still need waitpid even if its group is gone.
            child.wait(timeout=grace)
            group_gone = True
        if not group_gone:
            group_gone = _wait_group(child, grace)
    finally:
        if not group_gone:
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            finally:
                if not _wait_group(child, grace):
                    raise subprocess.TimeoutExpired(["owned process-group teardown"], grace)


def run_owned(command, *, env, timeout, grace=DEFAULT_PROCESS_GRACE, capture=False, cancellation=None, on_exit=None, cwd=None):
    if os.name != "posix":
        raise OSError("validation process groups require a POSIX host or WSL")
    if cancellation is not None:
        cancellation.check()
    child = subprocess.Popen(
        command, env=env, cwd=cwd, start_new_session=True,
        stdout=subprocess.PIPE if capture else None,
        stderr=subprocess.PIPE if capture else None,
        text=capture,
    )
    deadline = time.monotonic() + timeout
    observed_returncode = None
    try:
        while True:
            if cancellation is not None:
                cancellation.check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(command, timeout)
            try:
                if capture:
                    stdout, stderr = child.communicate(timeout=min(remaining, 0.2))
                    observed_returncode = child.returncode
                    if on_exit is not None:
                        on_exit(observed_returncode)
                    return subprocess.CompletedProcess(command, child.returncode, stdout, stderr)
                child.wait(timeout=min(remaining, 0.2))
                observed_returncode = child.returncode
                if on_exit is not None:
                    on_exit(observed_returncode)
                return subprocess.CompletedProcess(command, child.returncode)
            except subprocess.TimeoutExpired:
                continue  # Waiting for this invocation, never rerunning it.
    finally:
        cleanup_error = None
        try:
            terminate_group(child, grace)
        except Exception as error:
            cleanup_error = error
        finally:
            for stream in (child.stdout, child.stderr):
                if stream is not None:
                    try:
                        stream.close()
                    except Exception as error:
                        if cleanup_error is None:
                            cleanup_error = error
        if cleanup_error is not None:
            raise CleanupError(observed_returncode, type(cleanup_error).__name__) from None
