#!/usr/bin/env python3
"""scripts/release-evidence.py: a tag publishes what a passed pull request run built.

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
import unittest
from unittest import mock
import contextlib
import io

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/release-evidence.py"
spec = importlib.util.spec_from_file_location("release_evidence", SCRIPT)
evidence = importlib.util.module_from_spec(spec)
spec.loader.exec_module(evidence)

WORKFLOW = next(path for path in (ROOT / "scripts/public-export/ci.yml", ROOT / ".github/workflows/ci.yml")
                if path.is_file() and "\n  release:\n" in path.read_text(encoding="utf-8"))
CHECKS = ROOT / "scripts/quality-gate-checks.sh"
DAILY = ROOT / ".github/workflows/daily.yml"
SHA = "a" * 40


def expected():
    return evidence.expected_jobs(WORKFLOW.read_text(encoding="utf-8"), CHECKS.read_text(encoding="utf-8"),
                                  DAILY.read_text(encoding="utf-8"))


def run(id_=7, sha=SHA, event="pull_request", conclusion="success", head="o/r"):
    return {"id": id_, "head_sha": sha, "event": event, "status": "completed", "conclusion": conclusion,
            "head_repository": {"full_name": head}, "html_url": f"https://github.com/o/r/actions/runs/{id_}"}


def jobs(conclusion="success", attempt=1, names=None):
    names = expected() if names is None else names
    return [{"id": attempt * 1000 + i, "name": name, "run_attempt": attempt, "status": "completed",
             "conclusion": conclusion} for i, name in enumerate(names)]


class Matrix(unittest.TestCase):
    def test_the_workflow_covers_every_group_and_shard(self):
        names = expected()
        groups = evidence.gate_groups(CHECKS.read_text(encoding="utf-8"))
        for group in groups:
            if group in evidence.DAILY:
                continue
            self.assertTrue(any(re.fullmatch(rf"Release gate {re.escape(group)}( \d+/\d+)?", n) for n in names), group)
        self.assertEqual(names[-2:], [evidence.AGGREGATE, evidence.BUILD])
        self.assertEqual(len(names), len(set(names)))
        # The race round and the fuzzing run daily, never on the pull request.
        self.assertFalse(any(n.startswith(("Release gate go-race", "Release gate fuzz")) for n in names), names)

    def test_a_dropped_group_or_shard_is_refused(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        checks = CHECKS.read_text(encoding="utf-8")
        daily = DAILY.read_text(encoding="utf-8")
        plants = {
            "group dropped": re.sub(r"\n +- \{group: security,[^\n]*", "", text),
            "shard dropped": re.sub(r"\n +- \{group: dynamic-scan, shard: 2/3,[^\n]*", "", text),
            "shard twice": text.replace("{group: dynamic-scan, shard: 2/3,", "{group: dynamic-scan, shard: 1/3,", 1),
            "shard counts differ": text.replace("{group: dynamic-scan, shard: 2/3,", "{group: dynamic-scan, shard: 2/4,", 1),
            "a daily group on the pull request too": text.replace("{group: security, shard: \"\",", "{group: fuzz, shard: \"\",", 1),
            # checks and go run in the same run's Gate jobs, not here.
            "a group the public release gate does not run": text.replace(
                "{group: security, shard: \"\",", "{group: checks, shard: \"\",", 1),
            "unknown group": text.replace("{group: package,", "{group: packaging,", 1),
            "no release job": text.replace("\n  release:\n", "\n  later:\n", 1),
        }
        for name, planted in plants.items():
            with self.subTest(plant=name):
                self.assertNotEqual(planted, text)
                with self.assertRaises(evidence.EvidenceError):
                    evidence.expected_jobs(planted, checks, daily)
        # The daily run dropped a group or a shard.
        for planted in (daily.replace("          - {group: fuzz, shard: 2/2}\n", ""),
                        daily.replace("{group: go-race, shard: 3/7}", "{group: go-race, shard: 2/7}"),
                        daily.replace("group: go-race", "group: go-races")):
            with self.subTest(daily=len(planted)):
                self.assertNotEqual(planted, daily)
                with self.assertRaises(evidence.EvidenceError):
                    evidence.expected_jobs(text, checks, planted)
        # A group the public release gate adds without a job.
        grown = checks.replace('public_release_groups="go-race ', 'public_release_groups="lint go-race ', 1)
        self.assertNotEqual(grown, checks)
        with self.assertRaises(evidence.EvidenceError):
            evidence.expected_jobs(text, grown, daily)


class Verdict(unittest.TestCase):
    def find(self, runs, by_run):
        return evidence.find_evidence(runs, lambda run_id: by_run[run_id], SHA, expected(), "o/r")

    def test_every_job_passed(self):
        found, reasons = self.find([run()], {7: jobs()})
        self.assertEqual((found["id"], reasons), (7, []))

    def test_a_failed_skipped_or_missing_job_is_not_evidence(self):
        names = expected()
        cases = {
            "failed shard": [dict(j, conclusion="failure") if j["name"] == "Release gate dynamic-scan 2/3" else j for j in jobs()],
            "failed build": [dict(j, conclusion="failure") if j["name"] == evidence.BUILD else j for j in jobs()],
            "skipped aggregate": [dict(j, conclusion="skipped") if j["name"] == evidence.AGGREGATE else j for j in jobs()],
            "missing shard": [j for j in jobs() if j["name"] != "Release gate dynamic-scan 1/3"],
            "missing build": [j for j in jobs() if j["name"] != evidence.BUILD],
            "still running": [dict(j, status="in_progress", conclusion=None) if j["name"] == names[0] else j for j in jobs()],
        }
        for name, listed in cases.items():
            with self.subTest(case=name):
                found, reasons = self.find([run()], {7: listed})
                self.assertIsNone(found)
                self.assertTrue(reasons and reasons[0].startswith("run 7: "), reasons)

    def test_a_shard_rerun_alone_counts_by_its_latest_attempt(self):
        first = [dict(j, conclusion="failure") if j["name"] == "Release gate dynamic-scan 1/3" else j for j in jobs(attempt=1)]
        # gh run rerun --failed: attempt 2 reruns the failed shard and the
        # aggregate that needs it; the others keep their attempt-1 result.
        second = [j for j in jobs(attempt=2) if j["name"] in ("Release gate dynamic-scan 1/3", evidence.AGGREGATE)]
        found, reasons = self.find([run()], {7: first + second})
        self.assertEqual((found["id"], reasons), (7, []))
        # And the other way round: passed first, failed when rerun.
        regressed = [dict(j, conclusion="failure") for j in second]
        found, _ = self.find([run()], {7: jobs(attempt=1) + regressed})
        self.assertIsNone(found)

    def test_only_a_passed_own_pull_request_or_manual_run_on_the_exact_commit(self):
        for name, runs in {"push to main": [run(event="push")], "other commit": [run(sha="b" * 40)],
                           "a fork's pull request": [run(head="someone/r")],
                           "no head repository": [dict(run(), head_repository=None)],
                           "failed run": [run(conclusion="failure")], "schedule": [run(event="schedule")]}.items():
            with self.subTest(case=name):
                found, reasons = self.find(runs, {7: jobs()})
                self.assertIsNone(found)
                self.assertTrue(reasons)
        # The newest passing run is taken when an older one failed.
        found, _ = self.find([run(id_=7, conclusion="failure"), run(id_=9)], {9: jobs()})
        self.assertEqual(found["id"], 9)
        # The pull request run that carries the release jobs is evidence,
        # and so is a manual run; a run whose release jobs were skipped is not.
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
        files = {evidence.WORKFLOW: WORKFLOW, evidence.CHECKS: CHECKS, evidence.DAILY_WORKFLOW: DAILY}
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

    def check(self, sha=SHA):
        (self.dir / "bin/gh.json").write_text(json.dumps(self.fixture))
        env = dict(os.environ, PATH=f"{self.dir / 'bin'}:{os.environ['PATH']}", GITHUB_STEP_SUMMARY=str(self.dir / "summary.md"))
        return subprocess.run([sys.executable, str(SCRIPT), "check", "--repository", "o/r", "--sha", sha,
                               "--github-output", str(self.dir / "output")],
                              env=env, capture_output=True, text=True, timeout=60)

    def test_passes_names_the_run_and_writes_the_summary(self):
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("pull_request run 7 passed all", done.stdout)
        self.assertIn("passed all", (self.dir / "summary.md").read_text())
        # The publish job downloads this run's artifacts.
        self.assertEqual((self.dir / "output").read_text(), "run-id=7\n")

    def test_a_run_still_going_refuses_at_once(self):
        self.fixture["runs"] = [dict(run(), status="in_progress", conclusion=None)]
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("in_progress", done.stderr)
        self.assertFalse((self.dir / "output").exists())

    def test_refuses_a_failed_shard_or_a_bad_sha(self):
        self.fixture["jobs"] = [dict(j, conclusion="cancelled") if j["name"] == "Release gate dynamic-scan 1/3" else j
                                for j in self.fixture["jobs"]]
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("Release gate dynamic-scan 1/3: cancelled", done.stderr)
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


def record(**change):
    base = {"version": "1.2.3", "commit": SHA, "run_id": "7", "index_digest": "sha256:" + "1" * 64,
            "archive_sha256": {"linux/amd64": "2" * 64, "linux/arm64": "3" * 64}, "sums_sha256": "4" * 64,
            "sbom_source_sha256": "5" * 64, "sbom_sha256": {"linux/amd64": "6" * 64, "linux/arm64": "7" * 64}}
    return base | change


class Record(unittest.TestCase):
    """The release build's record: what the publish job checks every
    downloaded artifact against."""

    def test_a_record_of_this_commit_and_version_gives_every_digest(self):
        outputs = evidence.check_record(record(), SHA, "1.2.3")
        self.assertEqual(outputs, {"index-digest": "sha256:" + "1" * 64, "sums-sha256": "4" * 64,
                                   "sbom-source-sha256": "5" * 64, "amd64-sha256": "2" * 64,
                                   "sbom-linux-amd64-sha256": "6" * 64, "arm64-sha256": "3" * 64,
                                   "sbom-linux-arm64-sha256": "7" * 64})

    def test_another_commit_version_or_a_missing_digest_is_refused(self):
        for name, planted in {"other commit": record(commit="b" * 40), "other version": record(version="1.2.4"),
                              "no index": record(index_digest="1" * 64),
                              "no arm64 archive": record(archive_sha256={"linux/amd64": "2" * 64}),
                              "short sums": record(sums_sha256="4" * 63),
                              "no image SBOM": record(sbom_sha256={})}.items():
            with self.subTest(case=name), self.assertRaises(evidence.EvidenceError):
                evidence.check_record(planted, SHA, "1.2.3")

    def test_the_command_writes_the_outputs(self):
        with tempfile.TemporaryDirectory() as temporary:
            path, out = Path(temporary) / "build.json", Path(temporary) / "out"
            path.write_text(json.dumps(record()))
            done = subprocess.run([sys.executable, str(SCRIPT), "record", "--record", str(path), "--sha", SHA,
                                   "--version", "1.2.3", "--github-output", str(out)],
                                  capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertIn("sums-sha256=" + "4" * 64 + "\n", out.read_text())
            done = subprocess.run([sys.executable, str(SCRIPT), "record", "--record", str(path), "--sha", SHA,
                                   "--version", "9.9.9"], capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 1)
            self.assertIn("not 9.9.9", done.stderr)


class Daily(unittest.TestCase):
    """A red daily run on main (the race round, the fuzzing, the browser
    suite) fails the check; the tag runs it with --advisory, a warning."""

    def daily(self, id_, conclusion, status="completed", branch="main", when="2026-12-10T04:23:00Z"):
        return {"id": id_, "status": status, "conclusion": conclusion, "head_branch": branch, "created_at": when,
                "head_sha": "b" * 40, "html_url": f"https://github.com/o/r/actions/runs/{id_}"}

    def test_the_latest_completed_run_on_main_decides(self):
        green = self.daily(1, "success", when="2026-12-09T04:23:00Z")
        red = self.daily(2, "failure")
        self.assertTrue(evidence.daily_verdict([green])[0])
        ok, message = evidence.daily_verdict([green, red])
        self.assertFalse(ok)
        self.assertIn("ended failure", message)
        # A later green run clears it; a run still going does not count.
        self.assertTrue(evidence.daily_verdict([red, self.daily(3, "success", when="2026-12-11T04:23:00Z")])[0])
        self.assertFalse(evidence.daily_verdict([red, self.daily(4, None, status="in_progress",
                                                                  when="2026-12-11T04:23:00Z")])[0])
        # A cancelled run is not a pass; another branch's run does not count.
        self.assertFalse(evidence.daily_verdict([self.daily(5, "cancelled")])[0])
        self.assertTrue(evidence.daily_verdict([green, self.daily(6, "failure", branch="other")])[0])

    def test_advisory_reports_a_red_run_and_lets_the_tag_through(self):
        # The tag runs it with --advisory (AGENTS.md rule 17): a red daily run
        # is a warning in the release summary, not a refusal.
        red = [self.daily(2, "failure")]
        for advisory, code in ((False, 1), (True, 0)):
            out, err = io.StringIO(), io.StringIO()
            with mock.patch.object(evidence, "gh_lines", return_value=red), \
                    contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                argv = ["daily", "--repository", "o/r"] + (["--advisory"] if advisory else [])
                self.assertEqual(evidence.main(argv), code)
            if advisory:
                self.assertIn("::warning::", err.getvalue())
                self.assertNotIn("::warning::", out.getvalue())
                self.assertIn("ended failure", out.getvalue())
            else:
                self.assertIn("ended failure", err.getvalue())

    def test_advisory_never_refuses_when_the_runs_cannot_be_read(self):
        failing = mock.patch.object(evidence, "gh_lines", side_effect=evidence.EvidenceError("api down"))
        for advisory, code in ((False, 1), (True, 0)):
            out, err = io.StringIO(), io.StringIO()
            with failing, contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                argv = ["daily", "--repository", "o/r"] + (["--advisory"] if advisory else [])
                self.assertEqual(evidence.main(argv), code)
            self.assertIn("api down", err.getvalue())

    def test_no_run_yet_is_said_and_accepted(self):
        ok, message = evidence.daily_verdict([])
        self.assertTrue(ok)
        self.assertIn("no daily run", message)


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
