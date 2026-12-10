#!/usr/bin/env python3
"""scripts/browser-suite-needed.py: which changes run the browser suite on a
pull request. Offline: the selection map is the real one, the console
preview's packages are planted."""

import importlib.util
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
spec = importlib.util.spec_from_file_location("browser_suite_needed", ROOT / "scripts/browser-suite-needed.py")
needed = importlib.util.module_from_spec(spec)
spec.loader.exec_module(needed)

DIRS = {"cmd/console-preview", "internal/gateway", "web"}


class Needed(unittest.TestCase):
    def test_console_site_and_preview_changes_run_it(self):
        for path in ("web/src/main.ts", "web/tests/browser/evals.spec.mjs", "internal/gateway/admin.go",
                     "cmd/console-preview/main.go"):
            with self.subTest(path=path):
                self.assertTrue(needed.needed([path], DIRS))

    def test_other_changes_do_not(self):
        for path in ("scripts/release-evidence.py", "internal/store/quota.go", "docs/ci.md", "deploy/helm/gateway/values.yaml"):
            with self.subTest(path=path):
                self.assertFalse(needed.needed([path], DIRS), path)

    def test_an_unknown_path_runs_it(self):
        self.assertTrue(needed.needed(["no-rule-knows/this.file"], DIRS))


if __name__ == "__main__":
    unittest.main()
