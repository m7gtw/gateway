#!/usr/bin/env python3
"""Test-line ratchet (test-line ratchet).

A change may add at most BUDGET net lines of tests (added minus deleted, in
Go *_test.go, web/tests/** and scripts/test_*.py) unless the pull request
description carries a line "Test budget: <reason>". Deleting tests is always
allowed and lowers the count. Prints one line; exits 1 when over budget.

Usage: scripts/ci/test-budget.py [--base origin/main] [--budget 400]
Env:   PR_BODY  the pull request description (CI passes it).
"""
import argparse
import os
import re
import subprocess
import sys

TEST = re.compile(r"(_test\.go$|^web/tests/|^scripts/test_[^/]+\.py$)")


def net_test_lines(base):
    git = lambda *a: subprocess.run(["git", *a], capture_output=True, text=True, check=True).stdout
    fork = git("merge-base", base, "HEAD").strip()
    # The working tree against the fork point (CI: the pushed commits; locally:
    # uncommitted work too), plus untracked files counted as added.
    out = git("diff", "--numstat", fork)
    for path in git("ls-files", "--others", "--exclude-standard").split():
        if TEST.search(path):
            try:
                out += f"{sum(1 for _ in open(path, errors='ignore'))}\t0\t{path}\n"
            except OSError:
                pass
    added = deleted = 0
    files = []
    for line in out.splitlines():
        a, d, path = line.split("\t", 2)
        path = path.split(" => ")[-1].strip("}")
        if a == "-" or not TEST.search(path) or "/.scratch/" in path or path.rsplit("/", 1)[-1].startswith("."):
            continue
        added, deleted = added + int(a), deleted + int(d)
        files.append((int(a) - int(d), path))
    return added - deleted, sorted(files, reverse=True)[:5]


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="origin/main")
    ap.add_argument("--budget", type=int, default=400)
    args = ap.parse_args(argv)
    net, top = net_test_lines(args.base)
    reason = re.search(r"^Test budget:\s*(\S.*)$", os.environ.get("PR_BODY", ""), re.M)
    if net <= args.budget:
        print(f"test budget OK: {net:+d} net test lines (budget {args.budget})")
        return 0
    if reason:
        print(f"test budget over ({net:+d} > {args.budget}), justified: {reason.group(1)[:200]}")
        return 0
    print(f"test budget: {net:+d} net test lines > {args.budget}. Delete or consolidate tests, or add "
          f"'Test budget: <reason>' to the PR description. Largest: " + ", ".join(f"{p} {n:+d}" for n, p in top))
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
