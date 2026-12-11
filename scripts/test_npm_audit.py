#!/usr/bin/env python3
"""The npm audit verdict and its exceptions (scripts/npm_audit.py), on
planted reports shaped like npm 11's (auditReportVersion 2). Offline."""

import importlib.util
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("npm_audit", ROOT / "scripts/npm_audit.py")
npm_audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(npm_audit)

A, B, C = "GHSA-4x64-245j-54h4", "GHSA-2xp8-p559-r942", "GHSA-9j36-46c5-8qff"


def advisory(ghsa, severity="moderate"):
    return {"source": 1, "name": "css-what", "dependency": "css-what", "title": "t", "severity": severity,
            "url": f"https://github.com/advisories/{ghsa}", "range": "<8.1.0"}


def report(*carried, extra=None):
    """css-what carries the advisories; css-select, svgo and astro are
    reported through it, as in the documentation site's real report."""
    findings = {
        "css-what": {"name": "css-what", "severity": "moderate", "via": [advisory(g) for g in carried]},
        "css-select": {"name": "css-select", "severity": "moderate", "via": ["css-what"]},
        "svgo": {"name": "svgo", "severity": "moderate", "via": ["css-select", "css-what"]},
        "astro": {"name": "astro", "severity": "moderate", "via": ["svgo"]},
    }
    findings.update(extra or {})
    return {"auditReportVersion": 2, "vulnerabilities": findings, "metadata": {}}


def exceptions(*entries):
    text = "rules:\n"
    for ghsa, trees in entries:
        text += f"  - id: {ghsa}\n    paths:\n" + "".join(f"      - {t}: {n}\n" for t, n in trees.items())
        text += "    statement: build-time only, until the fixed major is accepted upstream\n"
    return npm_audit.parse(text)


ACCEPTED = exceptions((A, {"docs-site": 1}), (B, {"docs-site": 1}), (C, {"docs-site": 1}))
CLEAN = {"auditReportVersion": 2, "vulnerabilities": {}, "metadata": {}}


class Verdict(unittest.TestCase):
    def test_the_accepted_advisories_pass_in_their_tree_with_their_dependents(self):
        self.assertEqual(npm_audit.verdict({"docs-site": report(A, B, C), "web": CLEAN}, ACCEPTED), [])

    def test_any_other_advisory_fails(self):
        other = "GHSA-2222-3333-4444"
        problems = npm_audit.verdict({"docs-site": report(A, B, C, other), "web": CLEAN}, ACCEPTED)
        # css-what and everything reported through it name the new one.
        self.assertEqual(len(problems), 4, problems)
        self.assertTrue(all(other in p for p in problems), problems)
        # A finding of another package, with its own advisory, fails too,
        # and so does an advisory npm gives without a GitHub ID.
        lodash = {"lodash": {"name": "lodash", "severity": "high", "via": [advisory("GHSA-5555-6666-7777", "high")]}}
        self.assertEqual(npm_audit.verdict({"docs-site": report(A, B, C, extra=lodash)}, ACCEPTED),
                         ["docs-site: lodash (high): GHSA-5555-6666-7777"])
        bare = {"x": {"name": "x", "severity": "low", "via": [{"url": "https://example.invalid/1"}]}}
        self.assertEqual(npm_audit.verdict({"docs-site": report(A, B, C, extra=bare)}, ACCEPTED),
                         ["docs-site: x (low): unidentified advisory of x"])

    def test_the_same_advisory_in_another_tree_fails(self):
        problems = npm_audit.verdict({"docs-site": report(A, B, C), "web": report(A, B, C)}, ACCEPTED)
        self.assertTrue(problems)
        self.assertTrue(all(p.startswith("web: ") for p in problems), problems)

    def test_counts_are_exact_and_a_stale_entry_fails(self):
        # Fixed upstream: nothing reports it, so the entry must go.
        problems = npm_audit.verdict({"docs-site": report(B, C), "web": CLEAN}, ACCEPTED)
        self.assertEqual(len(problems), 1)
        self.assertIn(f"{A} in docs-site is accepted on 1 package(s) and reported on 0", problems[0])
        # Carried by one more package than read and accepted.
        twice = {"nth-check": {"name": "nth-check", "severity": "moderate", "via": [advisory(A)]}}
        problems = npm_audit.verdict({"docs-site": report(A, B, C, extra=twice), "web": CLEAN}, ACCEPTED)
        self.assertEqual(len(problems), 1)
        self.assertIn("reported on 2", problems[0])
        # A tree the audit does not cover.
        self.assertTrue(npm_audit.verdict({"web": CLEAN}, ACCEPTED))

    def test_info_findings_are_not_judged(self):
        info = {"x": {"name": "x", "severity": "info", "via": [advisory("GHSA-5555-6666-7777", "info")]}}
        self.assertEqual(npm_audit.verdict({"docs-site": report(A, B, C, extra=info)}, ACCEPTED), [])


class Format(unittest.TestCase):
    def test_only_github_advisory_ids_with_a_reason(self):
        for text in ("rules:\n  - id: CVE-2026-1\n    paths:\n      - docs-site: 1\n    statement: a reason long enough here\n",
                     "rules:\n  - id: GHSA-4x64-245j-54h4\n    paths:\n      - docs-site: 1\n    statement: short\n",
                     "rules:\n  - id: GHSA-4x64-245j-54h4\n    paths:\n      - docs-*: 1\n    statement: a reason long enough here\n",
                     "  - id: GHSA-4x64-245j-54h4\n"):
            with self.subTest(text=text), self.assertRaises(npm_audit.AuditError):
                npm_audit.parse(text)

    def test_the_repository_file_accepts_exactly_the_reviewed_advisories(self):
        # None today: the css-what advisories ended with the documentation
        # site's override to css-what 8.1.0 (docs-site/package.json).
        self.assertEqual(npm_audit.load(), [])

    def test_a_missing_file_fails(self):
        with tempfile.TemporaryDirectory() as directory, self.assertRaises(npm_audit.AuditError):
            npm_audit.load(directory)


class CommandLine(unittest.TestCase):
    """The script as the scan runs it, with a stand-in npm."""

    def run_with(self, payload, status):
        with tempfile.TemporaryDirectory() as directory:
            npm = Path(directory) / "npm"
            npm.write_text(f"#!/bin/sh\ncat <<'EOF'\n{payload}\nEOF\nexit {status}\n")
            npm.chmod(npm.stat().st_mode | stat.S_IXUSR)
            env = dict(os.environ, PATH=f"{directory}:{os.environ['PATH']}")
            return subprocess.run([sys.executable, str(ROOT / "scripts/npm_audit.py"), "docs-site"],
                                  capture_output=True, text=True, env=env, timeout=60)

    def test_passes_fails_and_refuses_no_report(self):
        import json
        done = self.run_with(json.dumps(CLEAN), 0)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("npm audit passed: docs-site", done.stdout)
        # The repository accepts no advisory now: the earlier css-what
        # ones fail again, like any other.
        done = self.run_with(json.dumps(report(A, B, C)), 1)
        self.assertEqual(done.returncode, 1)
        self.assertIn(A, done.stderr)
        done = self.run_with(json.dumps(report(A, B, C, "GHSA-2222-3333-4444")), 1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("GHSA-2222-3333-4444", done.stderr)
        done = self.run_with("not json", 1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("no report", done.stderr)
        done = self.run_with('{"error": {"code": "ENOLOCK"}}', 1)
        self.assertEqual(done.returncode, 1)
        self.assertIn("failed", done.stderr)


if __name__ == "__main__":
    unittest.main()
