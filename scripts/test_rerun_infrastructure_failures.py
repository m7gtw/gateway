#!/usr/bin/env python3
"""scripts/rerun-infrastructure-failures.py against a stand-in GitHub API.

A run whose every failed job shows an infrastructure cause is rerun, within
its bounds, unless it is a run of the release workflow, which gets an issue
and is never rerun; a run with a job that failed for any other reason is left
alone; the third failed attempt opens one issue, once; nothing the script
calls can approve a deployment. The causes are checked on log excerpts of
the shapes the services print, and on failures that are about the commit.
Offline.
"""
import datetime
import importlib.util
import json
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("rerun", ROOT / "scripts/rerun-infrastructure-failures.py")
rerun = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rerun)

NOW = datetime.datetime(2026, 12, 11, 12, 0, tzinfo=datetime.timezone.utc)
WORKFLOW = (ROOT / ".github/workflows/rerun-infrastructure-failures.yml").read_text(encoding="utf-8")
REKOR = ('2026-12-11T10:00:01Z Error: signing ghcr.io/m7gtw/gateway@sha256:abc: [POST /api/v1/log/entries]'
         '[502] createLogEntryBadGateway rekor.sigstore.dev\n2026-12-11T10:00:02Z ##[error]Process completed with exit code 1.\n')
TEST_FAILURE = ("--- FAIL: TestQuotaLedger (0.01s)\n    ledger_test.go:41: got 3, want 4\nFAIL\n"
                "##[error]Process completed with exit code 1.\n")
CI = """name: CI
on:
  pull_request:
jobs:
  stages:
    name: Gate ${{ matrix.job }}
    runs-on: ubuntu-24.04
    steps:
      - run: make
  gate:
    name: Public quality gate and Go coverage
    if: ${{ always() }}
    needs: [stages]
    runs-on: ubuntu-24.04
    steps:
      - run: make
  report:
    name: Report
    needs: gate
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: make
  lint:
    runs-on: ubuntu-24.04
    steps:
      - run: make
"""


def run_of(run_id, attempt=1, path=".github/workflows/ci.yml", name="CI", conclusion="failure", status="completed",
           branch="change", event="pull_request", created="2026-12-11T10:00:00Z"):
    return {"id": run_id, "name": name, "path": path, "status": status, "conclusion": conclusion, "run_attempt": attempt,
            "head_branch": branch, "event": event, "created_at": created, "head_sha": "a" * 40,
            "html_url": f"https://github.com/m7gtw/gateway/actions/runs/{run_id}"}


