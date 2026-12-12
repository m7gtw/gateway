#!/usr/bin/env python3
"""The fixers (scripts/gate_fix.py).

Every fixer names a check the static job runs (scripts/ci/static.sh). The
runner itself is exercised on a scratch
repository: a planted unformatted Go file is fixed, a second run changes
nothing, and a file a tool cannot fix fails the run with its name while the
other fixers still run. Offline.
"""
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
spec = importlib.util.spec_from_file_location("gate_fix", ROOT / "scripts/gate_fix.py")
fix = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fix)
STATIC = (ROOT / "scripts/ci/static.sh").read_text(encoding="utf-8")


class Registry(unittest.TestCase):
    def test_every_fixer_answers_a_check_the_static_job_runs(self):
        checks = STATIC.replace("try env ", "try ")
        for name, check, command, what in fix.FIXERS:
            with self.subTest(fixer=name):
                self.assertTrue(f"try {check}\n" in checks or f"$({check})" in checks,
                                f"{name}: scripts/ci/static.sh does not run {check!r}")
                self.assertTrue(what)
                self.assertTrue(command[0] in ("go", "npm", "gofmt") or (ROOT / command[1]).is_file(), command)


def git(root, *args):
    subprocess.run(["git", *args], cwd=root, check=True, capture_output=True,
                   env=dict(os.environ, GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.invalid",
                            GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.invalid"))


class Fixers(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="gate-fix-"))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        for name in ("cmd/tool", "internal", "api", "web", "scripts"):
            (self.root / name).mkdir(parents=True)
        (self.root / "cmd/tool/main.go").write_text("package main\n\nfunc main() {}\n")
        (self.root / "internal/keep.go").write_text("package internal\n")
        git(self.root, "init", "-q", "-b", "main")
        git(self.root, "add", "-A")
        git(self.root, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base")

    def run_fix(self, *only):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = fix.main(["--root", str(self.root), *[arg for name in only for arg in ("--only", name)]])
        return status, out.getvalue() + err.getvalue()

    def test_a_planted_unformatted_file_is_fixed_and_a_second_run_changes_nothing(self):
        (self.root / "cmd/tool/main.go").write_text("package main\n\nfunc main() {\nprintln(  1 )\n}\n")
        # Before: the gate's own format check fails on the planted file.
        listed = subprocess.run(["gofmt", "-l", "cmd"], cwd=self.root, capture_output=True, text=True).stdout
        self.assertEqual(listed.strip(), "cmd/tool/main.go")
        status, output = self.run_fix("gofmt")
        self.assertEqual(status, 0, output)
        self.assertEqual(subprocess.run(["gofmt", "-l", "cmd"], cwd=self.root, capture_output=True, text=True).stdout, "")
        self.assertIn("1 file(s) changed", output)
        self.assertIn("cmd/tool/main.go", output)
        snapshot = {p: p.read_bytes() for p in self.root.rglob("*") if p.is_file() and ".git" not in p.parts}
        status, output = self.run_fix("gofmt")
        self.assertEqual(status, 0, output)
        self.assertEqual({p: p.read_bytes() for p in snapshot}, snapshot)
        self.assertIn("nothing needed fixing", output)

    def test_what_a_tool_cannot_fix_fails_with_its_name_and_the_rest_still_runs(self):
        (self.root / "cmd/tool/main.go").write_text("package main\n\nfunc main() {\n")
        (self.root / "internal/keep.go").write_text("package internal\nvar  x = 1\n")
        ran = []
        real = subprocess.run

        def recording(command, **kw):
            if kw.get("cwd") == self.root and command[0] != "git":
                ran.append(command[0])
                if command[0] != "gofmt":
                    return subprocess.CompletedProcess(command, 0)
            return real(command, **kw)

        with mock.patch.object(fix.subprocess, "run", recording), mock.patch.object(fix, "NEEDS", {}):
            status, output = self.run_fix()
        self.assertEqual(status, 1)
        self.assertIn("fix: gofmt FAILED", output)
        self.assertIn("1 fixer(s) could not finish: gofmt", output)
        # Every fixer ran, the ones after the failure included.
        self.assertEqual(len(ran), len(fix.FIXERS))

    def test_an_unknown_fixer_is_refused(self):
        status, output = self.run_fix("no such fixer")
        self.assertEqual(status, 2)
        self.assertIn("no fixer named", output)


if __name__ == "__main__":
    unittest.main()
