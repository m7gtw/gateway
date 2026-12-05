#!/usr/bin/env python3
"""Evidence reuse by content hash (scripts/gate_records.py).

Planted changes to this checkout's real file inventory: a Go-only change
keeps the browser suite's key (its evidence is reused), a console change
changes it (the suite runs again), and a change to the gate's own script
changes every section's key. Records round-trip through prepare and commit
in a scratch records directory; a forced rerun, a record of another
repository and a record under another key are never reused. Offline.
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
spec = importlib.util.spec_from_file_location("gate_records", ROOT / "scripts/gate_records.py")
records = importlib.util.module_from_spec(spec)
spec.loader.exec_module(records)
select = records.gate_select

ENV = {"go": "go1.0", "node": "v0", "python": "3", "platform": "test", "tools": [], "env": {}, "profile": "private"}


class Keys(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = (ROOT / select.CHECKS).read_text(encoding="utf-8")
        cls.ids = records.file_ids()
        cls.packages = select.go_packages()
        cls.readers = set().union(*select.package_reads(cls.packages).values())
        cls.base = cls.keys(cls.ids)

    @classmethod
    def keys(cls, ids, mode="full", text=None):
        return records.section_keys(text or cls.text, ids, cls.packages, mode, ENV, readers=cls.readers)

    def changed(self, path, text=None):
        ids = dict(self.ids, **{path: "planted:" + path})
        return self.keys(ids, text=text)

    def differing(self, keys):
        return {name for name in keys if keys[name] != self.base[name]}

    def test_a_go_only_change_reuses_the_browser_suite(self):
        for path in ("internal/gateway/server.go", "internal/store/migration_base.go", "ee/sso/sso.go"):
            with self.subTest(path=path):
                differ = self.differing(self.changed(path))
                self.assertNotIn("browser suite", differ)
                self.assertIn("Go round", differ)

    def test_a_console_change_reruns_the_browser_suite(self):
        for path in ("web/src/App.tsx", "web/package.json", "web/tests/browser/login.spec.ts"):
            with self.subTest(path=path):
                self.assertIn("browser suite", self.differing(self.changed(path)))

    def test_the_preview_the_suite_runs_through_reruns_it(self):
        # cmd/console-preview and its Go dependencies (package web, api)
        # serve the console to the browser suite.
        for path in ("cmd/console-preview/main.go", "web/ui.go", "api/openapi.yaml",
                     "scripts/with-console-preview.py"):
            with self.subTest(path=path):
                self.assertIn("browser suite", self.differing(self.changed(path)))

    def test_a_gate_script_change_reruns_everything(self):
        for path in ("scripts/quality-gate-checks.sh", "scripts/gate_records.py", "go.sum", "web/package-lock.json"):
            with self.subTest(path=path):
                self.assertEqual(self.differing(self.changed(path)), set(self.base))

    def test_a_docs_change_reruns_only_what_reads_docs(self):
        differ = self.differing(self.changed("docs/benchmarks/kit/README.md"))
        self.assertIn("whole-tree invariants", differ)
        # The documentation checks exist only in the private tree's gate.
        if "documentation checks" in self.base:
            self.assertIn("documentation checks", differ)
        self.assertNotIn("browser suite", differ)
        self.assertNotIn("PostgreSQL and analytics store", differ)

    def test_mode_and_environment_are_part_of_the_key(self):
        # The Go round reads $mode (-count=1 in release): its key differs;
        # the browser suite runs the same commands in full and release.
        release = self.keys(self.ids, mode="release")
        self.assertNotEqual(release["Go round"], self.base["Go round"])
        self.assertEqual(release["browser suite"], self.base["browser suite"])
        self.assertNotEqual(self.keys(self.ids, mode="fast")["whole-tree invariants"], self.base["whole-tree invariants"])
        other = records.section_keys(self.text, self.ids, self.packages, "full", dict(ENV, node="v1"), readers=self.readers)
        self.assertNotEqual(other["browser suite"], self.base["browser suite"])


class RoundTrip(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # The tree does not change between this class's prepares: list it,
        # the packages and the tools once.
        cached = {"ids": records.file_ids(), "packages": select.go_packages(),
                  "env": records.environment("private")}
        cls.patches = [mock.patch.object(records, "file_ids", lambda: cached["ids"]),
                       mock.patch.object(select, "go_packages", lambda *a: cached["packages"]),
                       mock.patch.object(records, "environment", lambda *a: cached["env"])]
        for patch in cls.patches:
            patch.start()

    @classmethod
    def tearDownClass(cls):
        for patch in cls.patches:
            patch.stop()

    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="gate-records-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
        patcher = mock.patch.dict(os.environ, {records.RECORDS_ENV: str(self.scratch / "records")})
        patcher.start()
        self.addCleanup(patcher.stop)
        os.environ.pop(records.RERUN_ENV, None)

    def prepare(self, name):
        state = self.scratch / name
        self.assertEqual(records.main(["prepare", "--state", str(state), "--mode", "full"]), 0)
        return state, (state / "reusable").read_text(encoding="utf-8")

    def test_a_passed_section_is_reused_on_identical_inputs_and_never_otherwise(self):
        state, reusable = self.prepare("first")
        self.assertEqual(reusable, "")
        (state / "passed").write_text("browser suite\t95\nconsole build\t30\n", encoding="utf-8")
        self.assertEqual(records.main(["commit", "--state", str(state), "--status", "0"]), 0)
        report = json.loads(next((self.scratch / "records/runs").glob("*.json")).read_text(encoding="utf-8"))
        self.assertEqual({r["section"]: r["result"] for r in report["sections"]}["browser suite"], "passed")

        _, reusable = self.prepare("second")
        names = [line.split("\t")[0] for line in reusable.splitlines()]
        # The build writes what later sections read: never reused.
        self.assertEqual(names, ["browser suite"])
        self.assertIn("report ", reusable)

        with mock.patch.dict(os.environ, {records.RERUN_ENV: "1"}):
            _, reusable = self.prepare("forced")
        self.assertEqual(reusable, "")

        # A record that names another repository, or sits under another key,
        # is not evidence.
        for path in (self.scratch / "records").glob("*.json"):
            record = json.loads(path.read_text(encoding="utf-8"))
            path.write_text(json.dumps(dict(record, repository="/elsewhere/.git")), encoding="utf-8")
        _, reusable = self.prepare("foreign")
        self.assertEqual(reusable, "")
        for path in (self.scratch / "records").glob("*.json"):
            record = json.loads(path.read_text(encoding="utf-8"))
            path.write_text(json.dumps(dict(record, repository=records.repository_id(), key="0" * 64)),
                            encoding="utf-8")
        _, reusable = self.prepare("rekeyed")
        self.assertEqual(reusable, "")

    def test_the_status_view_lists_every_stage_and_section(self):
        # One table at the
        # end and on a failure; the run report holds the same rows.
        state, _ = self.prepare("view")
        (state / "passed").write_text("selection map\t2\nwhole-tree invariants\t19\n", encoding="utf-8")
        (state / "failed").write_text("Go static checks\t4\n", encoding="utf-8")
        (state / "reused").write_text("console format\trun R1 at T1, commit abc, report /r/R1.json\n", encoding="utf-8")
        (state / "unaffected").write_text("clients\tclients tooling\n", encoding="utf-8")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            records.main(["commit", "--state", str(state), "--status", "1"])
        text = output.getvalue()
        self.assertIn("FAILED", text)
        lines = {line.split()[0] if line.startswith("  ") and not line.startswith("    ") else None: line
                 for line in text.splitlines()}
        self.assertRegex(lines["static"], r"static\s+failed\s+25 s")
        self.assertRegex(text, r"\n    selection map\s+passed\s+2 s")
        self.assertRegex(text, r"\n    Go static checks\s+failed\s+4 s")
        self.assertRegex(text, r"\n    console format\s+reused from run R1 at T1, commit abc\n")
        self.assertRegex(text, r"\n    clients\s+not affected\n")
        self.assertRegex(text, r"\n    browser suite\s+not run\n")
        self.assertRegex(lines["browser-export"], r"browser-export\s+not run")
        # A stage whose sections were all reused says so.
        state, _ = self.prepare("reused-stage")
        (state / "reused").write_text("browser suite\trun R2 at T2, commit def, report /r/R2.json\n", encoding="utf-8")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            records.main(["commit", "--state", str(state), "--status", "0"])
        self.assertRegex(output.getvalue(), r"\n  browser-export\s+reused\s*\n")
        path = re.search(r"; report (\S+)", text).group(1)
        report = json.loads(Path(path).read_text(encoding="utf-8"))
        rows = {r["section"]: r for r in report["sections"]}
        self.assertEqual(rows["Go static checks"]["result"], "failed")
        self.assertEqual(rows["console format"]["result"], "reused")
        self.assertEqual(rows["clients"]["stage"], "unit")
        # Only what passed becomes evidence.
        _, reusable = self.prepare("next")
        self.assertEqual(sorted(line.split("\t")[0] for line in reusable.splitlines()),
                         ["selection map", "whole-tree invariants"])

    def test_a_failed_section_is_not_recorded(self):
        state, _ = self.prepare("failing")
        (state / "passed").write_text("selection map\t1\n", encoding="utf-8")
        records.main(["commit", "--state", str(state), "--status", "1"])
        _, reusable = self.prepare("after")
        self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], ["selection map"])


if __name__ == "__main__":
    unittest.main()
