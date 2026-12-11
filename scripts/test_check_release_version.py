#!/usr/bin/env python3
"""scripts/check-release-version.py: a release states one version everywhere.

Each test builds a small Git tree with the declared files and pins at one
version, then moves one of them and expects the check to name it; the real
tree must pass as it is.
"""

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_release_version", ROOT / "scripts/check-release-version.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

FILES = {
    "release/next-version": "1.2.3\n",
    "deploy/npx/package.json": json.dumps({"name": "m7gtw", "version": "1.2.3"}),
    "cmd/gateway/command.go": 'package main\n\nvar (\n\tversion  = "1.2.3"\n)\n',
    "api/openapi.yaml": "openapi: 3.1.0\ninfo:\n  title: m7gtw\n  version: 1.2.3\n",
    "deploy/helm/gateway/Chart.yaml": "apiVersion: v2\nname: gateway\nversion: 1.2.3\nappVersion: 1.2.3\n",
    "README.md": "git checkout v1.2.3\nexport GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:1.2.3\n",
    "docs/quickstart.md": "| `image_tag` | `1.2.3` | Image tag |\nthe chart `oci://ghcr.io/m7gtw/charts/gateway` 1.2.3\n"
                          '{"product":"m7gtw","version":"1.2.3","revision":"x"}\n',
    "docs/install-binary.md": "VERSION=1.2.3            # the release you install\n",
    "deploy/platforms/render/render.yaml": "image:\n  url: ghcr.io/m7gtw/gateway:1.2.3\n",
    "deploy/platforms/aws/variables.tf": 'variable "gateway_version" {\n  type    = string\n  default = "1.2.3"\n}\n'
                                         'variable "port" {\n  default = "8.0.0"\n}\n',
    ".do/deploy.template.yaml": "image:\n  tag: 1.2.3\n",
    # Records name other versions on purpose and are not read.
    "CHANGELOG.md": "## [1.0.0]\nghcr.io/m7gtw/gateway:1.0.0\n",
    "RELEASED.md": "# Releases\n\n## 1.2.3 (2026-12-11)\n",
    "release/notes/v1.0.0.md": "docker pull ghcr.io/m7gtw/gateway:1.0.0\n",
    "site/landing/src/content/blog/en/m7gtw-1-2-3.md": "---\ntitle: m7gtw 1.2.3\ndraft: false\n---\n",
}


