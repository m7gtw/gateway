#!/usr/bin/env python3
"""No local gate: nothing in the tree offers or instructs one.

The gate runs only in CI (AGENTS.md rules 15 and 16). The one path for a
change is its branch, then scripts/integration-pipeline.py (the tests of what
it touches, in the isolated runner), then the pull request's CI. A script, a
guide, a skill or a page that offered a local gate run would bring back the
path the repository removed, so this check reads every tracked text file and
fails on:

  launcher-gate   a gate command of the isolated runner's launcher
                  (scripts/sandbox.py ... gate)
  gate-mode       a gate mode handed to a launcher (--mode local, pre,
                  changed, fast or fix)
  local-gate      a local mode of the entry point (quality-gate.sh local,
                  pre, changed, fix or fast): CI's modes are public and
                  public-release, and full and release in a workflow
  git-hook        a tracked Git hook directory (.githooks/) or an instruction
                  to point core.hooksPath at one, which would run a gate on
                  commit or push

CI's workflow files run the gate itself, and this check and its test name
the patterns; nothing else is exempt. Standard library only; it runs in the
hygiene job of CI and in the gate's whole-tree invariants.
"""

from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
# The patterns are assembled from parts so this file does not match itself.
GATE_ENTRY = "quality" + "-gate" + r"\.sh"
PATTERNS = {
    "launcher-gate": re.compile(r"sandbox\.py[\"'`]?(?:\s+--?[\w-]+(?:[ =]\S+)?)*\s+gate\b"),
    "gate-mode": re.compile(r"--mode[ =](?:local|pre|changed|fast|fix)\b"),
    "local-gate": re.compile(GATE_ENTRY + r"[\"'`]?\s+(?:local|pre|changed|fix|fast)\b"),
    "git-hook": re.compile(r"core\.hooksPath[ =]\.?git" + r"hooks"),
}
EXEMPT = (".github/workflows/", "scripts/check-no-local-gate.py", "scripts/test_check_no_local_gate.py")


def tracked(root):
    done = subprocess.run(["git", "ls-files", "-z"], cwd=root, capture_output=True, check=True)
    return [name for name in done.stdout.decode("utf-8", "surrogateescape").split("\0") if name]


def problems(root=ROOT, names=None):
    found = []
    for name in names if names is not None else tracked(root):
        if name.startswith(".git" + "hooks/"):
            found.append(f"{name}: git-hook (a Git hook directory)")
            continue
        if name.startswith(EXEMPT):
            continue
        path = Path(root) / name
        try:
            data = path.read_bytes()
        except OSError:
            continue
        if b"\0" in data[:8192]:
            continue
        for number, line in enumerate(data.decode("utf-8", "replace").splitlines(), 1):
            for rule, pattern in PATTERNS.items():
                if pattern.search(line):
                    found.append(f"{name}:{number}: {rule}")
    return found


def main():
    found = problems()
    for problem in found:
        print(problem, file=sys.stderr)
    if found:
        print(f"no local gate: {len(found)} finding(s). The gate runs in CI only: a branch, then "
              "python3 scripts/integration-pipeline.py, then the pull request's CI (AGENTS.md rules 15 and 16)",
              file=sys.stderr)
        return 1
    print("no local gate: nothing offers or instructs one")
    return 0


if __name__ == "__main__":
    sys.exit(main())
