#!/usr/bin/env python3
"""scripts/release-evidence.py: a tag needs the pull request's build and main's full run.

The runs and jobs are fixtures shaped like the GitHub API's, and the command
line runs against a stand-in `gh` on PATH. Offline.
"""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/release-evidence.py"
spec = importlib.util.spec_from_file_location("release_evidence", SCRIPT)
evidence = importlib.util.module_from_spec(spec)
spec.loader.exec_module(evidence)

SHA = "a" * 40


def run(id_=7, sha=SHA, event="pull_request", conclusion="success", head="o/r", branch="change", status="completed"):
    return {"id": id_, "head_sha": sha, "event": event, "status": status, "conclusion": conclusion,
            "head_branch": branch, "head_repository": {"full_name": head},
            "html_url": f"https://github.com/o/r/actions/runs/{id_}"}


def push(id_=8, branch="main", **change):
    return run(id_, event="push", branch=branch, **change)


def jobs(conclusion="success", attempt=1):
    return [{"id": attempt * 1000 + i, "name": name, "run_attempt": attempt, "status": "completed",
             "conclusion": conclusion if name == evidence.BUILD else "success"}
            for i, name in enumerate(("CI", evidence.BUILD))]


def find(runs, build_jobs=None):
    return evidence.find_evidence(runs, lambda run_id: jobs() if build_jobs is None else build_jobs, SHA, "o/r")


class Verdict(unittest.TestCase):
    def test_the_pull_request_built_and_main_passed(self):
        build, full = find([run(), push()])
        self.assertEqual((build["id"], full["id"]), (7, 8))

    def test_a_manual_run_is_both(self):
        build, full = find([run(9, event="workflow_dispatch", branch="main")])
        self.assertEqual((build["id"], full["id"]), (9, 9))

    def test_the_workflow_s_job_is_the_one_read(self):
        text = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        self.assertIn(f"\n  release-build:\n    name: {evidence.BUILD}\n", text)

    def refused(self, runs, message, build_jobs=None):
        with self.assertRaises(evidence.EvidenceError) as caught:
            find(runs, build_jobs)
        self.assertIn(message, str(caught.exception))

    def test_without_main_s_run_the_tag_is_refused(self):
        self.refused([run()], "no passed run of every job")

    def test_a_failed_or_running_main_refuses_at_once(self):
        self.refused([run(), push(conclusion="failure")], "run 8 (push): failure")
        self.refused([run(), push(conclusion=None, status="in_progress")], "run 8 (push): in_progress")

    def test_a_push_to_another_branch_is_not_the_full_suite(self):
        self.refused([run(), push(branch="experiment")], "no passed run of every job")
        find([run(), push(branch="release/1.4")])

    def test_a_pull_request_that_skipped_the_build_built_nothing(self):
        self.refused([run(), push()], "no passed run built this commit", build_jobs=jobs("skipped"))
        self.refused([run(), push()], "no passed run built this commit", build_jobs=[])

    def test_the_latest_attempt_of_the_build_decides(self):
        find([run(), push()], build_jobs=jobs("failure", attempt=1) + jobs("success", attempt=2))
        self.refused([run(), push()], "no passed run built this commit",
                     build_jobs=jobs("success", attempt=1) + jobs("failure", attempt=2))

    def test_a_fork_s_run_or_another_commit_s_is_never_evidence(self):
        self.refused([run(head="fork/r"), push()], "no passed run built this commit")
        self.refused([run(sha="b" * 40), push()], "no passed run built this commit")
        self.refused([run(), push(sha="b" * 40)], "no passed run of every job")

    def test_main_s_push_alone_built_nothing(self):
        self.refused([push()], "no passed run built this commit")

    def test_the_newest_passed_run_is_taken(self):
        build, _ = find([run(3), run(5), run(6, conclusion="failure"), push()])
        self.assertEqual(build["id"], 5)


class CommandLine(unittest.TestCase):
    """The script as the evidence job runs it, with a stand-in gh."""

    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="release-evidence-"))
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        (self.dir / "bin").mkdir()
        self.fixture = {"runs": [run(), push()], "jobs": jobs()}
        gh = self.dir / "bin/gh"
        gh.write_text(f"#!{sys.executable}\n" + '''import json, sys
data = json.load(open(sys.argv[0] + ".json"))
endpoint = next(a for a in sys.argv[1:] if a.startswith("repos/"))
kind = "jobs" if "/jobs" in endpoint else "runs"
if kind in data.get("fail", []):
    sys.stderr.write("HTTP 502: Bad Gateway" + chr(10))
    sys.exit(1)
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

    def test_passes_names_both_runs_and_writes_the_summary(self):
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("built by pull_request run 7", done.stdout)
        self.assertIn("every job passed in push run 8", done.stdout)
        self.assertIn("artifacts are published", (self.dir / "summary.md").read_text())
        # The publish job downloads the build run's artifacts.
        self.assertEqual((self.dir / "output").read_text(), "run-id=7\n")

    def test_a_refusal_writes_no_output_and_says_what_to_do(self):
        self.fixture["runs"] = [run(), push(conclusion=None, status="in_progress")]
        done = self.check()
        self.assertEqual(done.returncode, 1)
        self.assertIn("in_progress", done.stderr)
        self.assertIn("gh run rerun", done.stderr)
        self.assertFalse((self.dir / "output").exists())
        self.assertEqual(self.check(sha="HEAD").returncode, 1)

    def test_pretty_printed_output_still_reads(self):
        self.fixture["pretty"] = True
        done = self.check()
        self.assertEqual(done.returncode, 0, done.stderr)

    def test_every_broken_answer_fails_closed(self):
        """A gh failure or output that is not JSON refuses the tag with the
        cause; none reads as an empty, passing answer."""
        for name, (change, message) in {"gh fails on the runs": ({"fail": ["runs"]}, "failed: HTTP 502"),
                                        "gh fails on the jobs": ({"fail": ["jobs"]}, "failed: HTTP 502"),
                                        "not JSON": ({"garbage": ["jobs"]}, "not JSON")}.items():
            with self.subTest(case=name):
                base = dict(self.fixture)
                self.fixture.update(change)
                done = self.check()
                self.fixture = base
                self.assertEqual(done.returncode, 1, done.stdout)
                self.assertIn(message, done.stderr)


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
