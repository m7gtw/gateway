#!/usr/bin/env python3
"""Contracts of scripts/check-dependency-health.py, offline.

A scratch tree with two manifests and a planted snapshot: a healthy tree
passes; each rule (no result, archived, dangerous workflow, score under the
floor) fails naming the dependency and passes only with its own reasoned
line in the allow list; a quiet repository is reported and passes; a new
direct dependency without data, a leftover, a stale or malformed allow line,
a malformed or missing snapshot and a stale snapshot at release each fail.
The refresh is run against planted registry answers, never the network.
"""
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_dependency_health", ROOT / "scripts/check-dependency-health.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

GO_MOD = """module app

go 1.24

require (
\tgithub.com/acme/db/v5 v5.1.0
\tgolang.org/x/sync v0.20.0
\tgithub.com/acme/transitive v1.0.0 // indirect
)

require example.test/vanity v0.2.0
"""


def result(score=7.5, maintained=10, dangerous=10, archived=False):
    return {"date": "2026-01-05", "score": score, "archived": archived,
            "checks": {"Maintained": maintained, "Dangerous-Workflow": dangerous, "Code-Review": 8,
                       "Branch-Protection": -1, "Signed-Releases": -1}}


class DependencyHealth(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name).resolve()
        self.write("go.mod", GO_MOD)
        self.write("web/package.json", json.dumps({"dependencies": {"react": "19.2.0"}, "devDependencies": {"vite": "7.0.0"}}))
        self.write("web/node_modules/vite/package.json", json.dumps({"dependencies": {"never-read": "1.0.0"}}))
        self.repositories = {"github.com/acme/db": result(), "github.com/golang/sync": result(3.6, maintained=1),
                             "github.com/acme/vanity": result(), "github.com/facebook/react": result(),
                             "github.com/vitejs/vite": result()}
        self.dependencies = {"go:github.com/acme/db/v5": "github.com/acme/db", "go:golang.org/x/sync": "github.com/golang/sync",
                             "go:example.test/vanity": "github.com/acme/vanity", "npm:react": "github.com/facebook/react",
                             "npm:vite": "github.com/vitejs/vite"}
        self.allow = []
        self.generated = "2026-01-10T00:00:00+00:00"

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def run_check(self, *args):
        self.write(check.SNAPSHOT, json.dumps({"schema": 1, "comment": "planted", "generated": self.generated,
                                               "source": check.SCORECARD, "dependencies": self.dependencies,
                                               "repositories": self.repositories}))
        self.write(check.ALLOW, "# planted\n" + "\n".join(self.allow) + "\n")
        return self.run_main(*args)

    def run_main(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = check.main(["--root", str(self.root), *args])
        return status, out.getvalue() + err.getvalue()

    def assert_fails(self, message, *args):
        status, text = self.run_check(*args)
        self.assertEqual(status, 1, text)
        self.assertIn(message, text)
        return text

    def test_the_repository_passes(self):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            self.assertEqual(check.main([]), 0, err.getvalue())

    def test_healthy_tree_passes_and_counts_only_direct_dependencies(self):
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.assertIn("5 direct dependencies in 5 repositories, lowest score 3.6, 0 accepted finding(s), 0 inactive", text)
        self.assertEqual(sorted(check.direct_dependencies(self.root)), sorted(self.dependencies))

    def test_folders_git_ignores_are_not_this_repositorys_dependencies(self):
        subprocess.run(["git", "init", "-q", str(self.root)], check=True, capture_output=True)
        self.write(".gitignore", "/research/\n")
        self.write("research/copy/package.json", json.dumps({"dependencies": {"left-padz": "1.0.0"}}))
        self.assertEqual(sorted(check.direct_dependencies(self.root)), sorted(self.dependencies))
        self.write("docs/public/package.json", json.dumps({"dependencies": {"left-padz": "1.0.0"}}))
        self.assertIn("npm:left-padz", check.direct_dependencies(self.root))

    def test_each_rule_fails_until_that_dependency_and_rule_are_accepted_with_a_reason(self):
        reason = "reviewed: build-time only and pinned by checksum"
        for rule, entry, message in (
                ("unscored", None, "go:github.com/acme/db/v5: no Scorecard result for github.com/acme/db"),
                ("archived", result(archived=True, maintained=0), "go:github.com/acme/db/v5: github.com/acme/db is archived"),
                ("dangerous-workflow", result(dangerous=0), "go:github.com/acme/db/v5: github.com/acme/db scores 0 on Dangerous-Workflow"),
                ("low-score", result(2.9), "go:github.com/acme/db/v5: github.com/acme/db scores 2.9 (minimum 3.0)")):
            self.repositories["github.com/acme/db"] = entry
            self.allow = []
            self.assert_fails(message)
            # Another rule or another dependency accepted does not cover it.
            other = next(r for r in check.RULES if r != rule)
            self.allow = [f"go:github.com/acme/db/v5 {other} {reason}", f"npm:react {rule} {reason}"]
            text = self.assert_fails(message)
            self.assertIn("is accepted but no longer applies", text)
            self.allow = [f"go:github.com/acme/db/v5 {rule} {reason}"]
            status, text = self.run_check()
            self.assertEqual(status, 0, rule + text)
            self.assertIn("1 accepted finding(s)", text)

    def test_floor_is_exclusive_and_a_missing_repository_is_unscored(self):
        self.repositories["github.com/acme/db"] = result(3.0)
        self.assertEqual(self.run_check()[0], 0)
        del self.repositories["github.com/acme/vanity"]
        self.dependencies["go:example.test/vanity"] = None
        self.assert_fails("go:example.test/vanity: no Scorecard result for its source (no repository Scorecard reads)")

    def test_quiet_repository_is_reported_and_passes(self):
        self.repositories["github.com/acme/db"] = result(maintained=0)
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.assertIn("inactive for 90 days (reported, not a failure): go:github.com/acme/db/v5", text)

    def test_new_dependency_without_data_and_leftover_fail(self):
        self.write("clients/typescript/package.json", json.dumps({"devDependencies": {"typescript": "5.9.3"}}))
        self.assert_fails("npm:typescript: a direct dependency with no health data; run scripts/check-dependency-health.py --refresh")
        (self.root / "clients/typescript/package.json").unlink()
        self.write("web/package.json", json.dumps({"dependencies": {"react": "19.2.0"}}))
        self.assert_fails("npm:vite: in scripts/dependency-health.lock.json but no longer a direct dependency")

    def test_stale_and_malformed_allow_lines_fail(self):
        self.allow = ["npm:react unscored reviewed: build-time only and pinned"]
        self.assert_fails("npm:react unscored is accepted but no longer applies; remove the line")
        for line in ("npm:react unscored too short", "npm:react unknown-rule a reason that is long enough here",
                     "react unscored a reason that is long enough here", "npm:react unscored"):
            self.allow = [line]
            self.assert_fails("dependency-health-allow.txt:2: expected")
        self.allow = ["npm:react unscored a reason that is long enough here"] * 2
        self.assert_fails("is listed twice")
        self.allow = []
        self.run_check()
        (self.root / check.ALLOW).unlink()
        status, text = self.run_main()
        self.assertEqual(status, 1)
        self.assertIn("dependency-health-allow.txt: unreadable", text)

    def test_malformed_or_missing_snapshot_and_manifests_fail(self):
        self.repositories["github.com/acme/db"] = {"date": "2026-01-05", "score": "high", "archived": False, "checks": {}}
        self.assert_fails("github.com/acme/db is not a Scorecard result")
        self.repositories["github.com/acme/db"] = result() | {"checks": {"Maintained": 11}}
        self.assert_fails("github.com/acme/db is not a Scorecard result")
        self.repositories["github.com/acme/db"] = result()
        self.repositories["github.com/acme/unused"] = result()
        self.assert_fails("github.com/acme/unused belongs to no dependency")
        del self.repositories["github.com/acme/unused"]
        del self.repositories["github.com/vitejs/vite"]
        self.assert_fails("npm:vite names github.com/vitejs/vite, which has no entry")
        self.repositories["github.com/vitejs/vite"] = result()
        self.generated = "last week"
        self.assert_fails("generated is not an ISO 8601 time")
        self.generated = "2026-01-10T00:00:00+00:00"
        self.assertEqual(self.run_check()[0], 0)
        (self.root / check.SNAPSHOT).write_text("{}")
        self.assertIn("not a schema 1 snapshot", self.run_main()[1])
        (self.root / check.SNAPSHOT).unlink()
        status, text = self.run_main()
        self.assertEqual(status, 1)
        self.assertIn("run scripts/check-dependency-health.py --refresh", text)
        (self.root / "web/package.json").unlink()
        self.assert_fails("web/package.json: missing; nothing to check is never a pass")

    def test_release_refuses_a_snapshot_older_than_the_commit_by_more_than_the_limit(self):
        def commit(when):
            env = {"PATH": os.environ["PATH"], "HOME": str(self.root), "GIT_CONFIG_GLOBAL": os.devnull,
                   "GIT_CONFIG_SYSTEM": os.devnull, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.test",
                   "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.test",
                   "GIT_AUTHOR_DATE": when, "GIT_COMMITTER_DATE": when}
            for args in (["init", "-q"], ["commit", "-q", "--allow-empty", "-m", "c"]):
                subprocess.run(["git", "-C", str(self.root), *args], check=True, env=env, capture_output=True)
        commit("2026-02-08T12:00:00+00:00")
        self.assertEqual(self.run_check("--release")[0], 0)
        commit("2026-02-09T12:00:00+00:00")
        self.assert_fails("30 days older than this commit (limit 30); run scripts/check-dependency-health.py --refresh", "--release")
        self.assertEqual(self.run_check()[0], 0)

    def test_report_lists_every_dependency_and_each_accepted_reason(self):
        self.repositories["github.com/acme/db"] = result(archived=True, maintained=0)
        self.allow = ["go:github.com/acme/db/v5 archived reviewed: the successor is planned for the next release"]
        status, text = self.run_check("--report")
        self.assertEqual(status, 0, text)
        self.assertIn("| go:github.com/acme/db/v5 | github.com/acme/db | 7.5 | archived | 8 | n/a | n/a |", text)
        self.assertIn("- go:github.com/acme/db/v5: github.com/acme/db is archived: reviewed: the successor is planned", text)

    def test_repository_resolution(self):
        for url, want in (("git+https://github.com/facebook/react.git", "github.com/facebook/react"),
                          ("git@github.com:vitejs/vite.git", "github.com/vitejs/vite"),
                          ("https://github.com/withastro/astro/tree/main/packages/astro", "github.com/withastro/astro"),
                          ("https://gitlab.com/a/b", None), (None, None), ({"url": "x"}, None)):
            self.assertEqual(check.normalize_repository(url), want, url)
        original = check.fetch_json
        check.fetch_json = lambda url: self.fail("asked the network for " + url)
        try:
            self.assertEqual(check.go_repository("golang.org/x/sync", "v0.20.0"), "github.com/golang/sync")
            self.assertEqual(check.go_repository("github.com/jackc/pgx/v5", "v5.1.0"), "github.com/jackc/pgx")
            self.assertEqual(check.go_repository("gopkg.in/yaml.v3", "v3.0.1"), "github.com/go-yaml/yaml")
            self.assertEqual(check.go_repository("gopkg.in/natefinch/lumberjack.v2", "v2.2.1"), "github.com/natefinch/lumberjack")
        finally:
            check.fetch_json = original
        self.assertEqual(check.escape_module("github.com/ClickHouse/x"), "github.com/!click!house/x")

    def test_refresh_builds_a_snapshot_the_check_then_judges(self):
        answers = {
            f"{check.GO_PROXY}/example.test/vanity/@v/v0.2.0.info": {"Origin": {"URL": "https://github.com/acme/vanity"}},
            f"{check.NPM_REGISTRY}/react/19.2.0": {"repository": {"type": "git", "url": "git+https://github.com/facebook/react.git"}},
            f"{check.NPM_REGISTRY}/vite/7.0.0": {"repository": "github:nothing-scorecard-reads"},
            f"{check.SCORECARD}/projects/github.com/acme/db": {"date": "2026-01-05T00:00:00Z", "score": 7.1, "checks": [
                {"name": "Maintained", "score": 0, "reason": "project is archived"},
                {"name": "Dangerous-Workflow", "score": 10, "reason": "none"}, {"name": "Fuzzing", "score": 0, "reason": "x"}]},
            f"{check.SCORECARD}/projects/github.com/golang/sync": {"date": "2026-01-05", "score": 3.6, "checks": [
                {"name": "Maintained", "score": 0, "reason": "0 commit(s) found in the last 90 days"}]},
            f"{check.SCORECARD}/projects/github.com/acme/vanity": None,
            f"{check.SCORECARD}/projects/github.com/facebook/react": {"date": "2026-01-05", "score": 7.3, "checks": []},
        }
        original = check.fetch_json
        check.fetch_json = lambda url: answers[url]
        self.write(check.ALLOW, "")
        try:
            status, text = self.run_main("--refresh")
        finally:
            check.fetch_json = original
        self.assertEqual(status, 1, text)
        for message in ("go:github.com/acme/db/v5: github.com/acme/db is archived",
                        "go:example.test/vanity: no Scorecard result for github.com/acme/vanity",
                        "npm:vite: no Scorecard result for its source", "3 dependency-health problem(s)"):
            self.assertIn(message, text)
        snapshot = json.loads((self.root / check.SNAPSHOT).read_text())
        self.assertEqual(snapshot["repositories"]["github.com/acme/db"],
                         {"date": "2026-01-05", "score": 7.1, "archived": True, "checks": {"Maintained": 0, "Dangerous-Workflow": 10}})
        self.assertFalse(snapshot["repositories"]["github.com/golang/sync"]["archived"])
        self.assertIsNone(snapshot["dependencies"]["npm:vite"])


if __name__ == "__main__":
    unittest.main()
