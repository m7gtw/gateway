#!/usr/bin/env python3
"""Tests of scripts/dead-code.sh against stand-in tools: what fails
the check, what its two lists accept, and that a missing tool is never a
silent pass. The real tools run in the gate itself."""
import os
import shutil
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FOUND = ("internal/a/a.go:3:6: unreachable func: kept", "internal/fixtures/f.go:9:6: unreachable func: Clone")


class DeadCode(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name).resolve()
        (self.root / "scripts").mkdir()
        (self.root / "tools").mkdir()
        shutil.copyfile(ROOT / "scripts/dead-code.sh", self.root / "scripts/dead-code.sh")
        (self.root / "scripts/dead-code-allow.txt").write_text("# reason\n\ninternal/a/a.go kept\n")
        (self.root / "scripts/test-support-packages.txt").write_text("# fixtures\ninternal/fixtures\n")
        self.tools(FOUND)

    def tearDown(self):
        self.temp.cleanup()

    def tool(self, name, body):
        path = self.root / "tools" / name
        path.write_text("#!/bin/sh\n" + body)
        path.chmod(path.stat().st_mode | stat.S_IXUSR)

    def tools(self, found, live="a path", unused=""):
        listing = "\n".join(found)
        self.tool("deadcode", f"case \"$*\" in *whylive*) printf '%s' '{live}' ;; *) cat <<'END'\n{listing}\nEND\n;; esac\n")
        self.tool("staticcheck", f"if [ -n '{unused}' ]; then echo '{unused}'; exit 1; fi\n")

    def run_check(self):
        env = {"PATH": "/usr/bin:/bin", "HOME": str(self.root), "SECURITY_TOOLS": str(self.root / "tools")}
        result = subprocess.run(["sh", str(self.root / "scripts/dead-code.sh")], env=env, capture_output=True, text=True, timeout=60)
        return result.returncode, result.stdout + result.stderr

    def test_accepted_and_test_support_findings_pass(self):
        self.assertEqual(self.run_check(), (0, "dead code check passed\n"))

    def test_unreachable_function_fails(self):
        # A package below a test-support package is not that package.
        self.tools(FOUND + ("internal/b/b.go:1:6: unreachable func: unused", "internal/fixtures/sub/s.go:1:6: unreachable func: Sub"))
        status, text = self.run_check()
        self.assertEqual(status, 1)
        self.assertIn("internal/b/b.go unused", text)
        self.assertIn("internal/fixtures/sub/s.go Sub", text)
        self.assertNotIn("Clone", text)
        self.assertNotIn("kept", text)

    def test_unused_identifier_fails_and_both_are_listed(self):
        self.tools(FOUND + ("internal/b/b.go:1:6: unreachable func: unused",), unused="internal/c/c.go:2:5: var x is unused (U1000)")
        status, text = self.run_check()
        self.assertEqual(status, 1)
        self.assertIn("internal/b/b.go unused", text)
        self.assertIn("var x is unused", text)

    def test_stale_accepted_finding_fails(self):
        self.tools(FOUND[1:])
        status, text = self.run_check()
        self.assertEqual(status, 1)
        self.assertIn("no longer reports", text)
        self.assertIn("internal/a/a.go kept", text)

    def test_analysis_that_sees_no_binary_fails(self):
        self.tools((), live="")
        status, text = self.run_check()
        self.assertEqual(status, 1)
        self.assertIn("not seeing the binaries", text)

    def test_missing_tool_fails_with_the_install_command(self):
        for name in ("deadcode", "staticcheck"):
            with self.subTest(tool=name):
                self.tools(FOUND)
                os.unlink(self.root / "tools" / name)
                status, text = self.run_check()
                self.assertEqual(status, 2)
                self.assertIn(f"missing {name}", text)
                self.assertIn("scripts/install-security-tools.sh", text)

    def test_failing_tool_is_not_a_pass(self):
        self.tool("deadcode", "echo 'packages contain errors' >&2; exit 1\n")
        self.assertNotEqual(self.run_check()[0], 0)

    def test_repository_lists(self):
        # Every accepted finding carries a reason in the comment above it.
        reason = False
        for line in (ROOT / "scripts/dead-code-allow.txt").read_text().splitlines():
            if line.startswith("#"):
                reason = True
            elif line.strip():
                self.assertTrue(reason, f"{line}: no reason above it")
                self.assertRegex(line, r"^[A-Za-z0-9_./-]+\.go [A-Za-z0-9_.]+$")
            else:
                reason = False
        for line in (ROOT / "scripts/test-support-packages.txt").read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                self.assertTrue((ROOT / line).is_dir(), f"{line}: not a package directory")


if __name__ == "__main__":
    unittest.main()
