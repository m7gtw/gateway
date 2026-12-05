#!/usr/bin/env python3
"""Contracts of scripts/new-ee-module.py."""
import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("new_ee_module", Path(__file__).with_name("new-ee-module.py"))
gen = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gen)

WIRING = 'package x\n\nimport (\n\t_ "github.com/m7gtw/gateway/ee/alpha"\n\t_ "github.com/m7gtw/gateway/ee/delta"\n)\n'


class NewEEModule(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        for w in gen.WIRING:
            (self.root / w).parent.mkdir(parents=True, exist_ok=True)
            (self.root / w).write_text(WIRING)

    def tearDown(self):
        self.tmp.cleanup()

    def test_creates_the_module_and_links_it_in_order(self):
        self.assertEqual(gen.main(["charlie", "--flag", "charlie_reports", "--root", str(self.root)]), 0)
        src = (self.root / "ee/charlie/charlie.go").read_text()
        self.assertIn('const flag = "charlie_reports"', src)
        self.assertIn('"GET /api/admin/charlie-reports"', src)
        self.assertIn("eehooks.AdminRoutes = append", src)
        self.assertTrue((self.root / "ee/charlie/charlie_test.go").is_file())
        for w in gen.WIRING:
            lines = [l for l in (self.root / w).read_text().splitlines() if "/ee/" in l]
            self.assertEqual([l.split("/ee/")[1].rstrip('"') for l in lines], ["alpha", "charlie", "delta"])
        # Linking twice adds nothing.
        self.assertFalse(gen.wire(self.root / gen.WIRING[0], "charlie"))

    def test_appends_after_the_last_import(self):
        self.assertEqual(gen.main(["zulu", "--flag", "zulu_x", "--root", str(self.root)]), 0)
        lines = [l for l in (self.root / gen.WIRING[1]).read_text().splitlines() if "/ee/" in l]
        self.assertEqual(lines[-1], '\t_ "github.com/m7gtw/gateway/ee/zulu"')

    def test_refuses_bad_names_flags_and_existing_modules(self):
        for name in ["Bad", "a", "has-dash", "9lead"]:
            self.assertEqual(gen.main([name, "--flag", "ok_flag", "--root", str(self.root)]), 2, name)
        self.assertEqual(gen.main(["fine", "--flag", "Bad-Flag", "--root", str(self.root)]), 2)
        (self.root / "ee/exists").mkdir(parents=True)
        self.assertEqual(gen.main(["exists", "--flag", "exists_x", "--root", str(self.root)]), 1)
        (self.root / gen.WIRING[2]).unlink()
        self.assertEqual(gen.main(["other", "--flag", "other_x", "--root", str(self.root)]), 1)


if __name__ == "__main__":
    unittest.main()
