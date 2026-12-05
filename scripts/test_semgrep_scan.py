#!/usr/bin/env python3
"""Contracts of scripts/semgrep-scan.py: the exceptions file and the verdict."""
import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("semgrep_scan", Path(__file__).with_name("semgrep-scan.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

GOOD = """# comment
rules:
  - id: go.lang.security.audit.crypto.math-random-used
    paths:
      - internal/a.go: 1
      - internal/b.go: 2
    statement: retry jitter only, never a secret or a token
"""


def result(rule, path, line=1):
    return {"check_id": "rules." + rule, "path": path, "start": {"line": line}}


class Exceptions(unittest.TestCase):
    def test_repository_file_parses(self):
        entries = module.parse_exceptions(module.EXCEPTIONS.read_text(encoding="utf-8"))
        self.assertTrue(entries)
        self.assertTrue(all(e["statement"] and e["paths"] for e in entries))

    def test_format_and_rules(self):
        entries = module.parse_exceptions(GOOD)
        self.assertEqual(entries[0]["paths"], ["internal/a.go", "internal/b.go"])
        self.assertEqual(entries[0]["counts"], {"internal/a.go": 1, "internal/b.go": 2})
        bad = [
            GOOD.replace("rules:\n", ""),                                    # no root
            GOOD.replace("    statement: retry jitter only, never a secret or a token\n", ""),  # no reason
            GOOD.replace("retry jitter only, never a secret or a token", "ok"),  # too short
            GOOD.replace("internal/b.go: 2", "internal/b.go"),               # no count
            GOOD.replace("internal/b.go: 2", "internal/b.go: 0"),            # zero count
            GOOD.replace("internal/b.go", "internal/*.go"),                  # pattern
            GOOD.replace("internal/b.go", "../b.go"),                        # escapes
            GOOD.replace("internal/b.go: 2", "internal/a.go: 2"),            # duplicate path
            GOOD + GOOD.replace("# comment\nrules:\n", ""),                  # rule twice
            GOOD.replace("    paths:\n      - internal/a.go: 1\n      - internal/b.go: 2\n", ""),  # no paths
            GOOD + "    severity: low\n",                                    # unknown key
        ]
        for text in bad:
            with self.assertRaises(module.ScanError, msg=text):
                module.parse_exceptions(text)


class Verdict(unittest.TestCase):
    rule = "go.lang.security.audit.crypto.math-random-used"

    def test_accepted_unjustified_and_stale(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go", 3), result(self.rule, "internal/c.go", 9),
                              result("go.other.rule", "internal/a.go"), result(self.rule, "internal/b.go", 4)],
                  "errors": [{"type": ["PartialParsing", []], "path": "x.ts", "level": "warn"},
                             {"type": "Rule parse error", "path": "r.yaml", "level": "error"},
                             {"type": "Timeout", "path": "big.go", "level": "warn"}]}
        unjustified, accepted, stale, errors, partial = module.evaluate(report, entries)
        self.assertEqual(sorted((f["rule"], f["path"]) for f in accepted),
                         [(self.rule, "internal/a.go"), (self.rule, "internal/b.go")])
        self.assertEqual({(f["rule"], f["path"]) for f in unjustified},
                         {(self.rule, "internal/c.go"), ("go.other.rule", "internal/a.go")})
        # b.go accepts two findings and has one: stale, the entry must shrink.
        self.assertEqual(stale, [(self.rule, "internal/b.go", 2, 1)])
        self.assertEqual([e["type"] for e in errors], ["Rule parse error", "Timeout"])
        self.assertEqual([e["path"] for e in partial], ["x.ts"])
        passed, text = module.summary(report, unjustified, accepted, stale, errors, partial, "img", "0" * 40, 1)
        self.assertFalse(passed)
        self.assertIn("internal/c.go", text)
        self.assertIn("accepts 2, found 1", text)

    def test_one_more_finding_in_a_listed_file_fails(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go", 1), result(self.rule, "internal/a.go", 7),
                              result(self.rule, "internal/b.go"), result(self.rule, "internal/b.go")], "errors": []}
        unjustified, accepted, stale, errors, partial = module.evaluate(report, entries)
        self.assertEqual({(f["path"], f["accepted"], f["found"]) for f in unjustified}, {("internal/a.go", 1, 2)})
        self.assertEqual(len(accepted), 2)
        self.assertFalse(module.summary(report, unjustified, accepted, stale, errors, partial, "img", "0" * 40, 1)[0])

    def test_clean_report_passes(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go"), result(self.rule, "internal/b.go"),
                              result(self.rule, "internal/b.go", 2)], "errors": []}
        verdict = module.evaluate(report, entries)
        self.assertTrue(module.summary(report, *verdict, "img", "0" * 40, 1)[0])

    def test_rule_selection_keeps_security_rules_only(self):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            (base / "go/lang").mkdir(parents=True)
            (base / "go/lang/a.yaml").write_text("rules:\n- id: a\n  metadata:\n    category: security\n")
            (base / "go/lang/b.yaml").write_text("rules:\n- id: b\n  metadata:\n    category: best-practice\n")
            (base / "go/lang/a.test.yaml").write_text("rules:\n- id: t\n  metadata:\n    category: security\n")
            (base / "ruby").mkdir()
            (base / "ruby/c.yaml").write_text("rules:\n- id: c\n  metadata:\n    category: security\n")
            self.assertEqual(module.select_rules(base, ["go"], base / "out"), 1)
            self.assertTrue((base / "out/go/lang/a.yaml").is_file())
            with self.assertRaises(module.ScanError):
                module.select_rules(base, ["python"], base / "none")


if __name__ == "__main__":
    unittest.main()
