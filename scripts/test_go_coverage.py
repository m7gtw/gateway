#!/usr/bin/env python3
"""Contracts of scripts/go-coverage.py: merging and per-package totals."""
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("go_coverage", Path(__file__).with_name("go-coverage.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class GoCoverage(unittest.TestCase):
    def run_on(self, profiles):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            (base / "profiles").mkdir()
            for name, text in profiles.items():
                (base / "profiles" / name).write_text(text)
            err = io.StringIO()
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
                status = module.main([str(base / "profiles"), "--merged", str(base / "merged.out"),
                                      "--markdown", str(base / "summary.md"), "--json", str(base / "summary.json")])
            if status:
                return status, err.getvalue(), None, None
            return (status, (base / "merged.out").read_text(), (base / "summary.md").read_text(),
                    json.loads((base / "summary.json").read_text()))

    def test_gateway_groups_merge_into_one_package(self):
        # Two groups of the same package: a block either group covered counts once.
        status, merged, summary, data = self.run_on({
            "gateway-001.out": "mode: set\ngithub.com/m7gtw/gateway/internal/gateway/a.go:1.1,2.2 3 1\ngithub.com/m7gtw/gateway/internal/gateway/a.go:3.1,4.2 2 0\n",
            "gateway-002.out": "mode: set\ngithub.com/m7gtw/gateway/internal/gateway/a.go:1.1,2.2 3 0\ngithub.com/m7gtw/gateway/internal/gateway/a.go:3.1,4.2 2 1\n",
            "packages.out": "mode: set\ngithub.com/m7gtw/gateway/internal/config/c.go:1.1,2.2 4 0\ngithub.com/m7gtw/gateway/internal/config/c.go:3.1,4.2 1 1\n",
        })
        self.assertEqual(status, 0)
        self.assertEqual(data["github.com/m7gtw/gateway/internal/gateway"], {"statements": 5, "covered": 5, "percent": 100.0})
        self.assertEqual(data["github.com/m7gtw/gateway/internal/config"], {"statements": 5, "covered": 1, "percent": 20.0})
        self.assertEqual(merged.splitlines()[0], "mode: set")
        self.assertEqual(len(merged.splitlines()), 5)
        self.assertIn("total **60.0%** of 10 statements", summary)
        self.assertIn("| `github.com/m7gtw/gateway/internal/gateway` | 5 | 5 | 100.0% |", summary)

    def test_count_mode_adds_runs(self):
        status, merged, _, _ = self.run_on({
            "a.out": "mode: atomic\nm/p/f.go:1.1,2.2 1 2\n", "b.out": "mode: atomic\nm/p/f.go:1.1,2.2 1 3\n"})
        self.assertEqual(status, 0)
        self.assertIn("m/p/f.go:1.1,2.2 1 5", merged)

    def test_inconsistent_or_malformed_profiles_fail(self):
        for profiles in ({"a.out": "mode: set\nm/p/f.go:1.1,2.2 1 1\n", "b.out": "mode: atomic\nm/p/f.go:1.1,2.2 1 1\n"},
                         {"a.out": "m/p/f.go:1.1,2.2 1 1\n"},
                         {"a.out": "mode: set\nnot a block\n"},
                         {"a.out": "mode: set\nm/p/f.go:1.1,2.2 1 1\n", "b.out": "mode: set\nm/p/f.go:1.1,2.2 2 1\n"},
                         {}):
            status, error, _, _ = self.run_on(profiles)
            self.assertEqual(status, 1, profiles)
            self.assertIn("go coverage:", error)


if __name__ == "__main__":
    unittest.main()
