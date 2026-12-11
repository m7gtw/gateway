#!/usr/bin/env python3
"""scripts/site-paths.py: the pull request builds the site exactly when the
deploy would.

The paths are read from the real deploy workflow; matching is checked on a
small Git tree with a change inside and outside them.
"""

import contextlib
import importlib.util
import io
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("site_paths", ROOT / "scripts/site-paths.py")
site = importlib.util.module_from_spec(spec)
spec.loader.exec_module(site)

DEPLOY = (ROOT / ".github/workflows/deploy-site.yml").read_text(encoding="utf-8")
CI = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")


class Paths(unittest.TestCase):
    def test_reads_every_path_of_the_deploy_workflow(self):
        paths = site.deploy_paths(DEPLOY)
        listed = re.findall(r'^      - "([^"]+)"$', DEPLOY.split("\n  workflow_dispatch:", 1)[0], re.M)
        self.assertEqual(paths, listed)
        for path in ("docs/**", "site/**", "CHANGELOG.md", ".github/workflows/deploy-site.yml"):
            self.assertIn(path, paths)

    def test_matching(self):
        patterns = ["docs/**", "CHANGELOG.md"]
        self.assertTrue(site.matches("docs/a.md", patterns))
        self.assertTrue(site.matches("docs/x/y.png", patterns))
        self.assertTrue(site.matches("CHANGELOG.md", patterns))
        self.assertFalse(site.matches("docs-site/a.md", patterns))
        self.assertFalse(site.matches("internal/docs/a.md", patterns))
        self.assertFalse(site.matches("CHANGELOG.md.bak", patterns))

    def test_an_unknown_pattern_shape_stops(self):
        for bad in ('"docs/*.md"', '"**/*.md"', '""'):
            text = DEPLOY.replace('      - "CHANGELOG.md"', f"      - {bad}", 1)
            with self.subTest(bad=bad), self.assertRaises(SystemExit):
                site.deploy_paths(text)
        with self.assertRaises(SystemExit):
            site.deploy_paths("on:\n  push:\n    branches: [main]\njobs:\n")

    def test_the_ci_job_reads_the_paths_from_the_script(self):
        job = CI.split("\n  site:\n", 1)[1].split("\n  security-scan:\n", 1)[0]
        self.assertIn('python3 -I scripts/site-paths.py "$BASE" HEAD', job)
        self.assertIn("sh scripts/build-site.sh", job)
        self.assertIn("name: Site build (when the change touches it)", job)
        # Every build step waits for the answer; nothing builds when it is skip.
        steps = re.split(r"(?m)^      - ", job)[2:]
        for step in steps[1:]:
            self.assertIn("if: steps.touch.outputs.build == 'build'", step, step.splitlines()[0])


class Changed(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        (self.root / ".github/workflows").mkdir(parents=True)
        (self.root / ".github/workflows/deploy-site.yml").write_text(DEPLOY, encoding="utf-8")
        (self.root / "internal").mkdir()
        (self.root / "internal/a.go").write_text("package a\n", encoding="utf-8")
        self.git("init", "-q")
        self.commit("base")

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args],
                              cwd=self.root, check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-qm", message)
        return self.git("rev-parse", "HEAD")

    def answer(self, base, head):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(site.main([base, head], root=self.root), 0)
        return out.getvalue().strip()

    def test_build_only_when_a_site_path_changed(self):
        base = self.git("rev-parse", "HEAD")
        (self.root / "internal/a.go").write_text("package a\n\nvar x = 1\n", encoding="utf-8")
        code_only = self.commit("code")
        self.assertEqual(site.changed(base, code_only, self.root), ["internal/a.go"])
        self.assertEqual(self.answer(base, code_only), "skip")
        (self.root / "site/landing/src/content/blog/en").mkdir(parents=True)
        (self.root / "site/landing/src/content/blog/en/post.md").write_text("---\ntitle: x\n---\n", encoding="utf-8")
        with_site = self.commit("post")
        self.assertEqual(self.answer(code_only, with_site), "build")
        self.assertEqual(self.answer(base, with_site), "build")

    def test_usage(self):
        self.assertEqual(site.main(["only-one"], root=self.root), 2)


if __name__ == "__main__":
    unittest.main()
