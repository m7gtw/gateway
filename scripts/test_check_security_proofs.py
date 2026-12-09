#!/usr/bin/env python3
"""Counterexamples for scripts/check-security-proofs.py, offline.

A scratch tree with the three pages and a few test files: it passes as
written; a cited Go test that does not exist, a cited test file that does not
exist, a page that cites nothing, a missing page, a missing or reordered LLM
section, a section with too few proofs and one that does not say what stays
with the application each fail. The repository itself passes.
"""
import importlib.util
from pathlib import Path
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_security_proofs", ROOT / "scripts/check-security-proofs.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


def llm_page(risks=check.LLM_RISKS, proofs="`TestAlpha`, `web/tests/safe.test.mjs`", stays="**Stays with you.** The rest."):
    sections = [f"## {risk}\n\n| Test | Proves |\n|---|---|\n| {proofs} | it |\n\n{stays}\n" for risk in risks]
    return "# OWASP\n\n## How to read it\n\nText with `not_a_test` and `TestAlpha`.\n\n" + "\n".join(sections)


class SecurityProofs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.write("internal/a/a_test.go", "package a\n\nfunc TestAlpha(t *testing.T) {}\n\nfunc TestBeta(t *testing.T) {}\n\nfunc helper() {}\n")
        self.write("web/tests/safe.test.mjs", "test('x', () => {})\n")
        self.write("scripts/test_tool.py", "pass\n")
        # A test of the same name in an installed tree is not this repository's.
        self.write("web/node_modules/pkg/b_test.go", "package b\n\nfunc TestElsewhere(t *testing.T) {}\n")
        self.write("docs/threat-model.md", "| 1 | Spoofing | x | y | `TestAlpha`, `TestBeta` |\n")
        self.write("docs/security-assessment.md", "Fixed; test `TestBeta` and `scripts/test_tool.py`.\n")
        self.write("docs/owasp-llm-top-10.md", llm_page())

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def errors(self):
        return "\n".join(check.check(self.root))

    def test_repository_and_scratch_tree_pass(self):
        self.assertEqual(check.check(ROOT), [])
        self.assertEqual(self.errors(), "")

    def test_cited_go_test_must_exist_in_this_repository(self):
        self.write("docs/threat-model.md", "| 1 | x | `TestAlpha`, `TestRenamedAway` |\n")
        self.assertIn("docs/threat-model.md: `TestRenamedAway` is not a Go test of this repository", self.errors())
        self.write("docs/threat-model.md", "| 1 | x | `TestElsewhere` |\n")
        self.assertIn("`TestElsewhere` is not a Go test", self.errors())
        # A function that is not a test does not count as one.
        self.write("internal/a/a_test.go", "package a\n\nfunc TestAlpha(t *testing.T) {}\n\nfunc testBeta() {}\n")
        self.assertIn("`TestBeta` is not a Go test", self.errors())

    def test_cited_test_file_must_exist(self):
        (self.root / "web/tests/safe.test.mjs").unlink()
        self.assertIn("docs/owasp-llm-top-10.md: `web/tests/safe.test.mjs` does not exist", self.errors())
        self.write("docs/security-assessment.md", "See `scripts/test_gone.py` and `internal/a/gone_test.go` and `web/tests/browser/gone.spec.mjs`.\n")
        text = self.errors()
        for path in ("scripts/test_gone.py", "internal/a/gone_test.go", "web/tests/browser/gone.spec.mjs"):
            self.assertIn(f"`{path}` does not exist", text)

    def test_page_without_proofs_or_missing_fails(self):
        self.write("docs/security-assessment.md", "Nothing was tested.\n")
        self.assertIn("docs/security-assessment.md: cites no test at all", self.errors())
        (self.root / "docs/threat-model.md").unlink()
        self.assertIn("docs/threat-model.md: missing", self.errors())

    def test_llm_page_needs_every_risk_in_order(self):
        self.write("docs/owasp-llm-top-10.md", llm_page(check.LLM_RISKS[:9]))
        self.assertIn("the sections must be exactly, in order", self.errors())
        self.write("docs/owasp-llm-top-10.md", llm_page((check.LLM_RISKS[1], check.LLM_RISKS[0], *check.LLM_RISKS[2:])))
        self.assertIn("the sections must be exactly, in order", self.errors())

    def test_llm_section_needs_proofs_and_its_limits(self):
        self.write("docs/owasp-llm-top-10.md", llm_page(proofs="`TestAlpha`"))
        text = self.errors()
        self.assertIn("LLM01 cites 1 proof(s), at least 2 required", text)
        self.assertIn("LLM10 cites 1 proof(s)", text)
        self.write("docs/owasp-llm-top-10.md", llm_page(stays="Nothing to add."))
        self.assertIn("LLM03 does not say what stays with the application", self.errors())

    def test_no_test_read_is_never_a_pass(self):
        (self.root / "internal/a/a_test.go").unlink()
        self.assertEqual(check.check(self.root), ["no Go test found below the root: the tests were not read"])


if __name__ == "__main__":
    unittest.main()