class Check(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        for path, text in FILES.items():
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text, encoding="utf-8")
        git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
        subprocess.run(["git", "init", "-q"], cwd=self.root, check=True)
        subprocess.run(["git", "add", "-A"], cwd=self.root, check=True)
        subprocess.run([*git, "commit", "-qm", "tree"], cwd=self.root, check=True)

    def tearDown(self):
        self.tmp.cleanup()

    def edit(self, path, old, new):
        file = self.root / path
        text = file.read_text(encoding="utf-8")
        self.assertIn(old, text)
        file.write_text(text.replace(old, new, 1), encoding="utf-8")

    def run_check(self, *argv):
        return check.main(list(argv), root=self.root)

    def test_one_version_everywhere_passes(self):
        self.assertEqual(self.run_check(), 0)

    def test_each_declared_file_that_disagrees_is_named(self):
        for path, old, new in [
            ("deploy/npx/package.json", '"1.2.3"', '"1.2.2"'),
            ("cmd/gateway/command.go", '"1.2.3"', '"1.2.2"'),
            ("api/openapi.yaml", "version: 1.2.3", "version: 1.2.2"),
            ("deploy/helm/gateway/Chart.yaml", "\nversion: 1.2.3", "\nversion: 1.2.2"),
            ("deploy/helm/gateway/Chart.yaml", "appVersion: 1.2.3", "appVersion: 1.2.2"),
        ]:
            with self.subTest(path=path, field=old):
                self.edit(path, old, new)
                problems = check.declared_problems(self.root, "1.2.3")
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(path, problems[0])
                self.edit(path, new, old)

    def test_a_bump_of_next_version_alone_fails(self):
        (self.root / "release/next-version").write_text("1.2.4\n", encoding="utf-8")
        self.assertEqual(self.run_check(), 1)
        problems = check.declared_problems(self.root, "1.2.4") + check.pin_problems(self.root, "1.2.4")
        named = {p.split(":")[1].strip().split()[0] for p in problems}
        self.assertTrue({"deploy/npx/package.json", "cmd/gateway/command.go", "README.md",
                         "docs/quickstart.md", "docs/install-binary.md", "deploy/platforms/render/render.yaml",
                         "deploy/platforms/aws/variables.tf", ".do/deploy.template.yaml"} <= named, named)

    def test_each_kind_of_pin_that_names_an_older_release_is_named(self):
        for path, old, new in [
            ("README.md", "git checkout v1.2.3", "git checkout v1.2.0"),
            ("README.md", "gateway:1.2.3", "gateway:1.2.0"),
            ("docs/quickstart.md", "`1.2.3` | Image", "`1.2.0` | Image"),
            ("docs/quickstart.md", "gateway` 1.2.3", "gateway` 1.2.0"),
            ("docs/quickstart.md", '"version":"1.2.3"', '"version":"1.2.0"'),
            ("docs/install-binary.md", "VERSION=1.2.3", "VERSION=1.2.0"),
            ("deploy/platforms/render/render.yaml", "gateway:1.2.3", "gateway:1.2.0"),
            ("deploy/platforms/aws/variables.tf", 'default = "1.2.3"', 'default = "1.2.0"'),
            (".do/deploy.template.yaml", "tag: 1.2.3", "tag: 1.2.0"),
        ]:
            with self.subTest(path=path, pin=old):
                self.edit(path, old, new)
                problems = check.pin_problems(self.root, "1.2.3")
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(path, problems[0])
                self.assertIn("names 1.2.0", problems[0])
                self.edit(path, new, old)

    def test_records_and_unrelated_values_are_not_pins(self):
        # CHANGELOG, RELEASED and release notes name older versions; a
        # Terraform default of another variable is not the release.
        self.assertEqual(check.pin_problems(self.root, "1.2.3"), [])

    def test_a_missing_or_malformed_next_version_stops(self):
        (self.root / "release/next-version").write_text("v1.2\n", encoding="utf-8")
        with self.assertRaises(SystemExit):
            self.run_check()
        (self.root / "release/next-version").unlink()
        with self.assertRaises(SystemExit):
            self.run_check()

    def test_recorded_waits_for_the_tag_then_needs_the_section_and_the_post(self):
        self.assertEqual(self.run_check("--recorded"), 0)  # not tagged: nothing to record yet
        subprocess.run(["git", "tag", "v1.2.3"], cwd=self.root, check=True)
        self.assertEqual(self.run_check("--recorded"), 0)
        self.edit("RELEASED.md", "## 1.2.3 (", "## 1.2.2 (")
        problems = check.recorded_problems(self.root, "1.2.3")
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("RELEASED.md", problems[0])
        self.edit("RELEASED.md", "## 1.2.2 (", "## 1.2.3 (")
        self.edit("site/landing/src/content/blog/en/m7gtw-1-2-3.md", "draft: false", "draft: true")
        self.assertIn("still a draft", check.recorded_problems(self.root, "1.2.3")[0])
        (self.root / "site/landing/src/content/blog/en/m7gtw-1-2-3.md").unlink()
        self.assertIn("is missing", check.recorded_problems(self.root, "1.2.3")[0])
        self.assertEqual(self.run_check("--recorded"), 1)

    def test_usage(self):
        self.assertEqual(self.run_check("--other"), 2)

    def test_the_repository_passes(self):
        done = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/check-release-version.py")],
                              cwd=ROOT, capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == "__main__":
    unittest.main()
