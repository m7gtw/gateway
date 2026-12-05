#!/usr/bin/env python3
"""The public profile of the gate reads only what the public tree holds.

scripts/quality-gate.sh public runs scripts/quality-gate-checks.sh with
GATEWAY_GATE_PROFILE=public. The test runs a copy of the checks script in a
scratch tree where every command only logs its arguments, once per profile,
and proves that the public run names no private input (the documentation,
the docs site, the landing, the media, the qualification campaigns, the
export tooling), that every script it runs exists in this tree, and that the
private run is a superset of the public one. Offline; nothing real runs.
"""
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/quality-gate-checks.sh"
COMMANDS = ("python3", "node", "npm", "go", "gofmt", "kubectl", "git", "date")
PRIVATE = re.compile(r"(?<![\w/])(?:docs/|docs-site\b|site/|media/|deploy/validation/(?!test-services)|"
                     r"scripts/(?:export-public|run-quickstart|verify-docs|design-tokens|render-performance|"
                     r"render-feature-flags|check-paragraph-length|check-docs-coverage|check-config-parity|"
                     r"check-feature-flags|bench-|check-benchmark-site|test_gate_groups))")


def run(profile):
    tmp = Path(tempfile.mkdtemp(prefix="public-gate-"))
    try:
        (tmp / "scripts").mkdir()
        (tmp / "bin").mkdir()
        (tmp / "clients/go").mkdir(parents=True)
        (tmp / "web/node_modules").mkdir(parents=True)
        (tmp / "docs-site/node_modules").mkdir(parents=True)
        log = tmp / "calls.log"
        log.write_text("")
        text = SCRIPT.read_text(encoding="utf-8")
        (tmp / "scripts/quality-gate-checks.sh").write_text(text, encoding="utf-8")
        stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $(printf "%s" "$*" | tr "\\n" " ")" >> "{}"\n'.format(log)
        for name in set(re.findall(r"scripts/([A-Za-z0-9_.-]+\.sh)", text)) - {"quality-gate-checks.sh"}:
            path = tmp / "scripts" / name
            path.write_text(stub.replace('$(basename "$0")', "scripts/" + name), encoding="utf-8")
            path.chmod(0o755)
        for name in COMMANDS + ("openapi-python",):
            path = tmp / "bin" / name
            path.write_text(stub, encoding="utf-8")
            path.chmod(0o755)
        env = {"PATH": f"{tmp / 'bin'}:/usr/bin:/bin", "HOME": str(tmp), "GATEWAY_GATE_RUNNER": "fast",
               "GATEWAY_GATE_PROFILE": profile, "OPENAPI_PYTHON": str(tmp / "bin/openapi-python")}
        result = subprocess.run(["sh", str(tmp / "scripts/quality-gate-checks.sh"), "fast"], env=env,
                                capture_output=True, text=True, timeout=60)
        if result.returncode != 0:
            raise AssertionError(f"{profile} run failed: {result.stderr}")
        # The sections' clock (date +%s) and evidence records (gate_records.py),
        # are bookkeeping, not steps.
        return [l.replace(str(tmp), "<tmp>") for l in log.read_text().splitlines() if l and l != "date +%s" and "scripts/gate_records.py" not in l]
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


class PublicProfile(unittest.TestCase):
    def test_public_run_reads_no_private_input(self):
        calls = run("public")
        private = [c for c in calls if PRIVATE.search(c)]
        self.assertEqual(private, [])
        self.assertTrue(any("check-public-tree.py" in c for c in calls))
        self.assertTrue(any("go-test-shards.py" in c for c in calls))

    def test_every_script_it_runs_is_in_this_tree(self):
        for call in run("public"):
            for script in re.findall(r"(?:^|\s)(scripts/[A-Za-z0-9_.-]+)", call):
                with self.subTest(script=script):
                    self.assertTrue((ROOT / script).is_file(), script)

    def test_private_run_contains_the_public_run(self):
        private, public = run("private"), run("public")
        self.assertEqual([c for c in public if c not in private and "check-public-tree.py" not in c], [])
        # The public repository's copy has no private steps at all.
        if "private_tree" in SCRIPT.read_text(encoding="utf-8"):
            self.assertGreater(len(private), len(public))
        else:
            self.assertEqual(private, public)

    def test_public_profile_is_fast_only(self):
        env = {"PATH": os.environ["PATH"], "GATEWAY_GATE_RUNNER": "full", "GATEWAY_GATE_PROFILE": "public",
               "GATEWAY_TEST_DATABASE_URL": "postgres://stub"}
        result = subprocess.run(["sh", str(SCRIPT), "full"], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 2)
        self.assertIn("profile of the fast gate", result.stderr)


if __name__ == "__main__":
    unittest.main()