class GitHub:
    """The API the script reads and writes, from fixtures; every call kept."""

    def __init__(self, runs, jobs, logs=None, notes=None, issues=(), active=(), workflow=CI, releases=()):
        self.runs, self.jobs, self.logs, self.notes = runs, jobs, logs or {}, notes or {}
        self.issues, self.active, self.workflow, self.calls = list(issues), list(active), workflow, []
        self.comments, self.releases = {}, list(releases)

    def __call__(self, path, *args):
        self.calls.append((path, *args))
        path = path.removeprefix("repos/m7gtw/gateway/")
        if "POST" in args:
            if path == "issues":
                fields = dict(arg.split("=", 1) for arg in args if "=" in arg)
                self.issues.append({"number": len(self.issues) + 1, "state": "open", "title": fields["title"],
                                    "body": fields["body"]})
                return "{}"
            match = re.fullmatch(r"issues/(\d+)/comments", path)
            if match:
                self.comments.setdefault(int(match.group(1)), []).append(dict(arg.split("=", 1) for arg in args if "=" in arg))
                return "{}"
            if re.fullmatch(r"actions/runs/\d+/rerun-failed-jobs", path):
                return ""
            raise AssertionError(f"an unexpected write: {path}")
        if path.startswith("actions/runs?created="):
            page = int(path.split("&page=")[1])
            return json.dumps({"workflow_runs": self.runs[(page - 1) * 100:page * 100]})
        if path.startswith("actions/runs?status="):
            status = path.split("status=")[1].split("&")[0]
            return json.dumps({"workflow_runs": [run for run in self.active if run["status"] == status]})
        match = re.fullmatch(r"actions/runs/(\d+)/jobs\?filter=latest&per_page=100", path)
        if match:
            return json.dumps({"jobs": [{"id": job_id, "name": name, "conclusion": conclusion}
                                        for job_id, name, conclusion in self.jobs[int(match.group(1))]]})
        match = re.fullmatch(r"check-runs/(\d+)/annotations\?per_page=100", path)
        if match:
            return json.dumps([{"message": text} for text in self.notes.get(int(match.group(1)), [])])
        match = re.fullmatch(r"actions/jobs/(\d+)/logs", path)
        if match:
            if int(match.group(1)) not in self.logs:
                raise rerun.Failed("no log")
            return self.logs[int(match.group(1))]
        if path.startswith("contents/"):
            if self.workflow is None:
                raise rerun.Failed("no file")
            return self.workflow
        match = re.fullmatch(r"issues/(\d+)/comments\?per_page=100", path)
        if match:
            return json.dumps(self.comments.get(int(match.group(1)), []))
        if path == "releases?per_page=100":
            return json.dumps(self.releases)
        if path.startswith("issues?"):
            state = path.split("state=")[1].split("&")[0]
            return json.dumps([issue for issue in self.issues if state == "all" or issue["state"] == state])
        raise AssertionError(f"an unexpected read: {path}")

    def writes(self):
        return [call[0].removeprefix("repos/m7gtw/gateway/") for call in self.calls if "POST" in call]


def one_pass(github, **kw):
    lines = []
    done = rerun.Pass("m7gtw/gateway", api=github, now=NOW, out=lines.append, **kw).run()
    return done, "\n".join(lines)


