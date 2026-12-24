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
gate's whole-tree invariants.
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
EXEMPT = (".github/workflows/", "scripts/check-no-local-gate.py")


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


def _self_test():
    from pathlib import Path
    import sys
    import tempfile
    import unittest

    check = sys.modules[__name__]

    ENTRY = "scripts/quality" + "-gate.sh"

    LAUNCHER = "scripts/sandbox" + ".py"

    class Patterns(unittest.TestCase):

        def rules(self, files):
            with tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                for name, text in files.items():
                    (root / name).parent.mkdir(parents=True, exist_ok=True)
                    (root / name).write_text(text)
                return {line.split(": ")[-1].split(" ")[0] for line in check.problems(root, list(files))}

        def test_each_way_of_offering_a_local_gate_is_refused(self):
            cases = {
                "launcher-gate": [f"python3 {LAUNCHER} gate", f'python3 -I -S "$main/{LAUNCHER}" gate --tree "$root"',
                                  f"`{LAUNCHER} --tree x gate`"],
                "gate-mode": ["sandbox --mode local", "x --mode=pre", "--mode changed", "--mode fix"],
                "local-gate": [f"sh {ENTRY} changed", f"`{ENTRY} pre`", f"{ENTRY} local --postgres", f"{ENTRY} fix",
                               f"{ENTRY} fast"],
                "git-hook": ["git config core.hooksPath .git" + "hooks"],
            }
            for rule, lines in cases.items():
                for line in lines:
                    for name in ("README.md", "skills\x2fx/SKILL.md", "scripts\x2ftool.sh", "docs\x2fpage.md"):
                        with self.subTest(rule=rule, line=line, name=name):
                            self.assertEqual(self.rules({name: line + "\n"}), {rule})
            # A tracked hook directory, whatever it holds.
            self.assertEqual(self.rules({".git" + "hooks/pre-push": "#!/bin/sh\n"}), {"git-hook"})

        def test_ci_s_own_uses_and_lookalikes_pass(self):
            for line in (f"{ENTRY} public", f"{ENTRY} public-release", "the fast gate in CI",
                         f"usage: {ENTRY} [fast|full|release|public|public-release] (CI only)",
                         f"python3 {LAUNCHER} run -- go test ./api", f"{LAUNCHER} site", "--mode release",
                         "git -c core.hooksPath=/dev/null status"):
                with self.subTest(line=line):
                    self.assertEqual(self.rules({"docs\x2fpage.md": line + "\n"}), set())
            # The workflows run the gate itself.
            self.assertEqual(self.rules({".github/workflows/ci.yml": f"run: {ENTRY} fast\n"}), set())

    suite = unittest.TestSuite([
        Patterns('test_ci_s_own_uses_and_lookalikes_pass'),
        Patterns('test_each_way_of_offering_a_local_gate_is_refused'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
