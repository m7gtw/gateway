#!/usr/bin/env python3
"""The official build carries the vendor's public licence key."""
import json
import pathlib
import os
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]


def workflow_jobs(name):
    """{job id: its block} of a workflow under .github/workflows."""
    text = (ROOT / ".github/workflows" / name).read_text()
    parts = re.split(r"(?m)^  ([a-z0-9-]+):\n", text.split("\njobs:\n", 1)[1])[1:]
    return dict(zip(parts[::2], parts[1::2]))


class TrustKeys(unittest.TestCase):
    def test_public_catalog_and_release_copy(self):
        catalog = json.loads((ROOT / "release/licensing/trust-keys.json").read_text())
        self.assertEqual(catalog["version"], 1)
        self.assertTrue(catalog["keys"], "at least one vendor public key")
        for kid, key in catalog["keys"].items():
            self.assertRegex(kid, r"^[A-Za-z0-9_-]{1,128}$")
            self.assertRegex(key, r"^[A-Za-z0-9_-]{43}$", "a raw base64url Ed25519 public key, never a private one")
        source = json.loads((ROOT / "internal/license/trust-keys.json").read_text())
        self.assertEqual(source, {"version": 1, "keys": {}}, "the repository's catalog stays empty: source builds and tests run unenforced")
        # The pull request's release candidate is what the merge publishes:
        # both of its build jobs hand the public key to the build scripts.
        jobs = workflow_jobs("pipeline.yml")
        for job, script in (("candidate-image", "scripts/build-release-image.sh"),
                            ("candidate-binaries", "scripts/build-release-binaries.sh")):
            self.assertIn("RELEASE_TRUST_KEYS: release/licensing/trust-keys.json", jobs[job],
                          f"{job} hands the public key to {script}")
            self.assertIn(script, jobs[job])
        deliver = (ROOT / ".github/workflows/deliver.yml").read_text()
        self.assertNotIn("scripts/build-release-image.sh", deliver, "the merge promotes the candidate's image, it builds none")
        for name in ("pipeline.yml", "deliver.yml"):
            self.assertNotIn("cp release/licensing/trust-keys.json", (ROOT / ".github/workflows" / name).read_text(),
                             "copying the key first leaves the tree modified, and the build refuses it")


class PublishApproval(unittest.TestCase):
    def test_only_the_promotion_writes_packages_in_its_environment(self):
        jobs = workflow_jobs("deliver.yml")
        writers = [name for name, body in jobs.items() if "packages: write" in body]
        self.assertEqual(writers, ["promote"], "only the promotion job writes packages")
        self.assertRegex(jobs["promote"], r"(?m)^    environment: \$\{\{ needs\.classify\.outputs\.environment \}\}$",
                         "it runs in the environment the classification picked (release waits for an approval)")


class OfficialBuild(unittest.TestCase):
    """scripts/build-release-image.sh with a stand-in docker: the key is in
    place while the image builds, the tree is clean before and after, and a
    modified tree is refused before the key is placed."""

    def setUp(self):
        self.dir = pathlib.Path(tempfile.mkdtemp(prefix="trust-keys-"))
        self.addCleanup(shutil.rmtree, self.dir)
        repo = self.dir / "repo"
        (repo / "scripts").mkdir(parents=True)
        (repo / "internal/license").mkdir(parents=True)
        (repo / "release/licensing").mkdir(parents=True)
        shutil.copy(ROOT / "scripts/build-release-image.sh", repo / "scripts/build-release-image.sh")
        (repo / "scripts/release-image.py").write_text("import sys\n")
        (repo / "internal/license/trust-keys.json").write_text('{"version": 1, "keys": {}}\n')
        (repo / "release/licensing/trust-keys.json").write_text('{"version": 1, "keys": {"k1": "official"}}\n')
        bin_dir = self.dir / "bin"
        bin_dir.mkdir()
        seen = self.dir / "seen.json"
        (bin_dir / "docker").write_text(f"#!/bin/sh\ncp internal/license/trust-keys.json {seen}\n")
        (bin_dir / "docker").chmod(0o755)
        for args in (["init", "-q"], ["add", "-A"], ["-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "base"]):
            subprocess.run(["git", *args], cwd=repo, check=True)
        self.repo, self.seen = repo, seen
        self.env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "BUILDX_BUILDER": "stand-in",
                    "RELEASE_TRUST_KEYS": "release/licensing/trust-keys.json"}

    def build(self):
        return subprocess.run(["sh", "scripts/build-release-image.sh", str(self.dir / "out")], cwd=self.repo,
                              env=self.env, capture_output=True, text=True, timeout=60)

    def test_the_key_is_in_the_image_and_the_tree_stays_clean(self):
        result = self.build()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("official", self.seen.read_text(), "the build saw the vendor key")
        status = subprocess.run(["git", "status", "--porcelain"], cwd=self.repo, capture_output=True, text=True).stdout
        self.assertEqual(status, "", "the key is restored after the build")

    def test_a_modified_tree_is_refused_before_the_key_is_placed(self):
        (self.repo / "stray.txt").write_text("x")
        result = self.build()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("clean commit", result.stderr)
        self.assertFalse(self.seen.exists(), "nothing was built")


if __name__ == "__main__":
    unittest.main()
