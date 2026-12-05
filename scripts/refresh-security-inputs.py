#!/usr/bin/env python3
"""Fetch fresh public security inputs for a new publication; never a ship verdict."""

import argparse
import os
from pathlib import Path
import signal
import sys

from security_bundle import CommitUncertain
from security_capture import refresh
from test_process import Cancellation, RunCancelled


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--publication", required=True)
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--output", type=Path, default=Path("test-results/security-inputs"))
    parser.add_argument("--tools", type=Path, default=Path(os.environ.get(
        "SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))))
    args = parser.parse_args()
    cancellation = Cancellation()
    for signum in (signal.SIGINT, signal.SIGTERM):
        signal.signal(signum, cancellation.request)
    try:
        result = refresh(args.root, args.output, args.publication, args.tools, cancellation)
        digest = result.manifest_sha256
        cancellation.check()
    except CommitUncertain:
        print("security bundle committed; completion uncertain; no ship verdict", file=sys.stderr)
        return 1
    except RunCancelled as error:
        print("security capture cancelled; no ship verdict", file=sys.stderr)
        return 128 + error.signum
    except Exception:
        print("security capture failed; raw source and diagnostics suppressed", file=sys.stderr)
        return 1
    print("security inputs captured; not a ship verdict; manifest_sha256=" + digest)
    return 0


if __name__ == "__main__":
    sys.exit(main())
