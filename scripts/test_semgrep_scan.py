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
        entries = module.parse_exceptions((module.ROOT / module.EXCEPTIONS).read_text(encoding="utf-8"))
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

    def test_a_second_statement_line_continues_the_first(self):
        # A private-only block adds files and their reasons; the export
        # removes both lines together.
        text = GOOD + "    statement: and the added file seeds a test fixture\n"
        self.assertEqual(module.parse_exceptions(text)[0]["statement"],
                         "retry jitter only, never a secret or a token and the added file seeds a test fixture")


class Verdict(unittest.TestCase):
    rule = "go.lang.security.audit.crypto.math-random-used"

    def test_accepted_unjustified_and_stale(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go", 3), result(self.rule, "internal/c.go", 9),
                              result("go.other.rule", "internal/a.go"), result(self.rule, "internal/b.go", 4)],
                  "errors": [{"type": ["PartialParsing", []], "path": "x.ts", "level": "warn"},
                             {"type": "Rule parse error", "path": "r.yaml", "level": "error"},
                             {"type": "Timeout", "path": "big.go", "level": "warn"}]}
        unjustified, accepted, stale, errors, partial, cut = module.evaluate(report, entries)
        self.assertEqual(sorted((f["rule"], f["path"]) for f in accepted),
                         [(self.rule, "internal/a.go"), (self.rule, "internal/b.go")])
        self.assertEqual({(f["rule"], f["path"]) for f in unjustified},
                         {(self.rule, "internal/c.go"), ("go.other.rule", "internal/a.go")})
        # b.go accepts two findings and has one: stale, the entry must shrink.
        self.assertEqual(stale, [(self.rule, "internal/b.go", 2, 1)])
        self.assertEqual([e["type"] for e in errors], ["Rule parse error", "Timeout"])
        self.assertEqual([e["path"] for e in partial], ["x.ts"])
        passed, text = module.summary(report, unjustified, accepted, stale, errors, partial, cut, "img", "0" * 40, 1)
        self.assertFalse(passed)
        self.assertIn("internal/c.go", text)
        self.assertIn("accepts 2, found 1", text)

    def test_one_more_finding_in_a_listed_file_fails(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go", 1), result(self.rule, "internal/a.go", 7),
                              result(self.rule, "internal/b.go"), result(self.rule, "internal/b.go")], "errors": []}
        verdict = module.evaluate(report, entries)
        self.assertEqual({(f["path"], f["accepted"], f["found"]) for f in verdict[0]}, {("internal/a.go", 1, 2)})
        self.assertEqual(len(verdict[1]), 2)
        self.assertFalse(module.summary(report, *verdict, "img", "0" * 40, 1)[0])

    def test_clean_report_passes(self):
        entries = module.parse_exceptions(GOOD)
        report = {"results": [result(self.rule, "internal/a.go"), result(self.rule, "internal/b.go"),
                              result(self.rule, "internal/b.go", 2)], "errors": [],
                  "paths": {"scanned": ["internal/a.go", "internal/b.go"]}}
        verdict = module.evaluate(report, entries)
        self.assertTrue(module.summary(report, *verdict, "img", "0" * 40, 1)[0])
        # The same verdict over no scanned file proves nothing.
        empty = dict(report, paths={"scanned": []})
        self.assertFalse(module.summary(empty, *verdict, "img", "0" * 40, 1)[0])

    def test_fewer_findings_where_the_analysis_ran_out_of_time_are_not_stale(self):
        # b.go accepts two and shows one, but its taint analysis ran out of
        # its time budget: fewer is not proven for a taint rule, so the entry
        # is not judged. a.go accepts one and shows none with no such report:
        # stale. A rule that is not a taint rule is judged in b.go too.
        entries = module.parse_exceptions(GOOD)
        timeout = {"error_type": "Fixpoint timeout", "location": {"path": "internal/b.go", "start": {"line": 9}}}
        report = {"results": [result(self.rule, "internal/b.go")], "errors": [],
                  "time": {"fixpoint_timeouts": [timeout, timeout]}}
        self.assertEqual(module.evaluate(report, entries)[2],
                         [(self.rule, "internal/a.go", 1, 0), (self.rule, "internal/b.go", 2, 1)])
        verdict = module.evaluate(report, entries, frozenset({self.rule}))
        self.assertEqual(verdict[2], [(self.rule, "internal/a.go", 1, 0)])
        self.assertEqual(verdict[5], {"functions": 2, "files": 1, "unjudged": [(self.rule, "internal/b.go", 2, 1)]})
        passed, text = module.summary(report, *verdict, "img", "0" * 40, 1)
        self.assertFalse(passed)
        self.assertIn("Taint analysis out of time: 2 functions in 1 files; entries not judged: 1", text)
        self.assertIn("accepts 2, found 1", text)
        # A new finding still fails in a file whose analysis was cut short.
        report["results"] += [result(self.rule, "internal/a.go"), result(self.rule, "internal/b.go"),
                              result(self.rule, "internal/b.go")]
        self.assertEqual(len(module.evaluate(report, entries, frozenset({self.rule}))[0]), 3)

    def test_the_container_has_no_network_and_reads_the_tree_only(self):
        command = module.scan_command("docker", "img@sha256:1", Path("/t/tree"), Path("/t/rules"), Path("/t/out"), "never")
        self.assertEqual(command[:7], ["docker", "run", "--rm", "--network", "none", "--pull", "never"])
        self.assertIn("/t/tree:/src:ro", command)
        self.assertIn("/t/rules:/rules:ro", command)
        self.assertIn("--disable-nosem", command)
        self.assertEqual(command[command.index("--timeout") + 1], "0")
        self.assertEqual(module.scan_command("d", "i", "s", "c", "o")[6], "missing")

    def test_taint_rules_are_named_as_findings_name_them(self):
        with tempfile.TemporaryDirectory() as temporary:
            config = Path(temporary)
            (config / "python/lang").mkdir(parents=True)
            (config / "python/lang/a.yaml").write_text("rules:\n- id: tainted\n  mode: taint\n- id: sibling\n")
            (config / "python/lang/b.yaml").write_text("rules:\n- id: plain\n  pattern: x\n")
            self.assertEqual(module.taint_rules(config), {"python.lang.tainted", "python.lang.sibling"})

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
