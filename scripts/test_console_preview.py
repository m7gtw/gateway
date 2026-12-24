"""Hermetic checks for the console preview's stale-bundle guard."""

import os
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from console_preview import stale_build_input  # noqa: E402

INPUTS = ("src/nested/App.tsx", "public/api-docs.js", "index.html", "vite.config.ts", "tsconfig.json",
          "package.json", "package-lock.json", "scripts/copy-swagger.mjs",
          "scripts/copy-endpoint-catalog.mjs")


def touch(path, mtime):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("x")
    os.utime(path, (mtime, mtime))


class StaleBuildInputTest(unittest.TestCase):
    def test_missing_bundle_is_stale(self):
        with tempfile.TemporaryDirectory() as tmp:
            touch(Path(tmp) / "src" / "App.tsx", 100)
            self.assertEqual(stale_build_input(Path(tmp)), "web/dist is missing")

    def test_fresh_bundle_passes(self):
        with tempfile.TemporaryDirectory() as tmp:
            web = Path(tmp)
            for name in INPUTS:
                touch(web / name, 100)
            touch(web / "dist" / "asset-manifest.json", 200)
            self.assertIsNone(stale_build_input(web))

    def test_each_input_newer_than_the_bundle_is_reported(self):
        for name in INPUTS:
            with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                web = Path(tmp)
                touch(web / "dist" / "asset-manifest.json", 200)
                touch(web / name, 300)
                self.assertEqual(stale_build_input(web), "web/dist is older than web/" + name)

    def test_files_outside_the_build_inputs_are_ignored(self):
        with tempfile.TemporaryDirectory() as tmp:
            web = Path(tmp)
            touch(web / "dist" / "asset-manifest.json", 200)
            touch(web / "tests" / "browser" / "a.spec.mjs", 300)
            touch(web / "tsconfig.tsbuildinfo", 300)
            self.assertIsNone(stale_build_input(web))


if __name__ == "__main__":
    unittest.main()
