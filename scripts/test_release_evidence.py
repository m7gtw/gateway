#!/usr/bin/env python3
"""scripts/release-evidence.py: a tag needs a push run where every release job passed.

The matrix is read from the real workflow and the groups from the real gate;
the runs and jobs are fixtures shaped like the GitHub API's, and the command
line runs against a stand-in `gh` on PATH. Offline.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/release-evidence.py"
spec = importlib.util.spec_from_file_location("release_evidence", SCRIPT)
evidence = importlib.util.module_from_spec(spec)
spec.loader.exec_module(evidence)

WORKFLOW = next(path for path in (ROOT / "scripts/public-export/ci.yml", ROOT / ".github/workflows/ci.yml")
                if path.is_file() and "\n  release:\n" in path.read_text(encoding="utf-8"))
CHECKS = ROOT / "scripts/quality-gate-checks.sh"
SHA = "a" * 40


def expected():
    return evidence.expected_jobs(WORKFLOW.read_text(encoding="utf-8"), CHECKS.read_text(encoding="utf-8"))


def run(id_=7, sha=SHA, event="push", conclusion="success"):
    return {"id": id_, "head_sha": sha, "event": event, "status": "completed", "conclusion": conclusion,
            "html_url": f"https://github.com/o/r/actions/runs/{id_}"}


def jobs(conclusion="success", attempt=1, names=None):
    names = expected() if names is None else names
    return [{"id": attempt * 1000 + i, "name": name, "run_attempt": attempt, "status": "completed",
             "conclusion": conclusion} for i, name in enumerate(names)]


class Matrix(unittest.TestCase):
    def test_the_workflow_covers_every_group_and_shard(self):
        names = expected()
        groups = evidence.gate_groups(CHECKS.read_text(encoding="utf-8"))
        for group in groups:
            self.assertTrue(any(re.fullmatch(rf"Release gate {re.escape(group)}( \d+/\d+)?", n) for n in names), group)
        self.assertEqual(names[-1], evidence.AGGREGATE)
        self.assertEqual(len(names), len(set(names)))

    def test_a_dropped_group_or_shard_is_refused(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        checks = CHECKS.read_text(encoding="utf-8")
        plants = {
            "group dropped": re.sub(r"\n +- \{group: security,[^\n]*", "", text),
            "shard dropped": re.sub(r"\n +- \{group: go-race, shard: 2/7,[^\n]*", "", text),
            "shard twice": text.replace("{group: go-race, shard: 4/7,", "{group: go-race, shard: 3/7,", 1),
            "shard counts differ": text.replace("{group: browser, shard: 5/5,", "{group: browser, shard: 5/6,", 1),
            # checks and go run in the same run's Gate jobs, not here.
            "a group the public release gate does not run": text.replace(
                "{group: package, shard: \"\",", "{group: checks, shard: \"\",", 1),
            "unknown group": text.replace("{group: package,", "{group: packaging,", 1),
            "no release job": text.replace("\n  release:\n", "\n  later:\n", 1),
        }
        for name, planted in plants.items():
            with self.subTest(plant=name):
                self.assertNotEqual(planted, text)
                with self.assertRaises(evidence.EvidenceError):
                    evidence.expected_jobs(planted, checks)
        # A group the public release gate adds without a job.
        grown = checks.replace('public_release_groups="go-race ', 'public_release_groups="lint go-race ', 1)
        self.assertNotEqual(grown, checks)
        with self.assertRaises(evidence.EvidenceError):
            evidence.expected_jobs(text, grown)


class Verdict(unittest.TestCase):
    def find(self, runs, by_run):
        return evidence.find_evidence(runs, lambda run_id: by_run[run_id], SHA, expected())

    def test_every_job_passed(self):
        found, reasons = self.find([run()], {7: jobs()})
        self.assertEqual((found["id"], reasons), (7, []))

    def test_a_failed_skipped_or_missing_job_is_not_evidence(self):
        names = expected()
        cases = {
            "failed shard": [dict(j, conclusion="failure") if j["name"] == "Release gate go-race 2/7" else j for j in jobs()],
            "skipped aggregate": [dict(j, conclusion="skipped") if j["name"] == evidence.AGGREGATE else j for j in jobs()],
            "missing shard": [j for j in jobs() if j["name"] != "Release gate browser 3/5"],
            "still running": [dict(j, status="in_progress", conclusion=None) if j["name"] == names[0] else j for j in jobs()],
        }
        for name, listed in cases.items():
            with self.subTest(case=name):
                found, reasons = self.find([run()], {7: listed})
                self.assertIsNone(found)
                self.assertTrue(reasons and reasons[0].startswith("run 7: "), reasons)

    def test_a_shard_rerun_alone_counts_by_its_latest_attempt(self):
        first = [dict(j, conclusion="failure") if j["name"] == "Release gate browser 4/5" else j for j in jobs(attempt=1)]
        # gh run rerun --failed: attempt 2 reruns the failed shard and the
        # aggregate that needs it; the others keep their attempt-1 result.
        second = [j for j in jobs(attempt=2) if j["name"] in ("Release gate browser 4/5", evidence.AGGREGATE)]
        found, reasons = self.find([run()], {7: first + second})
        self.assertEqual((found["id"], reasons), (7, []))
        # And the other way round: passed first, failed when rerun.
        regressed = [dict(j, conclusion="failure") for j in second]
        found, _ = self.find([run()], {7: jobs(attempt=1) + regressed})
        self.assertIsNone(found)

    def test_only_a_passed_push_or_manual_run_on_the_exact_commit(self):
        for name, runs in {"pull request": [run(event="pull_request")], "other commit": [run(sha="b" * 40)],
                           "failed run": [run(conclusion="failure")], "schedule": [run(event="schedule")]}.items():
            with self.subTest(case=name):
                found, reasons = self.find(runs, {7: jobs()})
                self.assertIsNone(found)
                self.assertTrue(reasons)
        # The newest passing run is taken when an older one failed.
        found, _ = self.find([run(id_=7, conclusion="failure"), run(id_=9)], {9: jobs()})
        self.assertEqual(found["id"], 9)
        # The push to main that carries the release jobs is evidence, and
        # so is a manual run; a run whose release jobs were skipped is not.
        found, _ = self.find([run()], {7: jobs()})
        self.assertEqual(found["id"], 7)
        found, _ = self.find([run(event="workflow_dispatch")], {7: jobs()})
        self.assertEqual(found["id"], 7)
        skipped = [dict(j, conclusion="skipped") if j["name"].startswith("Release gate") else j for j in jobs()]
        found, reasons = self.find([run()], {7: skipped})
        self.assertIsNone(found)
        self.assertIn("skipped", reasons[0])


class CommandLine(unittest.TestCase):
    """The script as the version job runs it, with a stand-in gh."""

    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="release-evidence-"))
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        (self.dir / "bin").mkdir()
        files = {evidence.WORKFLOW: WORKFLOW, evidence.CHECKS: CHECKS}
        self.fixture = {"files": {k: v.read_text(encoding="utf-8") for k, v in files.items()},
                        "runs": [run()], "jobs": jobs()}
        gh = self.dir / "bin/gh"
        gh.write_text(f"#!{sys.executable}\n" + '''import base64, json, sys
data = json.load(open(sys.argv[0] + ".json"))
args = sys.argv[1:]
endpoint = next(a for a in args if a.startswith("repos/"))
kind = "contents" if "/contents/" in endpoint else "jobs" if "/jobs" in endpoint else "runs"
if kind in data.get("fail", []):
    sys.stderr.write("HTTP 502: Bad Gateway" + chr(10))
    sys.exit(1)
if kind == "contents":
    path = endpoint.split("/contents/", 1)[1].split("?", 1)[0]
    print(base64.b64encode(data["files"][path].encode()).decode())
else:
    if kind in data.get("garbage", []):
        print("<html>rate limited</html>")
    for item in data[kind]:
        # Pretty-printed, as a gh that ignored tojson would print it.
        print(json.dumps(item, indent=2) if data.get("pretty") else json.dumps(item))
''')
        gh.chmod(0o755)

    def check(self, sha=SHA, wait=None):
        (self.dir / "bin/gh.json").write_text(json.dumps(self.fixture))
        env = dict(os.environ, PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", GITHUB_STEP_SUMMARY=str(self.dir / "summary.md"))
        extra = [] if wait is None else ["--wait-minutes", str(wait)]
        return subprocess.run([sys.executable, str(SCRIPT), "check", "--repository", "o/r", "--sha", sha, *extra],
                              env=env, capture_output=True, text=True, timeout=60)

    def test_passes_and_writes_the_summary(self):
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("push run 7 passed all", done.stdout)
        self.assertIn("passed all", (self.dir / "summary.md").read_text())

    def test_waits_only_while_a_run_on_the_commit_is_going(self):
        # Every run ended: no wait, whatever --wait-minutes says.
        self.fixture["runs"] = [run(conclusion="failure")]
        started = time.monotonic()
        done = self.check(wait=5)
        self.assertEqual(done.returncode, 1)
        self.assertLess(time.monotonic() - started, 30)
        self.assertNotIn("waiting", done.stderr)
        # A run still going is not evidence; with no time left, it is said.
        self.fixture["runs"] = [dict(run(), status="in_progress", conclusion=None)]
        done = self.check(wait=0)
        self.assertEqual(done.returncode, 1)
        self.assertIn("in_progress", done.stderr)

    def test_refuses_a_failed_shard_or_a_bad_sha(self):
        self.fixture["jobs"] = [dict(j, conclusion="cancelled") if j["name"] == "Release gate go-race 1/7" else j
                                for j in self.fixture["jobs"]]
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("Release gate go-race 1/7: cancelled", done.stderr)
        self.assertIn("gh run rerun", done.stderr)
        self.assertEqual(self.check(sha="HEAD").returncode, 1)

    def test_pretty_printed_output_still_reads(self):
        self.fixture["pretty"] = True
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_every_broken_answer_fails_closed(self):
        """A gh failure, an empty file or output that is not JSON refuses
        the tag with the cause; none reads as an empty, passing answer."""
        cases = {
            "gh fails on the runs": ({"fail": ["runs"]}, "failed: HTTP 502"),
            "gh fails on the jobs": ({"fail": ["jobs"]}, "failed: HTTP 502"),
            "gh fails on a file": ({"fail": ["contents"]}, "cannot read"),
            "not JSON": ({"garbage": ["jobs"]}, "not JSON"),
        }
        for name, (change, message) in cases.items():
            with self.subTest(case=name):
                base = dict(self.fixture)
                self.fixture.update(change)
                done = self.check()
                self.fixture = base
                self.assertEqual(done.returncode, 1, done.stdout)
                self.assertIn(message, done.stderr)
        self.fixture["files"] = dict(self.fixture["files"], **{evidence.CHECKS: ""})
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("is empty", done.stderr)

    def test_a_run_cancelled_while_pending_says_how_to_recover(self):
        self.fixture["runs"] = [run(conclusion="cancelled")]
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("rerun it whole: gh run rerun <run>, or start a manual run", done.stderr)


class Items(unittest.TestCase):
    def test_compact_pretty_and_broken(self):
        self.assertEqual(evidence.json_items('{"a": 1}\n{"b": 2}\n', "x"), [{"a": 1}, {"b": 2}])
        self.assertEqual(evidence.json_items('{\n  "a": 1\n}\n{\n  "b": 2\n}', "x"), [{"a": 1}, {"b": 2}])
        self.assertEqual(evidence.json_items("", "x"), [])
        for broken in ('{"a": 1}\nnope', '[1, 2]', '"text"'):
            with self.assertRaises(evidence.EvidenceError):
                evidence.json_items(broken, "x")


if __name__ == "__main__":
    unittest.main()
