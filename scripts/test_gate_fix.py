#!/usr/bin/env python3
"""The fixers of the gate (scripts/gate_fix.py).

The list of fixers is held to the gate: every fixer names a real section and
a check that section runs, and every check of the gate that has a write mode
has a fixer or a stated reason. The runner itself is exercised on a scratch
repository: a planted unformatted Go file is fixed, a second run changes
nothing, and a file a tool cannot fix fails the run with its name while the
other fixers still run. Offline.
"""
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import re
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
import gate_records  # noqa: E402

CHECKS = (ROOT / "scripts/quality-gate-checks.sh").read_text(encoding="utf-8")
# A gate command that verifies a generated or formatted file: it has a
# write mode, so a tool can apply its fix.
VERIFIES = re.compile(r"(?:\s--check\b|\s-check\b|\scheck$|format:check|^gofmt -l\b|cmd/timeoutcheck$|cmd/testhygiene$|"
                      r"cmd/loggingcheck$|verify-docs\.py$|check-security-inputs\.py$|check-config-parity\.py$|"
                      r"check-release-content\.py)")


# A producer section (the console build, the documentation site) runs its
# commands from a function, so the gate can defer it until a later section
# needs its output: its commands are the function's.
FUNCTION = re.compile(r"^(gate_[a-z_]+)\(\) \{\n(.*?)^\}", re.M | re.S)


def section_commands():
    """{section: [command lines]} of the gate's checks script."""
    out = {}
    functions = dict(FUNCTION.findall(CHECKS))
    for name, _areas, body in gate_records.sections(CHECKS):
        lines = []
        expanded = []
        for line in body.splitlines():
            expanded += functions.get(line.strip(), line).splitlines()
        for line in expanded:
            line = line.strip()
            line = re.sub(r"^unformatted=\$\((.*)\)$", r"\1", line)
            if line.startswith(("python3 ", "go run ", "npm ", "gofmt ", "node ")):
                lines.append(line)
        out.setdefault(name, []).extend(lines)
    return out


class Registry(unittest.TestCase):
    def test_every_fixer_answers_a_check_of_its_section(self):
        commands = section_commands()
        for name, section, check, command, what in fix.FIXERS:
            with self.subTest(fixer=name):
                self.assertIn(section, commands, f"{name}: no gate section {section!r}")
                self.assertIn(check, commands[section], f"{name}: section {section!r} does not run {check!r}")
                self.assertTrue(what)
                self.assertTrue(command[0] in ("go", "npm", "gofmt") or (ROOT / command[1]).is_file(), command)

    def test_every_verifying_check_has_a_fixer_or_a_reason(self):
        fixed = {check for _name, _section, check, _command, _what in fix.FIXERS}
        missing = []
        for section, commands in section_commands().items():
            for command in commands:
                if VERIFIES.search(command) and command not in fixed and command not in fix.NOT_FIXABLE:
                    missing.append(f"{section}: {command}")
        self.assertEqual(missing, [], "a check with a write mode needs a fixer in scripts/gate_fix.py (FIXERS), or its reason in NOT_FIXABLE")
        # A reason for a check the gate no longer runs is stale.
        every = {command for commands in section_commands().values() for command in commands}
        self.assertEqual(sorted(set(fix.NOT_FIXABLE) - every), [])

    def test_a_planted_check_without_a_fixer_is_caught(self):
        planted = CHECKS.replace("go run ./cmd/loggingcheck\n", "go run ./cmd/loggingcheck\npython3 scripts/render-planted.py --check\n", 1)
        self.assertNotEqual(planted, CHECKS)
        with mock.patch.dict(globals(), {"CHECKS": planted}):
            commands = [c for cs in section_commands().values() for c in cs]
        self.assertIn("python3 scripts/render-planted.py --check", commands)
        self.assertTrue(VERIFIES.search("python3 scripts/render-planted.py --check"))
        self.assertNotIn("python3 scripts/render-planted.py --check", fix.NOT_FIXABLE)

    def test_the_gate_prints_the_fix_of_a_failed_section(self):
        self.assertIn('python3 scripts/gate_fix.py --hint "$section_name"', CHECKS)
        text = fix.hint("console format")
        self.assertIn("scripts/gate_fix.py", text)
        self.assertIn("npm --prefix web run format", text)
        self.assertEqual(fix.hint("Go round"), "")
        # The gate's entry point offers no fix mode: the fixers run as one
        # command in the isolated runner.
        entry = (ROOT / "scripts/quality-gate.sh").read_text(encoding="utf-8")
        self.assertNotIn("gate_fix.py", entry)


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
        self.assertIn("gate section 'Go static checks'", output)
        self.assertIn("1 fixer(s) could not finish: gofmt", output)
        # Every fixer ran, the ones after the failure included.
        self.assertEqual(len(ran), len(fix.FIXERS))

    def test_an_unknown_fixer_is_refused(self):
        status, output = self.run_fix("no such fixer")
        self.assertEqual(status, 2)
        self.assertIn("no fixer named", output)


if __name__ == "__main__":
    unittest.main()
