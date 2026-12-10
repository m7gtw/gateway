#!/usr/bin/env python3
"""Contracts of scripts/backport.sh: a release line is opened from the
newest final tag of its major.minor, fixes are cherry-picked with -x, no
gate runs here (the pull request's CI is the gate), and nothing is pushed."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("backport.sh")


def git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True).stdout.strip()


class Backport(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)
        self.origin = self.dir / "origin.git"
        subprocess.run(["git", "init", "-q", "--bare", "-b", "main", str(self.origin)], check=True)
        self.repo = self.dir / "work"
        subprocess.run(["git", "clone", "-q", str(self.origin), str(self.repo)], check=True, capture_output=True)
        for k, v in {"user.name": "t", "user.email": "t@example.com", "commit.gpgsign": "false", "tag.gpgsign": "false"}.items():
            git(self.repo, "config", k, v)
        (self.repo / "scripts").mkdir()
        (self.repo / "scripts/quality-gate.sh").write_text("echo gate-ran > gate.out\n")
        (self.repo / ".gitignore").write_text("gate.out\n")
        (self.repo / "app.txt").write_text("v1\n")
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "-m", "base")
        git(self.repo, "tag", "v1.4.0")
        (self.repo / "app.txt").write_text("v1\npatch\n")
        git(self.repo, "commit", "-q", "-am", "fix one")
        git(self.repo, "tag", "v1.4.1")
        (self.repo / "feature.txt").write_text("new\n")
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "-m", "feature on main")
        (self.repo / "app.txt").write_text("v1\npatch\nsecurity\n")
        git(self.repo, "commit", "-q", "-am", "security fix")
        self.fix = git(self.repo, "rev-parse", "HEAD")
        git(self.repo, "push", "-q", "origin", "main", "--tags")

    def run_backport(self, *args):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1")
        return subprocess.run(["sh", str(SCRIPT), *args], cwd=self.repo, capture_output=True, text=True, env=env)

    def test_opens_line_from_newest_final_tag_and_cherry_picks(self):
        out = self.run_backport("1.4", self.fix)
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertIn("opened release/1.4 from v1.4.1", out.stdout)
        self.assertEqual(git(self.repo, "branch", "--show-current"), "release/1.4")
        self.assertIn("(cherry picked from commit " + self.fix + ")", git(self.repo, "log", "-1", "--format=%B"))
        self.assertEqual((self.repo / "app.txt").read_text(), "v1\npatch\nsecurity\n")
        self.assertFalse((self.repo / "feature.txt").exists(), "a feature of main reached the line")
        self.assertFalse((self.repo / "gate.out").exists(), "a gate ran on this machine")
        # Nothing was pushed.
        self.assertEqual(subprocess.run(["git", "-C", str(self.origin), "rev-parse", "--verify", "-q", "release/1.4"],
                                        capture_output=True).returncode, 1)

    def test_refuses_bad_lines_dirty_trees_and_missing_tags(self):
        for bad in ["1", "1.4.2", "v1.4", "1..4", ".4"]:
            self.assertEqual(self.run_backport(bad, self.fix).returncode, 2, bad)
        self.assertEqual(self.run_backport("1.4").returncode, 2)
        missing = self.run_backport("2.0", self.fix)
        self.assertEqual(missing.returncode, 1)
        self.assertIn("no final v2.0.* tag", missing.stderr)
        (self.repo / "app.txt").write_text("dirty\n")
        dirty = self.run_backport("1.4", self.fix)
        self.assertEqual(dirty.returncode, 1)
        self.assertIn("working tree has changes", dirty.stderr)


if __name__ == "__main__":
    unittest.main()
