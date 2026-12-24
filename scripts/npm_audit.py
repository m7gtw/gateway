#!/usr/bin/env python3
"""npm audit with the reviewed exceptions of .npm-audit-exceptions.yaml.

    python3 scripts/npm_audit.py <tree> [<tree> ...]

runs `npm audit --json --audit-level=low` in each tree (a directory with a
package-lock.json) and fails on every finding of severity low or higher that
the exceptions do not accept. The offline replay (security_replay.check_npm)
judges the captured reports with the same verdict().

The exceptions file is the strict format of the other scanners' exceptions
(scripts/semgrep-scan.py, parse_exceptions): one entry per advisory, by its
GitHub advisory ID, with the exact npm trees where it is accepted, each with
the number of packages of that tree's report the advisory is recorded on,
and the statement of why it is accepted and when it ends:

    rules:
      - id: GHSA-xxxx-xxxx-xxxx
        paths:
          - docs-site: 1
        statement: <why, and what ends the acceptance>

A package is accepted only when every advisory it is reported for, through
the packages it depends on included, is accepted in its tree. Any other
advisory fails, and so does an accepted advisory in another tree, on more or
fewer packages than declared, or no longer reported (the entry must go).
Standard library only; no advisory data is read except npm's own report.
"""

from collections import Counter
import importlib.util
import json
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
EXCEPTIONS = ".npm-audit-exceptions.yaml"
POLICY = ("low", "moderate", "high", "critical")
ADVISORY = re.compile(r"^https://github\.com/advisories/(GHSA(?:-[23456789cfghjmpqrvwx]{4}){3})$")


class AuditError(Exception):
    pass


def parse(text):
    """[{id, paths, counts, statement}] of the exceptions file, in the
    shared format, each id a GitHub advisory ID."""
    spec = importlib.util.spec_from_file_location("semgrep_scan", Path(__file__).with_name("semgrep-scan.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    try:
        entries = module.parse_exceptions(text)
    except module.ScanError as error:
        raise AuditError(str(error)) from None
    for entry in entries:
        if not re.fullmatch(r"GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}", entry["id"]):
            raise AuditError(f"exception for {entry['id']}: not a GitHub advisory ID")
    return entries


def load(root=ROOT):
    path = Path(root) / EXCEPTIONS
    if not path.is_file():
        raise AuditError(f"{EXCEPTIONS} is missing: an empty one is 'rules:' alone")
    return parse(path.read_text(encoding="utf-8"))


def advisories(report, name, seen=None):
    """The advisory IDs a package of the report is recorded for, through
    the packages it is reported via."""
    seen = set() if seen is None else seen
    if name in seen:
        return set()
    seen.add(name)
    entry = (report.get("vulnerabilities") or {}).get(name)
    if not isinstance(entry, dict):
        raise AuditError(f"the report refers to {name}, which it does not list")
    found = set()
    for via in entry.get("via") or []:
        if isinstance(via, str):
            found |= advisories(report, via, seen)
            continue
        match = ADVISORY.match(str(via.get("url", "")) if isinstance(via, dict) else "")
        # An advisory without a GitHub ID can never be accepted.
        found.add(match.group(1) if match else "unidentified advisory of " + name)
    return found


def verdict(reports, entries):
    """Problems of the reports ({tree: npm audit report}) under the
    exceptions: every package at low or higher whose advisories are not all
    accepted in its tree, and every exception whose count is not exact."""
    problems, carried = [], Counter()
    accepted = {(entry["id"], tree) for entry in entries for tree in entry["paths"]}
    for tree, report in sorted(reports.items()):
        findings = report.get("vulnerabilities")
        if not isinstance(findings, dict):
            raise AuditError(f"{tree}: not an npm audit report")
        for name, entry in sorted(findings.items()):
            for via in entry.get("via") or []:
                match = ADVISORY.match(str(via.get("url", ""))) if isinstance(via, dict) else None
                if match:
                    carried[(match.group(1), tree)] += 1
            if entry.get("severity") not in POLICY:
                continue
            refused = sorted(a for a in advisories(report, name) if (a, tree) not in accepted)
            if refused:
                problems.append(f"{tree}: {name} ({entry.get('severity')}): {', '.join(refused)}")
    for entry in entries:
        for tree, count in entry["counts"].items():
            if tree not in reports:
                problems.append(f"{EXCEPTIONS}: {entry['id']} names {tree}, which this audit does not cover")
            elif carried[(entry["id"], tree)] != count:
                problems.append(f"{EXCEPTIONS}: {entry['id']} in {tree} is accepted on {count} package(s) "
                                f"and reported on {carried[(entry['id'], tree)]}: correct the count, or remove "
                                "the entry when nothing reports it")
    return problems


def audit(tree):
    """npm's own report for a tree, which exits 1 when it lists findings."""
    done = subprocess.run(["npm", "--prefix", tree, "audit", "--json", "--audit-level=low"],
                          capture_output=True, text=True, timeout=600, cwd=ROOT)
    try:
        report = json.loads(done.stdout)
    except ValueError:
        raise AuditError(f"{tree}: npm audit gave no report (exit {done.returncode})") from None
    if done.returncode not in (0, 1) or "error" in report:
        raise AuditError(f"{tree}: npm audit failed (exit {done.returncode})")
    return report


def main(argv=None):
    trees = sys.argv[1:] if argv is None else argv
    if not trees:
        print("usage: npm_audit.py <tree> [<tree> ...]", file=sys.stderr)
        return 2
    try:
        entries = load()
        problems = verdict({tree: audit(tree) for tree in trees}, entries)
    except AuditError as error:
        print(f"npm audit: {error}", file=sys.stderr)
        return 1
    for problem in problems:
        print(f"npm audit: {problem}", file=sys.stderr)
    if problems:
        return 1
    used = sorted({e["id"] for e in entries})
    print(f"npm audit passed: {', '.join(trees)}" + (f" ({len(used)} accepted advisories: {EXCEPTIONS})" if used else ""))
    return 0


def _self_test():
    import os
    from pathlib import Path
    import stat
    import subprocess
    import sys
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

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

    CLEAN = {"auditReportVersion": 2, "vulnerabilities": {}, "metadata": {}}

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

    suite = unittest.TestSuite([
        CommandLine('test_passes_fails_and_refuses_no_report'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
