#!/usr/bin/env python3
"""Fail when a security page cites a test that does not exist.

The threat model, the security assessment and the OWASP Top 10 for LLM
applications page each pair a defense with the test that proves it. A test
that was renamed or deleted leaves the page claiming a proof nobody runs.
This check reads the pages and proves, offline:

  tests   every `TestName` in backticks is a Go test function of this
          repository, and every test file in backticks (a *_test.go, a
          test_*.py, a *.test.mjs or a *.spec.mjs path) exists, and every
          self-test citation names a script with that flag (for example, this check)
  LLM     docs/owasp-llm-top-10.md has one section per risk, LLM01 to LLM10
          in order, each with at least MIN_PROOFS cited proofs and its
          "Stays with you" paragraph: a risk is never listed without a proof
          or without saying what the gateway does not do

Usage: check-security-proofs.py [--root DIR]
"""
import argparse
import os
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PAGES = ("docs/threat-model.md", "docs/security-assessment.md", "docs/owasp-llm-top-10.md")
LLM_PAGE = "docs/owasp-llm-top-10.md"
LLM_RISKS = ("LLM01: Prompt injection", "LLM02: Sensitive information disclosure", "LLM03: Supply chain",
             "LLM04: Data and model poisoning", "LLM05: Improper output handling", "LLM06: Excessive agency",
             "LLM07: System prompt leakage", "LLM08: Vector and embedding weaknesses", "LLM09: Misinformation",
             "LLM10: Unbounded consumption")
MIN_PROOFS = 2
SKIP_DIRS = {".git", "node_modules", "dist", "dist-hosted", "test-results", ".venv", "docs-internal"}
GO_TEST = re.compile(r"`(Test[A-Z][A-Za-z0-9_]*)`")
TEST_FILE = re.compile(r"`([A-Za-z0-9_./-]+(?:_test\.go|\.test\.mjs|\.spec\.mjs|/test_[A-Za-z0-9_]+\.py))`")
SELF_TEST = re.compile(r"`(scripts/[A-Za-z0-9_.-]+\.py --self-test)`")
GO_FUNC = re.compile(r"(?m)^func (Test[A-Z][A-Za-z0-9_]*)\(")


def go_tests(root):
    """Every Go test function declared in a *_test.go file below root."""
    names = set()
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d not in SKIP_DIRS]
        for name in filenames:
            if name.endswith("_test.go"):
                try:
                    names.update(GO_FUNC.findall((Path(dirpath) / name).read_text(encoding="utf-8")))
                except (OSError, UnicodeDecodeError):
                    continue
    return names


def proofs(text):
    return set(GO_TEST.findall(text)), set(TEST_FILE.findall(text)) | set(SELF_TEST.findall(text))


def check(root):
    errors = []
    known = go_tests(root)
    if not known:
        return ["no Go test found below the root: the tests were not read"]
    for page in PAGES:
        try:
            text = (root / page).read_text(encoding="utf-8")
        except OSError:
            errors.append(f"{page}: missing")
            continue
        tests, files = proofs(text)
        if not tests and not files:
            errors.append(f"{page}: cites no test at all")
        errors += [f"{page}: `{name}` is not a Go test of this repository (renamed or removed?)" for name in sorted(tests - known)]
        for reference in sorted(files):
            name, _, flag = reference.partition(" ")
            path = root / name
            if not path.is_file():
                errors.append(f"{page}: `{name}` does not exist")
            elif flag and flag not in path.read_text(encoding="utf-8"):
                errors.append(f"{page}: `{reference}` is missing its self-test flag")
        if page == LLM_PAGE:
            errors += llm_sections(page, text)
    return errors


def llm_sections(page, text):
    errors = []
    headings = re.findall(r"(?m)^## (LLM[0-9]{2}: .*)$", text)
    if headings != list(LLM_RISKS):
        errors.append(f"{page}: the sections must be exactly, in order: " + "; ".join(LLM_RISKS))
        return errors
    parts = re.split(r"(?m)^## LLM[0-9]{2}: .*$", text)[1:]
    for risk, body in zip(LLM_RISKS, parts):
        tests, files = proofs(body)
        if len(tests) + len(files) < MIN_PROOFS:
            errors.append(f"{page}: {risk[:5]} cites {len(tests) + len(files)} proof(s), at least {MIN_PROOFS} required")
        if "**Stays with you.**" not in body:
            errors.append(f"{page}: {risk[:5]} does not say what stays with the application")
    return errors


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--root", type=Path, default=ROOT)
    args = parser.parse_args(argv)
    errors = check(args.root.resolve())
    for error in errors:
        print(error, file=sys.stderr)
    if errors:
        print(f"{len(errors)} security proof(s) missing", file=sys.stderr)
        return 1
    print(f"security proofs OK ({len(PAGES)} pages)")
    return 0


def _self_test():
    from pathlib import Path
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    check = sys.modules[__name__]

    def llm_page(risks=check.LLM_RISKS, proofs="`TestAlpha`, `web\x2ftests/safe.test.mjs`", stays="**Stays with you.** The rest."):
        sections = [f"## {risk}\n\n| Test | Proves |\n|---|---|\n| {proofs} | it |\n\n{stays}\n" for risk in risks]
        return "# OWASP\n\n## How to read it\n\nText with `not_a_test` and `TestAlpha`.\n\n" + "\n".join(sections)

    SELF_TEST_PATH = "scripts/" + "fixture-check.py"

    class SecurityProofs(unittest.TestCase):

        def setUp(self):
            self.tmp = tempfile.TemporaryDirectory()
            self.root = Path(self.tmp.name)
            self.write("internal\x2fa/a_test.go", "package a\n\nfunc TestAlpha(t *testing.T) {}\n\nfunc TestBeta(t *testing.T) {}\n\nfunc helper() {}\n")
            self.write("web\x2ftests/safe.test.mjs", "test('x', () => {})\n")
            self.write("scripts\x2ftest_tool.py", "pass\n")
            # A test of the same name in an installed tree is not this repository's.
            self.write("web\x2fnode_modules/pkg/b_test.go", "package b\n\nfunc TestElsewhere(t *testing.T) {}\n")
            self.write("docs/threat-model.md", "| 1 | Spoofing | x | y | `TestAlpha`, `TestBeta` |\n")
            self.write(SELF_TEST_PATH, 'if "--self-test" in sys.argv: pass\n')
            self.write("docs/security-assessment.md", f"Fixed; test `TestBeta` and `{SELF_TEST_PATH} --self-test`.\n")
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

        def test_cited_self_test_requires_flag(self):
            self.write(SELF_TEST_PATH, "pass\n")
            self.assertIn(f"`{SELF_TEST_PATH} --self-test` is missing its self-test flag", self.errors())

        def test_cited_test_file_must_exist(self):
            (self.root / "web\x2ftests/safe.test.mjs").unlink()
            self.assertIn("docs/owasp-llm-top-10.md: `web\x2ftests/safe.test.mjs` does not exist", self.errors())
            self.write("docs/security-assessment.md", "See `scripts\x2ftest_gone.py` and `internal\x2fa/gone_test.go` and `web\x2ftests/browser/gone.spec.mjs`.\n")
            text = self.errors()
            for path in ("scripts\x2ftest_gone.py", "internal\x2fa/gone_test.go", "web\x2ftests/browser/gone.spec.mjs"):
                self.assertIn(f"`{path}` does not exist", text)

    suite = unittest.TestSuite([
        SecurityProofs('test_cited_self_test_requires_flag'),
        SecurityProofs('test_cited_test_file_must_exist'),
        SecurityProofs('test_repository_and_scratch_tree_pass'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
