#!/usr/bin/env python3
"""No task ID in a commit message, a branch name or a pull request's title.

The public history describes the code, never the tracker that prompted a
change: a commit message, a branch name or a pull request title that carries
a task ID fails. The pattern is the public tree rules' own (task-id in
scripts/check-public-tree.py): a T or t and three digits, optionally followed
by three more after a dot, a hyphen or an underscore, also inside a
camelCase name, and a finding ID (F-, the task ID, a hyphen);
The built-in self-test exercises commit messages, branch names and titles. A pull request is squash-merged, so its title becomes the
commit message on main.

  check-task-ids.py [--root DIR] [--commits RANGE] [--branch NAME]... [--title TEXT]...

--commits RANGE   every commit `git log RANGE` lists, its whole message
                  (a pull request: BASE..HEAD)
--branch NAME     a branch name (a pull request: its head branch)
--title TEXT      a pull request's title

At least one of them is required. Exit status: 0 nothing found, 1 a task ID
found (each commit and line, the branch or the title is named with the ID),
2 no verdict (no input, an empty branch name or title, a range Git cannot
read).
"""
import argparse
import importlib.util
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent


def public_tree_pattern():
    """TASK_ID of scripts/check-public-tree.py, beside this file: one pattern
    for the files and the history."""
    spec = importlib.util.spec_from_file_location("check_public_tree", Path(__file__).resolve().parent / "check-public-tree.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.TASK_ID


TASK_ID = public_tree_pattern()


class NoVerdict(Exception):
    pass


def ids(text):
    return [m.group(0) for m in TASK_ID.finditer(text)]


def commit_findings(root, rev_range):
    """(sha, line number, ID) for every task ID in the messages of RANGE."""
    if not rev_range.strip():
        raise NoVerdict("an empty commit range")
    done = subprocess.run(["git", "log", "--format=%H%x1f%B%x1e", "--end-of-options", rev_range, "--"],
                          cwd=root, capture_output=True, text=True, errors="replace")
    if done.returncode != 0:
        raise NoVerdict(f"git log {rev_range} failed: {done.stderr.strip()[-300:]}")
    found, count = [], 0
    for record in done.stdout.split("\x1e"):
        record = record.strip("\n")
        if not record:
            continue
        count += 1
        sha, message = record.split("\x1f", 1)
        for number, line in enumerate(message.splitlines(), 1):
            for task in ids(line):
                found.append((sha, number, task))
    return found, count


def branch_findings(name):
    if not name.strip():
        raise NoVerdict("an empty branch name")
    return ids(name)


def title_findings(title):
    if not title.strip():
        raise NoVerdict("an empty pull request title")
    return ids(title)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="the Git checkout the range is read from")
    parser.add_argument("--commits", metavar="RANGE", help="check the messages of the commits of RANGE")
    parser.add_argument("--branch", metavar="NAME", action="append", default=[], help="check a branch name")
    parser.add_argument("--title", metavar="TEXT", action="append", default=[], help="check a pull request's title")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    if args.commits is None and not args.branch and not args.title:
        print("task IDs: nothing to check; give --commits RANGE, --branch NAME or --title TEXT", file=sys.stderr)
        return 2
    findings, counted = [], []
    try:
        if args.commits is not None:
            found, count = commit_findings(root, args.commits)
            findings += [f"commit {sha[:12]}: message line {number}: {task}" for sha, number, task in found]
            counted.append(f"{count} commit(s)")
        for name in args.branch:
            findings += [f"branch {name}: {task}" for task in branch_findings(name)]
        if args.branch:
            counted.append(f"{len(args.branch)} branch name(s)")
        for title in args.title:
            findings += [f"title {title!r}: {task}" for task in title_findings(title)]
        if args.title:
            counted.append(f"{len(args.title)} title(s)")
    except NoVerdict as error:
        print(f"task IDs: no verdict: {error}", file=sys.stderr)
        return 2
    if findings:
        print("\n".join(findings), file=sys.stderr)
        print(f"task IDs: {len(findings)} finding(s); a commit message, branch name or title describes the change, "
              "never a tracker entry (reword the commit or the title, rename the branch)", file=sys.stderr)
        return 1
    print(f"task IDs OK ({', '.join(counted)})")
    return 0


def _self_test():
    import os
    from pathlib import Path
    import shutil
    import subprocess
    import sys
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    SCRIPT = ROOT / "scripts/check-task-ids.py"

    check = sys.modules[__name__]

    T = "T"

    TASK = T + "316"

    CHILD = T + "316.001"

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

    suite = unittest.TestSuite([
        Titles('test_a_neutral_title_passes_and_an_id_fails'),
        Branches('test_a_neutral_branch_passes_and_an_id_fails'),
        Commits('test_an_id_in_the_subject_or_the_body_fails_with_commit_and_line'),
        Commits('test_an_unreadable_range_has_no_verdict'),
        Commits('test_clean_messages_pass'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
