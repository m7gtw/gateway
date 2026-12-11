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
import subprocess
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


class Environment(unittest.TestCase):
    def test_a_tool_reinstalled_at_the_same_pin_is_the_same_environment(self):
        """A restored CI cache and a new container install the same pinned
        tools at another time: the key must not change with it."""
        scratch = Path(tempfile.mkdtemp(prefix="gate-tools-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        tool = scratch / "staticcheck"
        tool.write_bytes(b"binary")
        with mock.patch.dict(os.environ, {"SECURITY_TOOLS": str(scratch)}):
            os.utime(tool, (1_000_000, 1_000_000))
            first = records.environment("public")["tools"]
            os.utime(tool, (2_000_000, 2_000_000))
            self.assertEqual(records.environment("public")["tools"], first)
            tool.write_bytes(b"another build")
            self.assertNotEqual(records.environment("public")["tools"], first)

    def test_only_a_pull_request_run_of_ci_may_reuse(self):
        self.assertFalse(records.gates_a_release({}))
        self.assertFalse(records.gates_a_release({"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "pull_request"}))
        for event in ("push", "workflow_dispatch", "schedule", "release", ""):
            self.assertTrue(records.gates_a_release({"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": event}), event)


class Estimate(unittest.TestCase):
    """A run that cannot finish inside its budget is known before it starts:
    the estimate comes from the times of earlier runs, and the budget
    follows it."""
    TEXT = (ROOT / select.CHECKS).read_text(encoding="utf-8")
    TIMES = {"selection map": 2, "whole-tree invariants": 40, "console build": 20, "Go round": 400,
             "PostgreSQL and analytics store": 1500, "console format": 10}

    def test_a_run_that_reaches_postgres_gets_the_budget_it_needs(self):
        whole = records.estimate("changed", None, self.TIMES, self.TEXT)
        self.assertEqual(whole["seconds"], sum(self.TIMES.values()))
        self.assertEqual(whole["stages"]["postgres"], 1500)
        # 1800 s never fitted it: twice the estimate plus the margin.
        self.assertEqual(whole["budget"], 2 * sum(self.TIMES.values()) + records.BUDGET_MARGIN)
        self.assertGreater(whole["budget"], 1800)

    def test_the_postgresql_and_browser_stages_overlap(self):
        """They run side by side: the shorter adds nothing. The browser
        section is one both trees have: the public export drops the site's."""
        times = dict(self.TIMES, **{"browser suite": 400})
        both = records.estimate("changed", None, times, self.TEXT)
        self.assertEqual(both["stages"]["browser-export"], 400)
        self.assertEqual(both["seconds"], sum(times.values()) - 400)

    def test_a_small_selection_keeps_the_floor(self):
        small = records.estimate("changed", {"always", "console"}, self.TIMES, self.TEXT)
        self.assertEqual(small["seconds"], 2 + 40 + 20 + 10)
        self.assertNotIn("postgres", small["stages"])
        self.assertEqual(small["budget"], records.BUDGET_FLOOR)

    def test_load_stretches_the_budget_up_to_its_ceiling(self):
        calm = records.estimate("fast", None, self.TIMES, self.TEXT, load=4, cpus=12)
        busy = records.estimate("fast", None, self.TIMES, self.TEXT, load=18, cpus=12)
        swamped = records.estimate("fast", None, self.TIMES, self.TEXT, load=200, cpus=12)
        self.assertEqual(calm["factor"], 1.0)
        self.assertEqual(busy["factor"], 1.5)
        self.assertEqual(busy["budget"], int(2 * sum(self.TIMES.values()) * 1.5 + records.BUDGET_MARGIN))
        self.assertEqual(swamped["factor"], 3.0)
        # Two hours at most: past that a run is stuck, not slow.
        self.assertEqual(swamped["budget"], records.BUDGET_CEILING)
        self.assertLessEqual(records.BUDGET_CEILING, 7200)
        text = records.estimate_text("fast", busy, 18, 12)
        self.assertIn("gate estimate (fast): about 33 min", text)
        self.assertIn("postgres 25 min", text)
        self.assertIn("the machine is loaded (load 18 on 12 CPUs)", text)
        self.assertNotIn("loaded", records.estimate_text("fast", calm, 4, 12))

    def test_the_long_step_counts_even_before_any_run_timed_it(self):
        fresh = records.estimate("fast", None, {}, self.TEXT)
        self.assertEqual(fresh["untimed"], ["PostgreSQL and analytics store"])
        self.assertEqual(fresh["seconds"], 1500)
        self.assertIn("no earlier time", records.estimate_text("fast", fresh))
        # Selected away, it does not count.
        self.assertEqual(records.estimate("changed", {"always", "docs"}, {}, self.TEXT)["seconds"], 0)

    def test_times_come_from_the_latest_pass_of_the_same_kind_of_run(self):
        scratch = Path(tempfile.mkdtemp(prefix="gate-estimate-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        (scratch / "runs").mkdir()
        def report(name, mode, rows):
            (scratch / "runs" / name).write_text(json.dumps({"mode": mode, "sections": [
                {"section": s, "result": r, "seconds": t} for s, r, t in rows]}))
        report("1.json", "fast", [("Go round", "passed", 300), ("clients", "passed", 9)])
        report("2.json", "changed", [("Go round", "passed", 90), ("site browser specs", "passed", 307), ("clients", "failed", 2)])
        report("3.json", "full", [("Go round", "passed", 2000)])
        (scratch / "runs/4.json").write_text("{broken")
        self.assertEqual(records.section_times(scratch, "fast"), {"Go round": 300, "clients": 9})
        self.assertEqual(records.section_times(scratch, "changed"), {"Go round": 90, "clients": 9, "site browser specs": 307})
        # A time recorded under load is not multiplied by the load again:
        # it is brought back to an unloaded machine first.
        (scratch / "runs/5.json").write_text(json.dumps({"mode": "fast", "load": 2.0, "sections": [
            {"section": "Go round", "result": "passed", "seconds": 600}]}))
        self.assertEqual(records.section_times(scratch, "fast")["Go round"], 300)
        (scratch / "runs/6.json").write_text(json.dumps({"mode": "fast", "load": 0.4, "sections": [
            {"section": "Go round", "result": "passed", "seconds": 280}]}))
        self.assertEqual(records.section_times(scratch, "fast")["Go round"], 280)

    def test_a_budget_set_by_hand_is_checked_and_used(self):
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(records.run_estimate("fast", {records.BUDGET_ENV: "3600"}), 3600)
        for bad in ("soon", "5", "1799", "999999"):
            with self.assertRaises(records.RecordError):
                records.run_estimate("fast", {records.BUDGET_ENV: bad})


class RoundTrip(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # The tree does not change between this class's prepares: list it,
        # the packages and the tools once.
        cached = {"ids": records.file_ids(), "packages": select.go_packages(),
                  "env": records.environment("private")}
        cls.patches = [mock.patch.object(records, "file_ids", lambda: cached["ids"]),
                       mock.patch.object(select, "go_packages", lambda *a: cached["packages"]),
                       mock.patch.object(records, "environment", lambda *a: cached["env"]),
                       # These tests record and reuse sections; a release run in
                       # CI (a push, not a pull request) does neither by design,
                       # so the class runs as a workstation would.
                       mock.patch.dict(os.environ, {"GITHUB_ACTIONS": ""})]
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
        # The CI job that runs these tests asks the gate for coverage
        # profiles; a test sets the variable itself when it means to.
        os.environ.pop(records.COVERAGE_ENV, None)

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

        # A CI run a release depends on reads no record: every event of a
        # workflow but a pull request, whose cache is its own.
        for event, expected in (("push", []), ("workflow_dispatch", []), ("schedule", []),
                                ("pull_request", ["browser suite"])):
            with self.subTest(event=event), mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": event}):
                _, reusable = self.prepare("ci-" + event)
                self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], expected)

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

    def test_a_reused_go_round_leaves_the_coverage_it_measured(self):
        # The Go round of a run asked for coverage profiles passes and keeps
        # them in its record; a later run on identical inputs reuses the round
        # and finds the same profiles in its own coverage directory.
        first = self.scratch / "coverage-first"
        first.mkdir()
        (first / "group-1.out").write_text("mode: atomic\nexample.go:1.1,2.2 1 1\n", encoding="utf-8")
        with mock.patch.dict(os.environ, {records.COVERAGE_ENV: str(first)}):
            state, reusable = self.prepare("cov-first")
            self.assertEqual(reusable, "")
            (state / "passed").write_text("Go round" + "\t" + "200\n", encoding="utf-8")
            self.assertEqual(records.main(["commit", "--state", str(state), "--status", "0"]), 0)

        second = self.scratch / "coverage-second"
        with mock.patch.dict(os.environ, {records.COVERAGE_ENV: str(second)}):
            state, reusable = self.prepare("cov-second")
            self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], ["Go round"])
            (state / "reused").write_text(reusable, encoding="utf-8")
            self.assertEqual(records.main(["commit", "--state", str(state), "--status", "0"]), 0)
        self.assertEqual((second / "group-1.out").read_text(encoding="utf-8"),
                         (first / "group-1.out").read_text(encoding="utf-8"))

        # A record that kept no profile (written before profiles were kept,
        # or by a run that asked for none) is not reused while profiles are
        # asked for: the round runs, never a reuse that leaves no coverage.
        for kept in (self.scratch / "records").glob("*.coverage"):
            shutil.rmtree(kept)
        with mock.patch.dict(os.environ, {records.COVERAGE_ENV: str(self.scratch / "coverage-third")}):
            _, reusable = self.prepare("cov-third")
        self.assertEqual(reusable, "")
        # Without profiles asked for, the pass is reused as before.
        _, reusable = self.prepare("cov-none")
        self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], ["Go round"])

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

    def test_a_partial_run_says_so_in_its_status_and_its_report(self):
        """One stage of the gate, or the checks before delivery, passing is
        not the gate passing."""
        for stages, words in (("static", "PARTIAL (only the stage(s) static), passed"),
                              ("quick", "PARTIAL (pre: only the static checks ahead of the console build and the public export), passed"),
                              ("local", "PARTIAL (local: the changed gate in the isolated runner, without the PostgreSQL stage"),
                              ("", ", full, passed;")):
            # The run's own --postgres must not change the words this checks.
            with self.subTest(stages=stages), mock.patch.dict(os.environ, {"GATEWAY_GATE_STAGES": stages,
                                                                            "GATEWAY_GATE_POSTGRES": ""}):
                state, _ = self.prepare("partial-" + (stages or "whole"))
                (state / "passed").write_text("selection map\t1\n", encoding="utf-8")
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    records.main(["commit", "--state", str(state), "--status", "0"])
                self.assertIn(words, output.getvalue())
                report = json.loads(Path(re.search(r"; report (\S+)", output.getvalue()).group(1)).read_text())
                self.assertEqual(bool(report["partial"]), bool(stages))

    def test_several_failed_sections_of_one_run(self):
        """The static stage runs on past a failure: the run's status,
        its report and its records hold every failed section, and the passes
        between them still become evidence."""
        state, _ = self.prepare("several")
        (state / "passed").write_text("selection map\t1\nOpenAPI contract\t3\n", encoding="utf-8")
        (state / "failed").write_text("whole-tree invariants\t9\nconsole format\t5\n", encoding="utf-8")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            records.main(["commit", "--state", str(state), "--status", "1"])
        text = output.getvalue()
        self.assertIn("FAILED in 2 sections (whole-tree invariants, console format)", text)
        self.assertRegex(text, r"\n    whole-tree invariants\s+failed\s+9 s")
        self.assertRegex(text, r"\n    console format\s+failed\s+5 s")
        report = json.loads(Path(re.search(r"; report (\S+)", text).group(1)).read_text(encoding="utf-8"))
        self.assertEqual(report["failed"], ["whole-tree invariants", "console format"])
        _, reusable = self.prepare("after-several")
        self.assertEqual(sorted(line.split("\t")[0] for line in reusable.splitlines()),
                         ["OpenAPI contract", "selection map"])

    def test_a_failed_section_is_not_recorded(self):
        state, _ = self.prepare("failing")
        (state / "passed").write_text("selection map\t1\n", encoding="utf-8")
        records.main(["commit", "--state", str(state), "--status", "1"])
        _, reusable = self.prepare("after")
        self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], ["selection map"])


