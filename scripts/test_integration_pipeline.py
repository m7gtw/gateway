#!/usr/bin/env python3
"""The resumable integration pipeline (scripts/integration-pipeline.py).

Stand-in steps on a scratch record directory: a failure stops the run and a
second run for the same commit resumes at the failed step without repeating
the ones that finished; another commit starts at the first step; --from and
--only repeat on purpose; a step never runs before the ones it depends on.
The real steps are checked for their order and for the export's own
idempotency (a clone that already holds the commit's public tree is not
exported twice). Offline; nothing is pushed.
"""
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import shutil
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("integration_pipeline", ROOT / "scripts/integration-pipeline.py")
pipeline = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pipeline)


class Resume(unittest.TestCase):
    def setUp(self):
        self.records = Path(tempfile.mkdtemp(prefix="pipeline-"))
        self.addCleanup(shutil.rmtree, self.records, ignore_errors=True)
        self.ran = []
        self.failing = set()

    def steps(self):
        def make(name):
            def step(context):
                self.ran.append(name)
                if name in self.failing:
                    raise pipeline.PipelineError(f"{name} broke")
            return step
        return {name: make(name) for name in pipeline.ORDER}

    def go(self, commit="c" * 40, **kw):
        self.ran = []
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            status = pipeline.run({"commit": commit}, self.steps(), self.records, **kw)
        return status, out.getvalue()

    def test_a_failure_resumes_at_the_failed_step_for_the_same_commit(self):
        self.failing = {"export"}
        status, output = self.go()
        self.assertEqual(status, 1)
        self.assertEqual(self.ran, ["gate", "ci-local", "push", "export"])
        self.assertIn("FAILED at export: export broke", output)
        self.assertIn("it resumes at export", output)
        state = json.loads((self.records / ("c" * 40 + ".json")).read_text())
        self.assertEqual({name: step["status"] for name, step in state["steps"].items()},
                         {"gate": "done", "ci-local": "done", "push": "done", "export": "failed"})

        self.failing = set()
        status, output = self.go()
        self.assertEqual(status, 0, output)
        self.assertEqual(self.ran, ["export", "public-ci"])
        self.assertIn("gate already done", output)
        self.assertIn("is integrated", output)
        # Finished: a third run repeats nothing.
        status, _ = self.go()
        self.assertEqual((status, self.ran), (0, []))

    def test_another_commit_starts_at_the_first_step(self):
        self.go()
        status, _ = self.go(commit="d" * 40)
        self.assertEqual(status, 0)
        self.assertEqual(self.ran, list(pipeline.ORDER))

    def test_from_and_only_repeat_on_purpose(self):
        self.go()
        status, _ = self.go(start="push")
        self.assertEqual((status, self.ran), (0, ["push", "export", "public-ci"]))
        status, _ = self.go(only="ci-local")
        self.assertEqual((status, self.ran), (0, ["ci-local"]))

    def test_a_step_never_runs_before_the_ones_it_follows(self):
        (self.records / ("c" * 40 + ".json")).write_text(json.dumps(
            {"commit": "c" * 40, "steps": {"gate": {"status": "done", "time": "t", "seconds": 1},
                                           "push": {"status": "done", "time": "t", "seconds": 1}}}))
        status, _ = self.go()
        # ci-local was never recorded: it runs, and so does what follows it
        # that is not done; push is not repeated.
        self.assertEqual((status, self.ran), (0, ["ci-local", "export", "public-ci"]))
        with self.assertRaises(pipeline.PipelineError):
            pipeline.run({"commit": "e" * 40}, {"push": lambda context: None}, self.records, only="gate")

    def test_a_damaged_or_foreign_record_is_no_record(self):
        (self.records / ("c" * 40 + ".json")).write_text("{broken")
        self.go()
        self.assertEqual(self.ran, list(pipeline.ORDER))
        (self.records / ("f" * 40 + ".json")).write_text(json.dumps(
            {"commit": "c" * 40, "steps": {name: {"status": "done", "time": "t", "seconds": 1} for name in pipeline.ORDER}}))
        self.go(commit="f" * 40)
        self.assertEqual(self.ran, list(pipeline.ORDER))

    def test_status_lists_every_step(self):
        self.failing = {"push"}
        self.go()
        text = pipeline.status_text(pipeline.load("c" * 40, self.records))
        self.assertRegex(text, r"gate\s+done at ")
        self.assertRegex(text, r"push\s+FAILED at .*: push broke")
        self.assertRegex(text, r"public-ci\s+pending")