class Causes(unittest.TestCase):
    def test_infrastructure_failures_are_recognised(self):
        for name, text in (
                ("transparency log unavailable", REKOR),
                # The line of the outage of 2026-12-11, from the publish job's log.
                ("transparency log unavailable",
                 'error during command execution: signing [ghcr.io/m7gtw/gateway@sha256:94f5]: recursively signing: signing digest: '
                 'signing bundle: error signing bundle: Post "https://rekor.sigstore.dev/api/v1/log/entries": giving up after 2 '
                 'attempt(s): status 500: {"code":500,"message":"unexpected result from transparency log"}\n'
                 "2026-12-11T12:47:49.9838972Z ##[error]Process completed with exit code 1."),
                ("transparency log unavailable", "error: tlog upload: 503 Service Unavailable\n##[error]exit 1"),
                ("transparency log unavailable", "Failed to persist attestation: fulcio.sigstore.dev: context deadline exceeded\n##[error]x"),
                ("registry or download timeout", 'Error: Get "https://ghcr.io/v2/": net/http: TLS handshake timeout\n##[error]exit 1'),
                ("registry or download timeout", "toomanyrequests: You have reached your pull rate limit. docker.io/library/node\n##[error]x"),
                ("registry or download timeout", "npm error network request to https://registry.npmjs.org/astro failed, reason: ECONNRESET\n##[error]x"),
                ("registry or download timeout", 'go: downloading: Get "https://proxy.golang.org/x/@v/v1.zip": dial tcp: i/o timeout\n##[error]x'),
                ("runner lost", "##[error]The runner has received a shutdown signal. This can happen when the runner service is stopped."),
                ("runner lost", "##[error]The hosted runner lost communication with the server."),
                ("action download failed", "##[error]Failed to download action 'https://api.github.com/repos/actions/checkout/tarball/3d3'")):
            with self.subTest(text=text):
                self.assertEqual(rerun.cause(rerun.error_context(text)), name)

    def test_failures_about_the_commit_are_not(self):
        for text in (TEST_FAILURE,
                     "scripts/x.py:3: gosec G101\n##[error]Process completed with exit code 1.",
                     "workflow lint failed: fix the workflow\n##[error]Process completed with exit code 1.",
                     "expected status 503 from the gateway, got 200\n##[error]Process completed with exit code 1.",
                     "##[error]The job running on runner X has exceeded the maximum execution time of 30 minutes.",
                     # An artifact that is gone (expired, never uploaded) is not an outage.
                     "##[error]Unable to download artifact(s): Artifact not found for name: release-build-record",
                     # A service of the change's own that did not answer, and a status the test asked for.
                     "smoke: ghcr.io/m7gtw/gateway:pr did not answer: connection refused\n##[error]Process completed with exit code 1.",
                     "curl: (22) The requested URL returned error: 500 from ghcr.io/m7gtw/gateway:pr\n##[error]exit 22",
                     "cosign verify: the sigstore bundle holds 500 bytes, want 512\n##[error]exit 1",
                     "", "no error line at all: rekor 502"):
            with self.subTest(text=text):
                self.assertIsNone(rerun.cause(rerun.error_context(text)))

    def test_only_the_last_error_decides(self):
        """A step allowed to fail (continue-on-error) met an outage and its
        retry passed; the job then failed on the commit. The outage's error
        line is not the one that failed the job."""
        log = REKOR + "provenance: second try passed\n" * (rerun.CONTEXT_LINES + 5) + TEST_FAILURE
        self.assertIsNone(rerun.cause(rerun.error_context(log)))
        # The other order is an outage: the job's last error is the service's.
        self.assertEqual(rerun.cause(rerun.error_context(TEST_FAILURE + "x\n" * (rerun.CONTEXT_LINES + 5) + REKOR)),
                         "transparency log unavailable")

    def test_only_the_lines_around_an_error_are_read(self):
        """A service's name far above the error, in a passing step's output,
        is not the failure's cause."""
        far = "pulled ghcr.io/x: 503 retried, ok\n" + "line\n" * (rerun.CONTEXT_LINES + 5) + TEST_FAILURE
        self.assertIsNone(rerun.cause(rerun.error_context(far)))
        near = "line\n" * 100 + 'Get "https://ghcr.io/v2/": 503 Service Unavailable\n' + "line\n" * 5 + "##[error]exit 1\n"
        self.assertEqual(rerun.cause(rerun.error_context(near)), "registry or download timeout")


