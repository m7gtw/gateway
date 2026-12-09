#!/usr/bin/env python3
"""scripts/check-task-ids.py finds task IDs in commit messages, branch names
and pull request titles with the public tree rules' pattern, passes plain
text and fails closed.

The IDs are assembled from parts, so this file holds none itself.
"""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/check-task-ids.py"
spec = importlib.util.spec_from_file_location("check_task_ids", SCRIPT)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

T = "T"
TASK = T + "316"
CHILD = T + "316.001"

# A Git that reads no configuration of this machine.
GIT_ENV = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": "/nonexistent", "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@example.com",
           "GIT_COMMITTER_NAME": "a", "GIT_COMMITTER_EMAIL": "a@example.com", "LC_ALL": "C"}


class Repo:
    def __init__(self):
        self.root = Path(tempfile.mkdtemp(prefix="task-ids-"))
        self.git("init", "-q", "-b", "main")
        self.base = self.commit("Initial commit")

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, env=GIT_ENV, capture_output=True, text=True,
                              check=True).stdout.strip()

    def commit(self, message):
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def run(self, *args):
        done = subprocess.run([sys.executable, "-I", str(SCRIPT), "--root", str(self.root), *args], env=GIT_ENV,
                              capture_output=True, text=True)
        return done.returncode, done.stdout + done.stderr

    def check(self, *args):
        """main() on this repository, for the exit status alone."""
        saved = os.environ.copy()
        os.environ.clear()
        os.environ.update(GIT_ENV)
        try:
            return check.main(["--root", str(self.root), *args])
        finally:
            os.environ.clear()
            os.environ.update(saved)


class Pattern(unittest.TestCase):
    def test_matches_an_id_and_a_child_id_as_whole_words(self):
        self.assertEqual(check.ids(f"fix: retry ({TASK})"), [TASK])
        self.assertEqual(check.ids(f"{CHILD}: the store"), [CHILD])
        self.assertEqual(check.ids(f"{TASK}-prep"), [TASK])
        self.assertEqual(check.ids(f"feature/{CHILD}/a"), [CHILD])
        self.assertEqual(check.ids(f"{TASK} and {T}177"), [TASK, T + "177"])
        # The public tree rules' pattern: lowercase, other separators, a
        # camelCase name, a finding ID.
        self.assertEqual(check.ids(T.lower() + "316-prep"), [T.lower() + "316"])
        self.assertEqual(check.ids(TASK + "x"), [TASK])
        self.assertEqual(check.ids("fix_" + T.lower() + "316_001"), [T.lower() + "316_001"])
        self.assertEqual(check.ids("TestRetry" + TASK + "Budget"), [TASK])
        self.assertEqual(check.ids("F-" + TASK + "-02"), ["F-" + TASK + "-"])

    def test_the_pattern_is_the_public_tree_rules(self):
        spec = importlib.util.spec_from_file_location("check_public_tree", ROOT / "scripts/check-public-tree.py")
        tree = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(tree)
        self.assertEqual(check.TASK_ID.pattern, tree.TASK_ID.pattern)

    def test_passes_what_is_not_an_id(self):
        for text in ("Fix the retry of a stream", T + "31", T + "3160", "A" + TASK, "HTTP 503 after 300 ms",
                     "TLS 1.3", "RFC 7231", ""):
            with self.subTest(text=text):
                self.assertEqual(check.ids(text), [])


class Commits(unittest.TestCase):
    def setUp(self):
        self.repo = Repo()
        self.addCleanup(shutil.rmtree, self.repo.root, True)

    def test_clean_messages_pass(self):
        self.repo.commit("Retry a stream that the provider closed early\n\nThe body says why.")
        status, out = self.repo.run("--commits", f"{self.repo.base}..HEAD")
        self.assertEqual(status, 0, out)
        self.assertIn("task IDs OK (1 commit(s))", out)

    def test_an_id_in_the_subject_or_the_body_fails_with_commit_and_line(self):
        first = self.repo.commit(f"{TASK}: retry a stream")
        second = self.repo.commit(f"Retry a stream\n\nPart of {CHILD}.")
        status, out = self.repo.run("--commits", f"{self.repo.base}..HEAD")
        self.assertEqual(status, 1, out)
        self.assertIn(f"commit {first[:12]}: message line 1: {TASK}", out)
        self.assertIn(f"commit {second[:12]}: message line 3: {CHILD}", out)
        self.assertIn("2 finding(s)", out)

    def test_only_the_range_is_read(self):
        self.repo.commit(f"{TASK}: before the base")
        base = self.repo.commit("A clean base")
        self.repo.commit("A clean change")
        self.assertEqual(self.repo.check("--commits", f"{base}..HEAD"), 0)

    def test_an_empty_range_passes(self):
        status, out = self.repo.run("--commits", "HEAD..HEAD")
        self.assertEqual(status, 0, out)
        self.assertIn("0 commit(s)", out)

    def test_an_unreadable_range_has_no_verdict(self):
        for rev_range in ("0" * 40 + "..HEAD", "no-such-branch..HEAD", "--all", " "):
            with self.subTest(rev_range=rev_range):
                status, out = self.repo.run(f"--commits={rev_range}")
                self.assertEqual(status, 2, out)
                self.assertIn("no verdict", out)


class Branches(unittest.TestCase):
    def setUp(self):
        self.repo = Repo()
        self.addCleanup(shutil.rmtree, self.repo.root, True)

    def test_a_neutral_branch_passes_and_an_id_fails(self):
        self.assertEqual(self.repo.check("--branch", "fix/stream-retry"), 0)
        status, out = self.repo.run("--branch", f"feat/{TASK}-retry")
        self.assertEqual(status, 1, out)
        self.assertIn(f"branch feat/{TASK}-retry: {TASK}", out)

    def test_commits_and_branch_together(self):
        self.repo.commit("A clean change")
        status, out = self.repo.run("--commits", f"{self.repo.base}..HEAD", "--branch", "fix/stream-retry")
        self.assertEqual(status, 0, out)
        self.assertIn("1 commit(s), 1 branch name(s)", out)
        self.assertEqual(self.repo.check("--commits", f"{self.repo.base}..HEAD", "--branch", CHILD), 1)

    def test_an_empty_branch_or_no_input_has_no_verdict(self):
        self.assertEqual(self.repo.check("--branch", ""), 2)
        self.assertEqual(self.repo.check(), 2)


class Titles(unittest.TestCase):
    """A pull request is squash-merged: its title is the commit on main."""

    def setUp(self):
        self.repo = Repo()
        self.addCleanup(shutil.rmtree, self.repo.root, True)

    def test_a_neutral_title_passes_and_an_id_fails(self):
        self.assertEqual(self.repo.check("--title", "Retry a stream after a reset"), 0)
        status, out = self.repo.run("--title", f"Retry a stream ({T.lower()}316)")
        self.assertEqual(status, 1, out)
        self.assertIn(f"{T.lower()}316", out)

    def test_title_with_commits_and_branch(self):
        self.repo.commit("A clean change")
        status, out = self.repo.run("--commits", f"{self.repo.base}..HEAD", "--branch", "fix/stream-retry",
                                    "--title", "Retry a stream")
        self.assertEqual(status, 0, out)
        self.assertIn("1 commit(s), 1 branch name(s), 1 title(s)", out)

    def test_an_empty_title_has_no_verdict(self):
        self.assertEqual(self.repo.check("--title", " "), 2)


if __name__ == "__main__":
    unittest.main()
