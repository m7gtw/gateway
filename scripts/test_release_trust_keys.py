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
        # The pull request's release build makes what a tag publishes.
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        self.assertIn("RELEASE_TRUST_KEYS=release/licensing/trust-keys.json scripts/build-release-image.sh", workflow,
                      "the release build hands the public key to the build script")
        self.assertIn("RELEASE_TRUST_KEYS=release/licensing/trust-keys.json scripts/build-release-binaries.sh", workflow)
        self.assertNotIn("scripts/build-release-", (ROOT / ".github/workflows/release.yml").read_text(),
                         "the tag builds nothing again")
        self.assertNotIn("cp release/licensing/trust-keys.json", workflow,
                         "copying the key first leaves the tree modified, and the build refuses it")


class PublishApproval(unittest.TestCase):
    def test_only_the_publish_job_runs_in_the_release_environment(self):
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        jobs = re.split(r"(?m)^  ([a-z-]+):\n", workflow.split("\njobs:\n", 1)[1])[1:]
        environments = {name: re.search(r"(?m)^    environment: (\S+)", body) for name, body in zip(jobs[::2], jobs[1::2])}
        self.assertEqual(environments["publish"] and environments["publish"].group(1), "release",
                         "publishing waits for an approval in the protected release environment")
        writers = [name for name, body in zip(jobs[::2], jobs[1::2]) if "packages: write" in body]
        self.assertEqual(writers, ["publish"], "only the approved job writes packages")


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