class OnePass(unittest.TestCase):
    def test_a_run_failed_by_infrastructure_alone_is_rerun(self):
        github = GitHub([run_of(1)], {1: [(11, "Release image (nothing pushed)", "failure"), (12, "lint", "success")]},
                        logs={11: REKOR})
        done, output = one_pass(github)
        self.assertEqual(done, {1: "rerun"})
        self.assertEqual(github.writes(), ["actions/runs/1/rerun-failed-jobs"])
        self.assertIn("attempt 2 of 3: Release image (nothing pushed): transparency log unavailable", output)

    def test_the_log_is_asked_for_with_its_colour_sequences(self):
        """The GitHub CLI refuses to print a response with terminal escape
        sequences, which every job log has, unless told to; one that does
        not know the flag prints it as it is."""
        github = GitHub([run_of(1)], {1: [(11, "lint", "failure")]}, logs={11: REKOR})
        self.assertEqual(one_pass(github)[0], {1: "rerun"})
        self.assertIn(("repos/m7gtw/gateway/actions/jobs/11/logs", "--allow-escape-sequences"), github.calls)

        class Older(GitHub):
            def __call__(self, path, *args):
                if "--allow-escape-sequences" in args:
                    self.calls.append((path, *args))
                    raise rerun.Failed("gh api failed: unknown flag: --allow-escape-sequences")
                return super().__call__(path, *args)
        older = Older([run_of(1)], {1: [(11, "lint", "failure")]}, logs={11: REKOR})
        self.assertEqual(one_pass(older)[0], {1: "rerun"})

        class Refusing(GitHub):
            def __call__(self, path, *args):
                if path.endswith("/logs"):
                    raise rerun.Failed("gh api failed: HTTP 410: the log is gone")
                return super().__call__(path, *args)
        self.assertEqual(one_pass(Refusing([run_of(1)], {1: [(11, "lint", "failure")]}, logs={11: REKOR}))[0], {1: "content"})

    def test_a_lost_runner_is_read_from_the_annotations(self):
        github = GitHub([run_of(1)], {1: [(11, "lint", "failure")]},
                        notes={11: ["The hosted runner lost communication with the server."]})
        self.assertEqual(one_pass(github)[0], {1: "rerun"})

    def test_an_annotation_proves_only_a_lost_runner(self):
        """Annotations carry every step's error, a tolerated step's too: only
        a lost runner, which leaves no log, is read from them."""
        github = GitHub([run_of(1)], {1: [(11, "lint", "failure")]}, logs={11: TEST_FAILURE},
                        notes={11: ["[POST /api/v1/log/entries][502] createLogEntryBadGateway rekor.sigstore.dev"]})
        self.assertEqual(one_pass(github)[0], {1: "content"})

    def test_a_cancelled_or_timed_out_job_keeps_the_run_as_it_is(self):
        for conclusion in ("cancelled", "timed_out"):
            github = GitHub([run_of(1)], {1: [(11, "lint", "failure"), (12, "Gate unit", conclusion)]}, logs={11: REKOR})
            done, output = one_pass(github)
            self.assertEqual((done, github.writes()), ({1: "content"}, []), conclusion)
            self.assertIn("Gate unit", output)

    def test_every_page_of_the_day_s_runs_is_read(self):
        own = [run_of(1000 + n, conclusion="success", path=rerun.OWN_WORKFLOW, branch="main", event="schedule",
                      created=f"2026-12-11T11:{n % 60:02d}:00Z") for n in range(100)]
        github = GitHub(own + [run_of(1, created="2026-12-11T09:00:00Z")], {1: [(11, "lint", "failure")]}, logs={11: REKOR})
        self.assertEqual(one_pass(github)[0], {1: "rerun"})
        self.assertEqual([call[0].split("&page=")[1] for call in github.calls if "actions/runs?created=" in call[0]], ["1", "2"])

    def test_a_failure_about_the_commit_is_never_rerun(self):
        for jobs, logs in (
                # One job failed its tests.
                ({1: [(11, "lint", "failure")]}, {11: TEST_FAILURE}),
                # Infrastructure in one job, a test failure in another: the run is about the commit.
                ({1: [(11, "lint", "failure"), (12, "Gate unit", "failure")]}, {11: REKOR, 12: TEST_FAILURE}),
                # A job with no log and no annotation is not known to be infrastructure.
                ({1: [(11, "lint", "failure")]}, {})):
            github = GitHub([run_of(1)], jobs, logs=logs)
            done, output = one_pass(github)
            self.assertEqual((done, github.writes()), ({1: "content"}, []))
            self.assertIn("left alone", output)

    def test_a_job_that_failed_because_one_it_needs_did_does_not_block_the_rerun(self):
        jobs = {1: [(11, "Gate static-1", "failure"), (12, "Public quality gate and Go coverage", "failure"),
                    (13, "Report", "failure")]}
        logs = {11: REKOR, 12: "stage static-1 failed\n##[error]Process completed with exit code 1.\n",
                13: "##[error]Process completed with exit code 1.\n"}
        github = GitHub([run_of(1)], jobs, logs=logs)
        done, output = one_pass(github)
        self.assertEqual(done, {1: "rerun"})
        self.assertIn("Public quality gate and Go coverage: a job it needs failed", output)
        self.assertIn("Report: a job it needs failed", output)
        # The needed job passed and the aggregate failed by itself: about the commit.
        github = GitHub([run_of(1)], {1: [(11, "Gate static-1", "success"), (12, "Public quality gate and Go coverage", "failure"),
                                          (14, "lint", "failure")]}, logs={**logs, 14: REKOR})
        self.assertEqual(one_pass(github)[0], {1: "content"})
        # Without the workflow's file nothing is excused.
        github = GitHub([run_of(1)], jobs, logs=logs, workflow=None)
        self.assertEqual(one_pass(github)[0], {1: "content"})

    def test_it_stops_at_three_attempts_and_opens_one_issue(self):
        jobs = {1: [(11, "Release image (nothing pushed)", "failure")]}
        github = GitHub([run_of(1, attempt=2)], jobs, logs={11: REKOR})
        self.assertEqual(one_pass(github)[0], {1: "rerun"})
        github = GitHub([run_of(1, attempt=3)], jobs, logs={11: REKOR})
        done, output = one_pass(github)
        self.assertEqual((done, github.writes()), ({1: "gave-up"}, ["issues"]))
        issue = github.issues[0]
        self.assertEqual(issue["title"], "Reruns did not clear an infrastructure failure: CI run 1")
        self.assertIn("failed 3 times", issue["body"])
        self.assertIn("`Release image (nothing pushed)`: transparency log unavailable", issue["body"])
        self.assertIn("gh run rerun 1 --repo m7gtw/gateway --failed", issue["body"])
        # The next pass finds the issue and writes nothing.
        github.calls = []
        done, output = one_pass(github)
        self.assertEqual((done, github.writes(), len(github.issues)), ({1: "reported"}, [], 1))

    def release(self, attempt=1, jobs=None, **kw):
        jobs = jobs or {7: [(71, "Push to GHCR (private), record the digest", "failure")]}
        return GitHub([run_of(7, attempt=attempt, path=".github/workflows/deliver.yml", name="Deliver", branch="main",
                              event="push")], jobs, logs={71: REKOR, 72: REKOR}, **kw)

    def test_a_release_run_is_never_rerun_and_gets_an_issue(self):
        """The publish job waits in a protected environment: an outage there
        opens an issue for the maintainer, at the first attempt and at any."""
        for attempt in (1, 2, 3):
            github = self.release(attempt)
            done, output = one_pass(github)
            self.assertEqual((done, github.writes()), ({7: "by-hand"}, ["issues"]), attempt)
            self.assertIn("never rerun from here", output)
        issue = github.issues[0]
        self.assertEqual(issue["title"], "Delivery run 7 failed on infrastructure: rerun it by hand")
        for text in ("of `main`", "run 7, attempt 3", "https://github.com/m7gtw/gateway/actions/runs/7",
                     "`Push to GHCR (private), record the digest`: transparency log unavailable",
                     "`gh run rerun 7 --repo m7gtw/gateway --failed`", "approve the delivery if prompted"):
            self.assertIn(text, issue["body"])
        # No job of the workflow is rerun, the ones before the approval neither.
        github = self.release(jobs={7: [(72, "Tag matches the declared version", "failure")]})
        self.assertEqual((one_pass(github)[0], github.writes()), ({7: "by-hand"}, ["issues"]))
        # Not held back by other runs, and it takes no pass's one rerun from a CI run.
        busy = [run_of(8, status="in_progress", conclusion=None), run_of(9, status="queued", conclusion=None, branch="b")]
        self.assertEqual(one_pass(self.release(active=busy))[0], {7: "by-hand"})
        github = self.release()
        github.runs.append(run_of(1, created="2026-12-11T09:00:00Z"))
        github.jobs[1] = [(11, "lint", "failure")]
        github.logs[11] = REKOR
        self.assertEqual(one_pass(github)[0], {7: "by-hand", 1: "rerun"})
        self.assertEqual(github.writes(), ["issues", "actions/runs/1/rerun-failed-jobs"])

    def test_the_release_issue_is_written_once_per_attempt(self):
        github = self.release()
        one_pass(github)
        github.calls = []
        done, output = one_pass(github)
        self.assertEqual((done, github.writes(), len(github.issues), github.comments), ({7: "reported"}, [], 1, {}))
        self.assertIn("already names this attempt", output)
        # The maintainer reran it and the service was still down: the open issue is updated.
        github.runs[0]["run_attempt"] = 2
        done, output = one_pass(github)
        self.assertEqual((done, github.writes(), len(github.issues)), ({7: "by-hand"}, ["issues/1/comments"], 1))
        self.assertIn("run 7, attempt 2", github.comments[1][0]["body"])
        github.calls = []
        self.assertEqual((one_pass(github)[0], github.writes()), ({7: "reported"}, []))
        # Closed, the issue still holds its attempts: neither is written again,
        # however many passes follow.
        github.issues[0]["state"] = "closed"
        for _pass in range(3):
            github.calls = []
            done, output = one_pass(github)
            self.assertEqual((done, github.writes(), len(github.issues)), ({7: "reported"}, [], 1))
        self.assertIn("issue #1 already names this attempt", output)
        github.runs[0]["run_attempt"] = 1
        github.calls = []
        self.assertEqual((one_pass(github)[0], github.writes(), len(github.issues)), ({7: "reported"}, [], 1))
        # A new attempt that fails the same way is new: with no open issue it opens one.
        github.runs[0]["run_attempt"] = 3
        github.calls = []
        self.assertEqual((one_pass(github)[0], github.writes(), len(github.issues)), ({7: "by-hand"}, ["issues"], 2))
        self.assertIn("run 7, attempt 3", github.issues[1]["body"])
        github.issues[1]["state"] = "closed"
        github.calls = []
        self.assertEqual((one_pass(github)[0], github.writes()), ({7: "reported"}, []))

    def test_a_release_run_of_a_tag_older_than_the_newest_published_release_is_ignored(self):
        def published(tag, **kw):
            return {"tag_name": tag, "draft": False, "prerelease": False, **kw}

        def tagged(tag, releases):
            github = self.release(releases=releases)
            github.runs[0]["head_branch"] = tag
            done, output = one_pass(github)
            return done[7], github.writes(), output

        # 0.1.3 was never published and 0.1.4 shipped its content: superseded.
        status, writes, output = tagged("v0.1.3", [published("v0.1.2"), published("v0.1.4")])
        self.assertEqual((status, writes), ("superseded", []))
        self.assertIn("v0.1.3 is older than the newest published release v0.1.4", output)
        for tag, releases in (("v0.1.3", [published("v0.1.10")]), ("v0.1.4-rc.1", [published("v0.1.4")]),
                              ("v0.1.4-rc.1", [published("v0.1.4-rc.2", prerelease=True), published("v0.1.4")])):
            with self.subTest(tag=tag, releases=releases):
                self.assertEqual(tagged(tag, releases)[:2], ("superseded", []))
        # The newest tag, a newer one, or nothing published newer: the issue is opened.
        for tag, releases in (("v0.1.4", [published("v0.1.4")]), ("v0.1.5", [published("v0.1.4")]),
                              ("v0.1.5", []), ("v0.2.0-rc.1", [published("v0.1.9")]),
                              ("v0.1.3", [published("v0.1.2")]),
                              # A draft or a candidate is not a published release.
                              ("v0.1.3", [published("v0.1.4", draft=True)]),
                              ("v0.1.3", [published("v0.1.4-rc.1", prerelease=True)]),
                              # A tag or a release name this cannot order is never a reason to stay silent.
                              ("v0.1.3", [published("nightly")]), ("release-candidate", [published("v0.1.4")])):
            with self.subTest(tag=tag, releases=releases):
                self.assertEqual(tagged(tag, releases)[:2], ("by-hand", ["issues"]))

    def test_only_runs_of_the_last_24_hours_are_read(self):
        """Whatever the API returns: a failure older than the window never
        comes back, a release run's or any other's."""
        for created, expected in (("2026-12-10T11:59:59Z", {}), ("2026-12-09T08:00:00Z", {}),
                                  ("2026-12-10T12:00:01Z", {7: "by-hand"})):
            github = self.release()
            github.runs[0]["created_at"] = created
            self.assertEqual((one_pass(github)[0], bool(github.writes())), (expected, bool(expected)), created)
        for created, expected in (("2026-12-10T11:00:00Z", {}), ("2026-12-10T13:00:00Z", {1: "rerun"})):
            github = GitHub([run_of(1, created=created)], {1: [(11, "lint", "failure")]}, logs={11: REKOR})
            self.assertEqual(one_pass(github)[0], expected, created)

    def test_a_release_failure_about_the_commit_gets_no_issue(self):
        github = self.release()
        github.logs[71] = TEST_FAILURE
        self.assertEqual((one_pass(github)[0], github.writes()), ({7: "content"}, []))
        self.assertEqual(one_pass(self.release(), dry_run=True)[0], {7: "by-hand"})

    def test_one_rerun_per_pass_and_none_while_other_runs_are_active(self):
        runs = [run_of(1, branch="a"), run_of(2, branch="b", created="2026-12-11T09:00:00Z")]
        jobs = {1: [(11, "lint", "failure")], 2: [(21, "lint", "failure")]}
        github = GitHub(runs, jobs, logs={11: REKOR, 21: REKOR})
        self.assertEqual(one_pass(github)[0], {1: "rerun", 2: "deferred"})
        self.assertEqual(github.writes(), ["actions/runs/1/rerun-failed-jobs"])
        active = [run_of(7, status="in_progress", conclusion=None), run_of(8, status="queued", conclusion=None)]
        github = GitHub(runs[:1], jobs, logs={11: REKOR}, active=active)
        done, output = one_pass(github)
        self.assertEqual((done, github.writes()), ({1: "deferred"}, []))
        self.assertIn("other runs are queued or running", output)
        # One other run, or this workflow's own pass, does not hold it back.
        own = run_of(9, status="in_progress", conclusion=None, path=rerun.OWN_WORKFLOW)
        github = GitHub(runs[:1], jobs, logs={11: REKOR}, active=[active[0], own])
        self.assertEqual(one_pass(github)[0], {1: "rerun"})

    def test_only_the_newest_run_of_a_workflow_branch_and_event_and_never_its_own(self):
        runs = [run_of(3, conclusion="success", created="2026-12-11T11:00:00Z"),
                run_of(1, created="2026-12-11T10:00:00Z"),
                run_of(4, status="in_progress", conclusion=None, branch="other"),
                run_of(5, conclusion="cancelled", branch="third"),
                run_of(6, path=rerun.OWN_WORKFLOW, name="Rerun infrastructure failures", branch="main", event="schedule")]
        github = GitHub(runs, {1: [(11, "lint", "failure")], 6: [(61, "rerun", "failure")]}, logs={11: REKOR, 61: REKOR})
        done, output = one_pass(github)
        self.assertEqual((done, github.writes()), ({}, []))
        self.assertIn("no failed run to read", output)
        # The window is the last day.
        self.assertIn("actions/runs?created=%3E2026-12-10T12:00:00Z", github.calls[0][0])

    def test_a_dry_run_writes_nothing(self):
        github = GitHub([run_of(1), run_of(2, attempt=3, branch="b")], {1: [(11, "lint", "failure")], 2: [(21, "lint", "failure")]},
                        logs={11: REKOR, 21: REKOR})
        done, _ = one_pass(github, dry_run=True)
        self.assertEqual((done, github.writes()), ({1: "rerun", 2: "gave-up"}, []))

    def test_an_api_failure_fails_the_pass(self):
        def broken(*args):
            raise rerun.Failed("gh api failed: 502")
        with self.assertRaises(rerun.Failed):
            rerun.Pass("m7gtw/gateway", api=broken, now=NOW, out=lambda line: None).run()


