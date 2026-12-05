#!/usr/bin/env python3
"""The time.Sleep budget of the Go tests only shrinks across commits.

go run ./cmd/testhygiene holds every test file to its entry in
scripts/test-sleep-budget.json, but reads the budget from the same tree, so
a change could add a sleep and raise its entry by hand. This check compares
the budget with the one at the base commit: an entry raised or added since
then fails, unless a commit since the base that touches the budget carries a
'Sleep-Budget-Growth: <reason>' trailer; the reasons are printed.

The base is GATEWAY_PARITY_BASE_REF when set (CI sets it to the pull
request's base or the latest release tag, for the parity ratchet too), else
the merge base with the pull request's target or origin/main (HEAD itself
when HEAD is on it, so an uncommitted raise is still caught). Under GitHub Actions a missing base fails; locally the check notes
it and passes. Static and offline; scripts/test_check_sleep_budget_growth.py
proves each case on planted repositories.
"""

import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
BUDGET = "scripts/test-sleep-budget.json"
TRAILER = "Sleep-Budget-Growth"


def git(root, *args):
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)
    return result.stdout.strip(), result.returncode == 0


def base_commit(root, environ, head):
    """The base commit, or None with the reason it is missing."""
    explicit = environ.get("GATEWAY_PARITY_BASE_REF", "").strip()
    if explicit:
        commit, ok = git(root, "rev-parse", "--verify", "-q", explicit + "^{commit}")
        if not ok:
            return None, f"GATEWAY_PARITY_BASE_REF={explicit} does not resolve to a commit"
        return commit, None
    for ref in (["origin/" + environ["GITHUB_BASE_REF"]] if environ.get("GITHUB_BASE_REF") else []) + ["origin/main"]:
        if git(root, "rev-parse", "--verify", "-q", ref + "^{commit}")[1]:
            merge_base, ok = git(root, "merge-base", "HEAD", ref)
            if ok and merge_base:
                # On the target itself the base is HEAD: the working tree's
                # uncommitted budget is still compared with it.
                return merge_base, None
            return None, f"HEAD shares no history with {ref}"
    return None, "no origin/main and no GATEWAY_PARITY_BASE_REF"


def check(root=ROOT, environ=os.environ):
    """(failures, notes)."""
    ci = environ.get("GITHUB_ACTIONS") == "true"
    head, ok = git(root, "rev-parse", "--verify", "-q", "HEAD^{commit}")
    prefix, ok_prefix = git(root, "rev-parse", "--show-prefix")
    if not ok or not ok_prefix:
        return (["cannot read HEAD: is this a git checkout with its history?"], []) if ci else ([], ["no git history: the budget is not compared with a base"])
    base, missing = base_commit(root, environ, head)
    if base is None:
        return ([f"no base commit for the sleep budget: {missing}"], []) if ci else ([], [f"sleep budget not compared: {missing}"])
    path = prefix + BUDGET
    listing, ok = git(root, "ls-tree", "--name-only", base, "--", ":(top)" + path)
    if not ok:
        return [f"git could not read the tree of the base {base[:12]}"], []
    if not listing:
        return [], [f"{BUDGET} is absent at the base {base[:12]}: nothing to compare"]
    text, ok = git(root, "show", f"{base}:{path}")
    try:
        before = json.loads(text) if ok else None
        now = json.loads((Path(root) / BUDGET).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        before = None
    if not isinstance(before, dict) or not isinstance(now, dict):
        return [f"{BUDGET} is unreadable at the base {base[:12]} or in the working tree"], []
    grown = {name: (before.get(name, 0), count) for name, count in sorted(now.items()) if count > before.get(name, 0)}
    if not grown:
        return [], [f"sleep budget not grown since {base[:12]}"]
    log, ok = git(root, "log", "--no-merges", "--format=%(trailers:key=" + TRAILER + ",valueonly,separator=%x20)",
                  f"{base}..HEAD", "--", ":(top)" + path)
    if not ok:
        return [f"git could not read the commits since the base {base[:12]}"], []
    reasons = sorted({line.strip() for line in log.splitlines() if line.strip()})
    lines = ", ".join(f"{name} {old} -> {new}" for name, (old, new) in grown.items())
    if not reasons:
        return [f"time.Sleep budget raised since {base[:12]} by no commit with a '{TRAILER}: <reason>' trailer: {lines}; "
                "wait on the condition instead (testing/synctest, a channel, bounded polling)"], []
    return [], [f"sleep budget raised since {base[:12]} under {TRAILER} ({'; '.join(reasons)}): {lines}"]


def main():
    failures, notes = check()
    for note in notes:
        print(note)
    for failure in failures:
        print(failure, file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