class NoGateInDouble(unittest.TestCase):
    """The batch gate on a merge that changes nothing a branch's
    passing run read reuses every section (the producers deferred), and a
    merge that brings a main commit the branch lacked runs what it touched.
    Real merges in a scratch repository; the sections' keys from its trees."""

    @classmethod
    def setUpClass(cls):
        packages, env = select.go_packages(), records.environment("private")
        cls.patches = [mock.patch.object(select, "go_packages", lambda *a: packages),
                       mock.patch.object(records, "environment", lambda *a: env),
                       mock.patch.dict(os.environ, {"GITHUB_ACTIONS": ""})]
        for patch in cls.patches:
            patch.start()
        cls.names = [name for name, _areas, _body in records.sections((ROOT / select.CHECKS).read_text(encoding="utf-8"))]

    @classmethod
    def tearDownClass(cls):
        for patch in cls.patches:
            patch.stop()

    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="gate-double-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
        patcher = mock.patch.dict(os.environ, {records.RECORDS_ENV: str(self.scratch / "records")})
        patcher.start()
        self.addCleanup(patcher.stop)
        os.environ.pop(records.RERUN_ENV, None)
        # The CI job that runs these tests asks the gate for coverage
        # profiles; a test sets the variable itself when it means to.
        os.environ.pop(records.COVERAGE_ENV, None)
        self.repo = self.scratch / "repo"
        self.git("init", "-q", "-b", "main", str(self.repo), cwd=self.scratch)
        self.write({"web/src/app.ts": "export const a = 1;\n", "internal/config/a.go": "package config\n",
                    "clients/python/m.py": "x = 1\n", "docs/a.md": "# A\n"})
        self.commit("c0")

    def git(self, *args, cwd=None):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false",
                               *args], cwd=cwd or self.repo, check=True, capture_output=True, text=True).stdout

    def write(self, files):
        for rel, text in files.items():
            (self.repo / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / rel).write_text(text, encoding="utf-8")

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-qm", message)
        return self.git("rev-parse", "HEAD").strip()

    def ids(self):
        out = {}
        for entry in self.git("ls-files", "-s", "-z").split("\0"):
            if entry:
                meta, path = entry.split("\t", 1)
                out[path] = meta.split()[1]
        return out

    def gate(self, name, merge_base, passed=False):
        """A local (changed) run's records step on the repository's current
        tree: the sections reused and deferred; with passed, every section
        passes and is recorded."""
        plan = self.scratch / f"{name}.plan.json"
        plan.write_text(json.dumps({"areas": ["go"], "base": "origin/main", "merge_base": merge_base,
                                    "changed": ["internal/config/a.go"], "go_unit": ["internal/config"],
                                    "go_postgres": []}), encoding="utf-8")
        state = self.scratch / name
        with mock.patch.object(records, "file_ids", self.ids):
            records.main(["prepare", "--state", str(state), "--mode", "changed", "--plan", str(plan)])
            if passed:
                (state / "passed").write_text("".join(f"{n}\t1\n" for n in self.names), encoding="utf-8")
                with contextlib.redirect_stdout(io.StringIO()):
                    records.main(["commit", "--state", str(state), "--status", "0"])
        names = lambda f: {line.split("\t")[0] for line in (state / f).read_text(encoding="utf-8").splitlines()}
        return names("reusable"), names("deferrable")

    def test_a_lane_that_contains_main_merged_reuses_every_section(self):
        c0 = self.git("rev-parse", "HEAD").strip()
        self.write({"web/src/app.ts": "export const a = 2;\n"})
        c1 = self.commit("main moves: a console change")
        self.git("checkout", "-q", "-b", "feature", c0)
        self.write({"internal/config/a.go": "package config\n\nconst B = 1\n"})
        self.commit("the branch's change")
        self.git("merge", "-q", "--no-edit", "main")  # the branch brings main in before its run
        self.gate("feature", c1, passed=True)
        self.git("checkout", "-q", "main")
        self.git("merge", "-q", "--no-ff", "--no-edit", "feature")
        # The base moved meanwhile: the merge base differs, the packages do not.
        reusable, deferrable = self.gate("merged", self.git("rev-parse", "HEAD~1").strip())
        self.assertEqual(reusable | deferrable, set(self.names))
        self.assertEqual(deferrable, records.NEVER_REUSED & set(self.names))
        # And the run that reuses everything says so, citing the branch's run.
        state = self.scratch / "merged"
        (state / "reused").write_text("".join(f"{n}\trun R1 at T1, commit abc, report /r.json\n" for n in self.names))
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            records.main(["commit", "--state", str(state), "--status", "0"])
        self.assertIn("gate: every section of this run was reused: its inputs equal those of the passing run(s) "
                      "run R1 at T1, commit abc", output.getvalue())

    def test_a_lane_missing_a_main_commit_runs_what_that_commit_touched(self):
        c0 = self.git("rev-parse", "HEAD").strip()
        self.git("checkout", "-q", "-b", "feature")
        self.write({"internal/config/a.go": "package config\n\nconst B = 1\n"})
        self.commit("the branch's change")
        self.gate("feature", c0, passed=True)
        self.git("checkout", "-q", "main")
        self.write({"web/src/app.ts": "export const a = 2;\n"})
        self.commit("main moves: a console change the branch never saw")
        self.git("merge", "-q", "--no-ff", "--no-edit", "feature")
        reusable, deferrable = self.gate("merged", c0)
        for touched in ("console format", "console unit tests", "selection map", "whole-tree invariants"):
            self.assertNotIn(touched, reusable | deferrable)
        self.assertNotIn("console build", deferrable)
        # What the console change cannot reach keeps the branch's evidence.
        self.assertIn("clients", reusable)


if __name__ == "__main__":
    unittest.main()