class Overrides(unittest.TestCase):
    def test_an_override_of_the_clean_linux_record_is_in_the_summary(self):
        base = Path(tempfile.mkdtemp(prefix="pipeline-"))
        self.addCleanup(shutil.rmtree, base, ignore_errors=True)
        records = base / "pipeline"
        (base / "ci-local").mkdir()
        (base / "ci-local/overrides.log").write_text(
            json.dumps({"commit": "c" * 40, "time": "T", "what": "the push of main", "reason": "Docker is down"}) + "\n"
            + json.dumps({"commit": "d" * 40, "time": "T", "what": "the push of main", "reason": "another commit"}) + "\n")
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            status = pipeline.run({"commit": "c" * 40}, {name: (lambda context: None) for name in pipeline.ORDER}, records)
        self.assertEqual(status, 0)
        self.assertIn("OVERRIDE of the clean-Linux record at T for the push of main: Docker is down", out.getvalue())
        self.assertNotIn("another commit", out.getvalue())
        self.assertIn("OVERRIDE", pipeline.status_text(pipeline.load("c" * 40, records), records))
        self.assertNotIn("OVERRIDE", pipeline.status_text(pipeline.load("e" * 40, records), records))


class RealSteps(unittest.TestCase):
    def test_the_order_is_gate_reproduction_push_export_public_ci(self):
        self.assertEqual(pipeline.ORDER, ("gate", "ci-local", "push", "export", "public-ci"))
        self.assertEqual(set(pipeline.STEPS), set(pipeline.ORDER))

    def calls(self, step, context, tree_matches=False):
        made = []
        with mock.patch.object(pipeline, "call", lambda command, cwd=pipeline.ROOT: made.append([str(part) for part in command])), \
                mock.patch.object(pipeline, "git", lambda *args, cwd=None: "t" * 40), \
                mock.patch.object(pipeline, "public_tree", lambda commit: "t" * 40 if tree_matches else "u" * 40), \
                contextlib.redirect_stdout(io.StringIO()):
            pipeline.STEPS[step](context)
        return made

    def test_each_step_runs_the_script_it_names(self):
        context = {"commit": "c" * 40, "clone": Path("/clone"), "message": "export: x", "by_pull_request": False}
        self.assertEqual(self.calls("gate", context), [["sh", "scripts/quality-gate.sh", "local"]])
        self.assertEqual(self.calls("ci-local", context), [["sh", "scripts/ci-local.sh", "--rev", "c" * 40]])
        self.assertEqual(self.calls("push", context), [["sh", "scripts/push-main.sh"]])
        export = self.calls("export", context)
        self.assertEqual(export[0][1:], ["scripts/export-public.py", "--rev", "c" * 40, "--onto", "/clone", "--message", "export: x"])
        self.assertEqual(export[1], ["git", "push", "origin", "HEAD:main"])

    def test_an_exported_tree_is_not_exported_twice(self):
        context = {"commit": "c" * 40, "clone": Path("/clone"), "message": "export: x", "by_pull_request": False}
        self.assertEqual(self.calls("export", context, tree_matches=True), [["git", "push", "origin", "HEAD:main"]])

    def test_by_pull_request_the_public_ci_replaces_ci_local(self):
        """The pull request's CI is the one full Linux run."""
        self.assertEqual(list(pipeline.pipeline_steps(True)), ["gate", "push", "export"])
        self.assertEqual(list(pipeline.pipeline_steps(False)), list(pipeline.ORDER))

    def test_by_pull_request_the_export_waits_for_the_checks_itself(self):
        context = {"commit": "c" * 40, "clone": Path("/clone"), "message": "export: x", "by_pull_request": True}
        self.assertEqual(self.calls("export", context),
                         [["sh", "scripts/public-export/open-pull-request.sh", "/clone", "export: x", "c" * 40]])

    def test_it_refuses_a_branch_that_is_not_main(self):
        errors = io.StringIO()
        with mock.patch.object(pipeline, "git", lambda *args, cwd=None: "c" * 40), \
                mock.patch.object(pipeline.subprocess, "run", lambda *a, **kw: mock.Mock(stdout="feature\n", returncode=0)), \
                contextlib.redirect_stderr(errors):
            status = pipeline.main(["--public-clone", "/clone", "--message", "m"])
        self.assertEqual(status, 2)
        self.assertIn("not main", errors.getvalue())


if __name__ == "__main__":
    unittest.main()
