#!/usr/bin/env python3
"""Record the provider calls of the recorded tests again, then prove the result.

The Go tests that open a realcall session with Record: true replay their
calls from <package>/testdata/recordings/<test>.json. This command makes
those calls for real, under the spend ceiling of the task it names, and
rewrites the recordings of the tests that pass:

    python3 scripts/record-provider-calls.py --task TASK --keys-file PATH

By default it re-records every test that has a recording; --run REGEX and
--package select others (a test's first recording). The keys stay in the
keys file: the test process reads the variables it needs from it as data,
and this command never reads, prints or passes a key itself.

Then, with no network for the provider calls, it replays the same tests from
the new recordings, scans the recordings for secrets (the pinned gitleaks
with .gitleaks.toml) and for private data (go run ./scripts/check-private-data
with the private list required), and prints what the task's ledger charged.
Any failure exits non-zero, and a recording that a scan refuses must not be
committed.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
TEST_NAME = re.compile(r"Test[A-Za-z0-9_]*")


def recorded_tests():
    """Map each package directory to the go test -run pattern of its
    recordings: the tests, and the subtests when a recording is a
    subtest's (the other subtests may not be recordable)."""
    tops, subs = {}, {}
    for path in sorted(ROOT.glob("**/testdata/recordings/*.json")):
        if "node_modules" in path.parts:
            continue
        name, _, sub = json.loads(path.read_text())["test"].partition("/")
        if not TEST_NAME.fullmatch(name) or not re.fullmatch(r"[A-Za-z0-9_]*", sub):
            raise SystemExit(f"{path}: not a test name: {name!r}")
        package = path.parent.parent.parent.relative_to(ROOT)
        tops.setdefault(package, set()).add(name)
        if sub:
            subs.setdefault(package, set()).add(sub)
    plan = {}
    for package, names in tops.items():
        plan[package] = "^(" + "|".join(sorted(names)) + ")$"
        if package in subs:
            plan[package] += "/^(" + "|".join(sorted(subs[package])) + ")$"
    return plan


def go_test(package, pattern, env, timeout):
    command = ["go", "test", "-count=1", "-p", "1", "-timeout", f"{timeout}s", "-run", pattern, f"./{package}"]
    print("+", " ".join(command), flush=True)
    return subprocess.run(command, cwd=ROOT, env=env, timeout=timeout + 60).returncode


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--task", required=True, help="the task the calls are charged to")
    parser.add_argument("--keys-file", type=Path, required=True, help="dotenv file the tests read their provider keys from")
    parser.add_argument("--ceiling", help="the task's ceiling in US dollars (default: the session's)")
    parser.add_argument("--run", help="go test -run pattern of the tests to record (default: every recorded test)")
    parser.add_argument("--package", default="internal/gateway", help="package directory of --run (default internal/gateway)")
    parser.add_argument("--timeout", type=int, default=1200, help="seconds per go test run")
    args = parser.parse_args(argv)
    if not args.keys_file.is_file():
        print("the keys file is not a readable file", file=sys.stderr)
        return 2
    if args.run:
        plan = {Path(args.package): args.run}
    else:
        plan = recorded_tests()
    if not plan:
        print("no recorded test to record; name one with --run", file=sys.stderr)
        return 2

    live = {k: v for k, v in os.environ.items() if not k.startswith("GATEWAY_TEST_REAL_")}
    live.update({"GATEWAY_TEST_REAL_CALLS": "1", "GATEWAY_TEST_REAL_CALL_TASK": args.task, "GATEWAY_TEST_REAL_KEYS_FILE": str(args.keys_file.resolve())})
    if args.ceiling:
        live["GATEWAY_TEST_REAL_CALL_CEILING_USD"] = args.ceiling
    offline = {k: v for k, v in os.environ.items() if not k.startswith("GATEWAY_TEST_REAL_")}
    for package, pattern in plan.items():
        if go_test(package, pattern, live, args.timeout):
            print(f"recording failed in {package}; the recordings of the failed tests were kept", file=sys.stderr)
            return 1
    for package, pattern in plan.items():
        if go_test(package, pattern, offline, args.timeout):
            print(f"the new recordings of {package} do not replay", file=sys.stderr)
            return 1

    scan_env = dict(offline)
    tools = Path(os.environ.get("SECURITY_TOOLS", Path.home() / ".cache" / "m7gtw-tooling" / "bin"))
    gitleaks = tools / "gitleaks"
    if not os.access(gitleaks, os.X_OK):
        print(f"gitleaks not found at {gitleaks}; set SECURITY_TOOLS", file=sys.stderr)
        return 2
    for package in plan:
        recordings = ROOT / package / "testdata" / "recordings"
        scan = [str(gitleaks), "dir", "--no-banner", "--redact", "--exit-code", "1", "--config", str(ROOT / ".gitleaks.toml"), str(recordings)]
        if subprocess.run(scan, cwd=ROOT).returncode:
            print(f"gitleaks refused {recordings}", file=sys.stderr)
            return 1
        private = ["go", "run", "./scripts/check-private-data", "--require-list", "--root", str(recordings), "--policy-root", str(ROOT)]
        if subprocess.run(private, cwd=ROOT, env=scan_env).returncode:
            print(f"private data found in {recordings}", file=sys.stderr)
            return 1

    ledger = ROOT / "test-results" / "real-calls" / f"{args.task}.json"
    if ledger.is_file():
        data = json.loads(ledger.read_text())
        print(f"task {data['task']}: {len(data['calls'])} charged calls, US${data['charged_usd']} charged of a US${data['ceiling_usd']} ceiling (each call at its plan's bound) in {ledger.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
