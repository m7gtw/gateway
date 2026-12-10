#!/usr/bin/env python3
"""scripts/check-no-local-gate.py: each way of offering a local gate is
refused, CI's own uses pass, and the real tree is clean. Offline."""

import importlib.util
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_no_local_gate", ROOT / "scripts/check-no-local-gate.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

# Assembled from parts, so this file names no pattern whole.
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
                for name in ("README.md", "skills/x/SKILL.md", "scripts/tool.sh", "docs/page.md"):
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
                self.assertEqual(self.rules({"docs/page.md": line + "\n"}), set())
        # The workflows run the gate itself.
        self.assertEqual(self.rules({".github/workflows/ci.yml": f"run: {ENTRY} fast\n"}), set())

    def test_the_tree_is_clean(self):
        done = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/check-no-local-gate.py")],
                              capture_output=True, text=True, timeout=120, cwd=ROOT)
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == "__main__":
    unittest.main()
