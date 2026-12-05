#!/usr/bin/env python3
"""The official build carries the vendor's public licence key."""
import json
import pathlib
import re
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
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        copy = workflow.find("cp release/licensing/trust-keys.json internal/license/trust-keys.json")
        build = workflow.find("scripts/build-release-image.sh")
        self.assertTrue(0 <= copy < build, "the release copies the public key before it builds")


if __name__ == "__main__":
    unittest.main()
