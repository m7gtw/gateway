#!/usr/bin/env python3
"""Own the compiled browser preview and the complete browser-test process group."""

import argparse
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile

from test_process import (
    Cancellation, CleanupError, RunCancelled, run_owned, PARENT_SHUTDOWN_BUDGET,
    SHUTDOWN_MARGIN, ShutdownBudgetError, require_parent_budget,
)
from console_preview import PreviewError, PreviewProcess, stale_build_input


def bounded_seconds(value):
    number = int(value)
    if not 1 <= number <= 86400:
        raise argparse.ArgumentTypeError("seconds must be between 1 and 86400")
    return number


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build-timeout-seconds", type=bounded_seconds, default=60)
    parser.add_argument("--startup-timeout-seconds", type=bounded_seconds, default=60)
    parser.add_argument("--command-timeout-seconds", type=bounded_seconds, default=1800)
    parser.add_argument("--shutdown-grace-seconds", type=bounded_seconds, default=5)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args(argv)
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        parser.error("supply -- followed by the browser test command")
    cancellation = Cancellation()
    handlers = {sig: signal.signal(sig, cancellation.request)
                for sig in (signal.SIGINT, signal.SIGTERM)}
    result_code = 1

    def observed_exit(status):
        nonlocal result_code
        result_code = 128 - status if status < 0 else status
    try:
        # Each of browser and preview has a TERM wait and a KILL/reap wait.
        require_parent_budget(os.environ, 4 * args.shutdown_grace_seconds + SHUTDOWN_MARGIN)
        root = Path(__file__).resolve().parents[1]
        os.chdir(root / "web")
        stale = stale_build_input(root / "web")
        if stale:
            raise PreviewError(stale + "; run npm run build")
        with tempfile.TemporaryDirectory(prefix="m7gtw-preview-") as directory:
            binary = str(Path(directory) / "console-preview")
            built = run_owned(["go", "build", "-o", binary, "../cmd/console-preview"],
                              env=dict(os.environ), timeout=args.build_timeout_seconds,
                              grace=args.shutdown_grace_seconds, cancellation=cancellation, on_exit=observed_exit)
            if built.returncode:
                result_code = built.returncode if built.returncode > 0 else 128 - built.returncode
            else:
                with PreviewProcess(binary, directory, cancellation,
                                    startup_timeout=args.startup_timeout_seconds,
                                    grace=args.shutdown_grace_seconds) as server:
                    env = server.start()
                    env[PARENT_SHUTDOWN_BUDGET] = str(args.shutdown_grace_seconds)
                    result = run_owned(command, env=env, timeout=args.command_timeout_seconds,
                                       grace=args.shutdown_grace_seconds, cancellation=server, on_exit=observed_exit)
                    result_code = result.returncode if result.returncode >= 0 else 128 - result.returncode
                    if result_code == 0:
                        server.check()
                if result_code == 0 and not server.clean:
                    print("console preview shutdown failed", file=sys.stderr)
                    result_code = 1
    except RunCancelled as error:
        result_code = 128 + error.signum
    except CleanupError as error:
        status = error.observed_returncode
        result_code = (128 - status if status < 0 else status) if status else (result_code or 1)
        print("console preview process cleanup failed: " + error.cause_type, file=sys.stderr)
    except (PreviewError, ShutdownBudgetError, OSError, subprocess.TimeoutExpired) as error:
        detail = str(error) if isinstance(error, (PreviewError, ShutdownBudgetError)) else type(error).__name__
        print("console preview validation failed: " + detail, file=sys.stderr)
        result_code = result_code or 1
    finally:
        for sig, handler in handlers.items():
            signal.signal(sig, handler)
    return 128 + cancellation.signum if cancellation.signum else result_code


if __name__ == "__main__":
    sys.exit(main())