class NeedsOfTheRealWorkflows(unittest.TestCase):
    def needed(self, workflow, name):
        text = (ROOT / ".github/workflows" / workflow).read_text(encoding="utf-8")
        return sorted(pattern.pattern for reports, patterns in rerun.needs_by_name(text) if reports.fullmatch(name)
                      for pattern in patterns)

    def test_the_aggregate_jobs_name_what_they_need(self):
        needed = self.needed("pipeline.yml", "required")
        self.assertTrue(any(re.fullmatch(pattern, "Gate static-1") for pattern in needed))
        self.assertTrue(any(re.fullmatch(pattern, "Build and scan native release image (amd64)") for pattern in needed))
        self.assertFalse(any(re.fullmatch(pattern, "Security scan 1/2") for pattern in needed))
        self.assertEqual(len(self.needed("deliver.yml", "Promote the scanned candidate")), 1)
        self.assertEqual(len(self.needed("deliver.yml", "Publish the GitHub release from Unreleased")), 2)
        self.assertEqual(rerun.needs_by_name("not a workflow"), [])


class Approval(unittest.TestCase):
    """The release approval stays with the maintainer."""

    def test_the_script_writes_only_a_rerun_an_issue_and_its_comment(self):
        code = (ROOT / "scripts/rerun-infrastructure-failures.py").read_text(encoding="utf-8")
        posts = re.findall(r'self\.api\(f"repos/\{self\.repository\}/([^"]+)", "-X", "POST"', code)
        self.assertEqual(sorted(posts), ["actions/runs/{run['id']}/rerun-failed-jobs", "issues", "issues",
                                         "issues/{found['number']}/comments"])
        self.assertEqual(len(re.findall(r'"-X"', code)), 4)
        self.assertEqual(rerun.NEVER_RERUN, (".github/workflows/deliver.yml",))
        # The one rerun call comes after the release workflow was turned away.
        body = code.split("    def run(self):", 1)[1]
        self.assertLess(body.index('run["path"] in NEVER_RERUN'), body.index("rerun-failed-jobs"))
        for word in ("pending_deployments", "deployment_protection_rule", "/approve", "environments"):
            self.assertNotIn(word, code)

    def test_the_workflow_holds_no_permission_over_deployments_and_is_bounded(self):
        self.assertRegex(WORKFLOW, r"(?m)^permissions: \{\}$")
        job = WORKFLOW.split("\njobs:\n", 1)[1]
        permissions = re.findall(r"(?m)^      ([a-z-]+): (read|write)\b", job.split("    steps:\n", 1)[0])
        self.assertEqual(sorted(permissions), [("actions", "write"), ("checks", "read"), ("contents", "read"), ("issues", "write")])
        self.assertNotIn("environment:", WORKFLOW)
        self.assertNotIn("secrets.", WORKFLOW)
        self.assertIn("    if: ${{ github.repository == 'm7gtw/gateway' }}", job)
        self.assertIn("    timeout-minutes: 5\n", job)
        self.assertIn("cancel-in-progress: false", WORKFLOW)
        # Scheduled and manual only: nothing a pull request or a push can start.
        on = WORKFLOW.split("\non:\n", 1)[1].split("\npermissions:", 1)[0]
        self.assertEqual(re.findall(r"(?m)^  ([a-z_]+):", on), ["schedule", "workflow_dispatch"])
        self.assertIn('python3 -I scripts/rerun-infrastructure-failures.py --repository "$REPOSITORY"', job)
        self.assertEqual((rerun.ATTEMPTS, rerun.BUSY_RUNS, rerun.WINDOW_HOURS), (3, 2, 24))


if __name__ == "__main__":
    unittest.main()
