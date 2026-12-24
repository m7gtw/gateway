#!/usr/bin/env python3
"""The resumable integration pipeline (scripts/integration-pipeline.py).

Stand-in steps on a scratch record directory: a failure stops the run and a
second run for the same commit resumes at the failed step without repeating
the ones that finished; another commit starts at the first step; --from and
--only repeat on purpose; a step never runs before the ones it depends on.
The real steps: the squash is one commit by the neutral identity on
origin/main with the branch's tree, the same every time (a scratch
repository); the checks wait for every required check and stop on the first
that fails; the site step waits only when the change touches the site's
inputs; a description without its verification section starts no step.
The checks it waits for are the prepared rule's (.github/ruleset.json),
applied by .github/apply-ruleset.sh against a stand-in GitHub CLI.
Offline; nothing is pushed.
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
                if name == "pull-request":
                    context["squashed"] = "s" * 40
                if name in self.failing:
                    raise pipeline.PipelineError(f"{name} broke")
            return step
        return {name: make(name) for name in pipeline.ORDER}

    def go(self, commit="c" * 40, **kw):
        self.ran = []
        self.context = {"commit": commit}
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            status = pipeline.run(self.context, self.steps(), self.records, **kw)
        return status, out.getvalue()

    def test_a_failure_resumes_at_the_failed_step_for_the_same_commit(self):
        self.failing = {"checks"}
        status, output = self.go()
        self.assertEqual(status, 1)
        self.assertEqual(self.ran, ["tests", "pull-request", "checks"])
        self.assertIn("FAILED at checks: checks broke", output)
        self.assertIn("it resumes at checks", output)
        state = json.loads((self.records / ("c" * 40 + ".json")).read_text())
        self.assertEqual({name: step["status"] for name, step in state["steps"].items()},
                         {"tests": "done", "pull-request": "done", "checks": "failed"})

        self.failing = set()
        status, output = self.go()
        self.assertEqual(status, 0, output)
        self.assertEqual(self.ran, ["checks", "merge", "site"])
        # What the squash made reaches the resumed steps through the record.
        self.assertEqual(self.context["squashed"], "s" * 40)
        self.assertIn("tests already done", output)
        self.assertIn("is integrated", output)
        status, _ = self.go()
        self.assertEqual((status, self.ran), (0, []))

    def test_another_commit_starts_at_the_first_step(self):
        self.go()
        status, _ = self.go(commit="d" * 40)
        self.assertEqual(status, 0)
        self.assertEqual(self.ran, list(pipeline.ORDER))

    def test_from_and_only_repeat_on_purpose(self):
        self.go()
        status, _ = self.go(start="checks")
        self.assertEqual((status, self.ran), (0, ["checks", "merge", "site"]))
        status, _ = self.go(only="tests")
        self.assertEqual((status, self.ran), (0, ["tests"]))

    def test_a_step_never_runs_before_the_ones_it_follows(self):
        (self.records / ("c" * 40 + ".json")).write_text(json.dumps(
            {"commit": "c" * 40, "steps": {"tests": {"status": "done", "time": "t", "seconds": 1},
                                           "checks": {"status": "done", "time": "t", "seconds": 1}}}))
        status, _ = self.go()
        self.assertEqual((status, self.ran), (0, ["pull-request", "merge", "site"]))
        with self.assertRaises(pipeline.PipelineError):
            pipeline.run({"commit": "e" * 40}, {"merge": lambda context: None}, self.records, only="tests")

    def test_a_damaged_or_foreign_record_is_no_record(self):
        (self.records / ("c" * 40 + ".json")).write_text("{broken")
        self.go()
        self.assertEqual(self.ran, list(pipeline.ORDER))
        (self.records / ("f" * 40 + ".json")).write_text(json.dumps(
            {"commit": "c" * 40, "steps": {name: {"status": "done", "time": "t", "seconds": 1} for name in pipeline.ORDER}}))
        self.go(commit="f" * 40)
        self.assertEqual(self.ran, list(pipeline.ORDER))

    def test_status_lists_every_step(self):
        self.failing = {"merge"}
        self.go()
        text = pipeline.status_text(pipeline.load("c" * 40, self.records))
        self.assertRegex(text, r"tests\s+done at ")
        self.assertRegex(text, r"merge\s+FAILED at .*: merge broke")
        self.assertRegex(text, r"site\s+pending")


class Tests(unittest.TestCase):
    """The tests step runs what the change touches, and nothing else."""

    def test_the_commands_follow_the_changed_files(self):
        changed = ["internal/gateway/server.go", "internal/gateway/server_test.go", "cmd/gateway/main.go",
                   "scripts/dast-scan.py", "scripts/dead-code.sh", "scripts/test_release_assets.py", "scripts/release_assets.py",
                   "web/tests/clientConnect.test.mjs", "README.md", "internal/store/testdata/x/x.go",
                   "scripts/no-such-file.py"]
        self.assertEqual(pipeline.test_commands(changed), [
            "npm --prefix web run build >/dev/null",
            "go test -count=1 ./cmd/gateway ./internal/gateway",
            "python3 scripts/dast-scan.py --self-test-contracts",
            "sh scripts/dead-code.sh --self-test",
            "python3 scripts/test_release_assets.py",
            "node --test web/tests/clientConnect.test.mjs"])
        self.assertEqual(pipeline.test_commands(["README.md", "docs/ci.md"]), [])

    def test_they_run_in_the_main_checkout_s_runner(self):
        home = Path(tempfile.mkdtemp(prefix="pipeline-home-"))
        self.addCleanup(shutil.rmtree, home, ignore_errors=True)
        with mock.patch.object(pipeline.Path, "home", lambda: home), \
                self.assertRaisesRegex(pipeline.PipelineError, "no main checkout recorded"):
            pipeline.launcher()
        (home / ".config/m7gtw-sandbox").mkdir(parents=True)
        (home / ".config/m7gtw-sandbox/harness").write_text("# main\n/checkouts/main\n")
        with mock.patch.object(pipeline.Path, "home", lambda: home):
            self.assertEqual(pipeline.launcher(), Path("/checkouts/main/scripts/sandbox.py"))
        calls = []
        with mock.patch.object(pipeline, "git", lambda *a, **kw: "scripts/dast-scan.py" if a[0] == "diff" else ""), \
                mock.patch.object(pipeline, "launcher", lambda: Path("/m/scripts/sandbox.py")), \
                mock.patch.object(pipeline, "call", calls.append), contextlib.redirect_stdout(io.StringIO()):
            pipeline.step_tests({})
        self.assertEqual(calls, [["python3", "-I", "-S", Path("/m/scripts/sandbox.py"), "run", "--", "sh", "-c",
                                  "set -e\npython3 scripts/dast-scan.py --self-test-contracts"]])


class Squash(unittest.TestCase):
    """A scratch repository with an origin/main and a branch of two commits."""

    def setUp(self):
        self.repo = Path(tempfile.mkdtemp(prefix="pipeline-squash-"))
        self.addCleanup(shutil.rmtree, self.repo, ignore_errors=True)
        env = {**os.environ, "GIT_AUTHOR_NAME": "Someone", "GIT_AUTHOR_EMAIL": "someone@example.com",
               "GIT_COMMITTER_NAME": "Someone", "GIT_COMMITTER_EMAIL": "someone@example.com",
               "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        self.env = env

        def run(*args):
            return subprocess.run(["git", *args], cwd=self.repo, env=env, check=True, capture_output=True,
                                  text=True).stdout.strip()
        self.sh = run
        run("init", "-q", "-b", "main")
        (self.repo / "a").write_text("1\n")
        run("add", "a")
        run("commit", "-q", "-m", "base")
        run("update-ref", "refs/remotes/origin/main", "HEAD")
        run("checkout", "-q", "-b", "change")
        for text in ("2\n", "3\n"):
            (self.repo / "a").write_text(text)
            run("commit", "-q", "-am", "step")
        patcher = mock.patch.object(pipeline, "ROOT", self.repo)
        patcher.start()
        self.addCleanup(patcher.stop)

    def squash(self):
        with mock.patch.dict(os.environ, {"GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}):
            return pipeline.squash({"commit": self.sh("rev-parse", "HEAD"), "title": "A change"})

    def test_one_commit_on_origin_main_by_the_neutral_identity_with_the_branch_s_tree(self):
        squashed = self.squash()
        self.assertEqual(self.sh("rev-parse", f"{squashed}^"), self.sh("rev-parse", "origin/main"))
        self.assertEqual(self.sh("rev-parse", f"{squashed}^{{tree}}"), self.sh("rev-parse", "HEAD^{tree}"))
        self.assertEqual(self.sh("show", "-s", "--format=%an <%ae>|%cn <%ce>|%s", squashed),
                         "m7gtw <noreply@m7gtw.com>|m7gtw <noreply@m7gtw.com>|A change")
        # The same tree on the same base is the same commit: a rerun pushes nothing new.
        self.assertEqual(self.squash(), squashed)

    def test_a_branch_behind_origin_main_or_empty_is_refused(self):
        self.sh("checkout", "-q", "main")
        (self.repo / "b").write_text("x\n")
        self.sh("add", "b")
        self.sh("commit", "-q", "-m", "elsewhere")
        self.sh("update-ref", "refs/remotes/origin/main", "HEAD")
        self.sh("checkout", "-q", "change")
        with self.assertRaisesRegex(pipeline.PipelineError, "rebase"):
            self.squash()
        self.sh("reset", "-q", "--hard", "origin/main")
        with self.assertRaisesRegex(pipeline.PipelineError, "changes nothing"):
            self.squash()


class Checks(unittest.TestCase):
    REQUIRED = pipeline.required_checks()

    def wait(self, answers):
        answers = iter(answers)
        slept = []
        with mock.patch.object(pipeline, "check_states", lambda context: next(answers)), \
                contextlib.redirect_stdout(io.StringIO()):
            pipeline.step_checks({"branch": "b"}, sleep=slept.append, clock=lambda: 0)
        return slept

    def test_the_required_checks_are_the_ruleset_s(self):
        # pipeline.yml's aggregate job is the one required check.
        self.assertEqual(self.REQUIRED, ["required"])

    def test_it_waits_until_every_required_check_passed(self):
        passed = {name: "pass" for name in self.REQUIRED}
        partial = {**passed, self.REQUIRED[0]: "pending"}
        # No report yet, then one still pending, then all four (a check
        # that is not required may stay pending).
        slept = self.wait([{}, partial, {**passed, "CodeQL": "pending"}])
        self.assertEqual(len(slept), 2)

    def test_a_failed_required_check_stops_with_main_untouched(self):
        failing = {name: "pass" for name in self.REQUIRED}
        failing[self.REQUIRED[-1]] = "fail"
        with self.assertRaisesRegex(pipeline.PipelineError, "main was not moved"):
            self.wait([failing])

    def test_it_gives_up_after_its_limit(self):
        ticks = iter([0, pipeline.CHECKS_MINUTES * 60 + 1])
        with mock.patch.object(pipeline, "check_states", lambda context: {}), \
                contextlib.redirect_stdout(io.StringIO()), \
                self.assertRaisesRegex(pipeline.PipelineError, "not passed after"):
            pipeline.step_checks({"branch": "b"}, sleep=lambda s: None, clock=lambda: next(ticks))


class StaleStamp(unittest.TestCase):
    """The merge publishes the version the pull request's run stamped: one
    published since that run would make the delivery fail after main moved."""

    def guard(self, published, stamped):
        tree = "t" * 40
        answers = {"deliver.yml": 0, "pipeline.yml": [{"databaseId": 7}],
                   # Listed newest last: the ids grow with the upload order.
                   "artifacts": [{"name": f"candidate-{tree}-{v}-checksums", "id": i + 1}
                                 for i, v in enumerate([stamped] if isinstance(stamped, str) else stamped)]
                   + [{"name": "other", "id": 99}]}

        def gh_json(*args):
            for key, value in answers.items():
                if key in " ".join(args):
                    return value
            raise AssertionError(args)

        def git(*args, **kw):
            if args[0] == "ls-remote":
                return f"a\trefs/tags/v{published}\nb\trefs/tags/v0.0.1"
            return tree

        with mock.patch.object(pipeline, "gh_json", gh_json), mock.patch.object(pipeline, "git", git):
            pipeline.candidate_still_next("s" * 40, sleep=lambda s: None, clock=lambda: 0)

    def test_a_stamp_already_published_refuses_before_main_moves(self):
        with self.assertRaisesRegex(pipeline.PipelineError, "already published"):
            self.guard("0.1.10", "0.1.10")

    def test_the_next_version_passes(self):
        self.guard("0.1.9", "0.1.10")

    def test_a_rerun_with_a_newer_stamp_passes_beside_the_earlier_attempt(self):
        self.guard("0.1.10", ["0.1.10", "0.1.11"])

    def test_the_newest_attempt_decides_not_the_highest_version(self):
        # A minor label removed between attempts: 0.2.0 first, then 0.1.11,
        # which another merge has published since.
        with self.assertRaisesRegex(pipeline.PipelineError, "already published"):
            self.guard("0.1.11", ["0.2.0", "0.1.11"])
        with self.assertRaisesRegex(pipeline.PipelineError, "already published"):
            self.guard("0.1.10", ["0.1.9", "0.1.10"])


class Site(unittest.TestCase):
    def test_the_site_paths_are_the_deploy_workflow_s(self):
        globs = pipeline.site_paths()
        self.assertIn("site/**", globs)
        self.assertIn("CHANGELOG.md", globs)
        self.assertTrue(pipeline.touches_site(["site/landing/src/x.ts"], globs))
        self.assertTrue(pipeline.touches_site(["CHANGELOG.md"], globs))
        self.assertFalse(pipeline.touches_site(["internal/gateway/x.go", "sitemap.md", "CHANGELOG.md.bak"], globs))

    def test_a_change_outside_the_site_waits_for_no_deploy(self):
        with mock.patch.object(pipeline, "git", lambda *args, **kw: "internal/x.go"), \
                mock.patch.object(pipeline, "gh", side_effect=AssertionError("no run is looked up")), \
                contextlib.redirect_stdout(io.StringIO()) as out:
            pipeline.step_site({"merged": "m" * 40})
        self.assertIn("no deploy", out.getvalue())


VERIFIED = """What the change does.

## Verification

- Ran: scripts/test_integration_pipeline.py in the runner, every test passed
- Real or stand-in: stand-in steps and a scratch repository; nothing was pushed
- Not verified: nothing
"""


class Description(unittest.TestCase):
    """The pull request is opened with the description it was given."""

    def open(self, state):
        calls = []
        with mock.patch.object(pipeline, "git", lambda *a, **kw: ""), \
                mock.patch.object(pipeline, "squash", lambda context: "s" * 40), \
                mock.patch.object(pipeline, "gh", lambda *a: (0 if state else 1, state, "")), \
                mock.patch.object(pipeline, "call", calls.append):
            pipeline.step_pull_request({"branch": "change", "title": "A change", "body": VERIFIED})
        return calls[-1]

    def test_a_new_pull_request_carries_it(self):
        command = self.open("")
        self.assertEqual(command[:3], ["gh", "pr", "create"])
        self.assertEqual(command[command.index("--body") + 1], VERIFIED)

    def test_an_open_pull_request_takes_the_new_one_with_the_title(self):
        command = self.open("OPEN\n")
        self.assertEqual(command[:3], ["gh", "pr", "edit"])
        self.assertEqual(command[command.index("--title") + 1], "A change")
        self.assertEqual(command[command.index("--body") + 1], VERIFIED)


class Main(unittest.TestCase):
    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="pipeline-body-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)

    def body(self, text):
        path = self.scratch / "body.md"
        path.write_text(text, encoding="utf-8")
        return str(path)

    def main(self, branch, args, changed=("docs/ci.md",)):
        errors, ran = io.StringIO(), []
        rules = pipeline.description_rules()
        rules.changed_paths = lambda root, base, head: list(changed) if (base, head) == ("origin/main", "HEAD") else []
        with mock.patch.object(pipeline, "git", lambda *a, **kw: "" if a[0] == "status" else "c" * 40), \
                mock.patch.object(pipeline, "description_rules", lambda: rules), \
                mock.patch.object(pipeline.subprocess, "run", lambda *a, **kw: mock.Mock(stdout=branch, returncode=0)), \
                mock.patch.object(pipeline, "run", lambda context, *a: ran.append(context) or 0), \
                contextlib.redirect_stderr(errors):
            status = pipeline.main(args)
        return status, errors.getvalue(), ran

    def test_it_refuses_main_and_a_missing_title(self):
        for branch, args, expected in (("main\n", ["--title", "x"], "never on main"),
                                       ("change\n", [], "--title is required")):
            status, errors, ran = self.main(branch, args)
            self.assertEqual((status, ran), (2, []))
            self.assertIn(expected, errors)

    def test_it_refuses_a_description_without_its_verification_section(self):
        status, errors, ran = self.main("change\n", ["--title", "x"])
        self.assertEqual((status, ran), (2, []))
        self.assertIn("--body-file is required", errors)
        self.assertIn("- Not verified: <nothing, or what and because of what>", errors)
        for text, expected in (("It works.\n", "no `## Verification` section"),
                               (VERIFIED.replace("- Not verified: nothing\n", ""), "no `- Not verified:` item"),
                               (VERIFIED.replace("nothing\n", "the deploy\n"), "says what was not verified and why")):
            status, errors, ran = self.main("change\n", ["--title", "x", "--body-file", self.body(text)])
            self.assertEqual((status, ran), (2, []), text)
            self.assertIn(expected, errors)
            self.assertIn("## Verification", errors)
        status, errors, ran = self.main("change\n", ["--title", "x", "--body-file", str(self.scratch / "absent.md")])
        self.assertEqual((status, ran), (2, []))
        self.assertIn("cannot be read", errors)

    def test_a_change_to_a_sensitive_path_needs_its_review_record(self):
        sensitive = ("docs/ci.md", ".github/workflows/pipeline.yml", "internal/store/quota_ledger.go")
        args = ["--title", "x", "--body-file", self.body(VERIFIED)]
        status, errors, ran = self.main("change\n", args, changed=sensitive)
        self.assertEqual((status, ran), (2, []))
        self.assertIn("touches sensitive paths (money, workflows; scripts/sensitive-paths.txt)", errors)
        self.assertIn("no `## Review record` section", errors)
        self.assertIn("- Read: <what they read, naming each area: money, workflows>", errors)
        reviewed = VERIFIED + ("\n## Review record\n\n- Reviewer: a second agent that did not write the change\n"
                               "- Read: the diff of the workflows paths\n- Result: no confirmed correctness problem\n")
        status, errors, ran = self.main("change\n", ["--title", "x", "--body-file", self.body(reviewed)], changed=sensitive)
        self.assertEqual((status, ran), (2, []))
        self.assertIn("`Read` does not name the area money", errors)
        status, errors, ran = self.main("change\n", ["--title", "x", "--body-file",
                                                      self.body(reviewed.replace("workflows paths", "workflows and money paths"))],
                                        changed=sensitive)
        self.assertEqual((status, errors, len(ran)), (0, "", 1))
        # The same description without the record passes when nothing sensitive changed.
        self.assertEqual(self.main("change\n", args)[0], 0)

    def test_a_verified_description_starts_the_steps(self):
        status, errors, ran = self.main("change\n", ["--title", " A change ", "--body-file", self.body(VERIFIED)])
        self.assertEqual((status, errors), (0, ""))
        self.assertEqual([(c["title"], c["body"]) for c in ran], [("A change", VERIFIED)])


GH_STUB = """#!/usr/bin/env python3
import json, os, sys
state = json.load(open(os.environ["GH_STUB_STATE"]))
args = sys.argv[1:]
state["calls"].append(args)
method = args[args.index("--method") + 1] if "--method" in args else "GET"
path = next(a for a in args if a.startswith("repos/"))
if method == "GET" and path.endswith("/rulesets"):
    # The script's filter keeps the branch rulesets.
    assert 'select(.target == "branch")' in " ".join(args)
    for ruleset in state["rulesets"]:
        if ruleset.get("target") == "branch":
            print(ruleset["id"])
elif method == "GET":
    print(json.dumps(next(r for r in state["rulesets"] if str(r["id"]) == path.rsplit("/", 1)[1])))
else:
    body = json.load(open(args[args.index("--input") + 1]))
    if method == "POST":
        body["id"] = 7
        state["rulesets"].append(body)
    else:
        body["id"] = int(path.rsplit("/", 1)[1])
        state["rulesets"] = [body if r["id"] == body["id"] else r for r in state["rulesets"]]
    print("sent")
json.dump(state, open(os.environ["GH_STUB_STATE"], "w"))
"""


class PublicRule(unittest.TestCase):
    """The prepared rule of the public repository (.github/ruleset.json,
    .github/apply-ruleset.sh): main advances only on the pipeline's one
    required check, for everyone. Prepared, never applied by a test or a
    gate."""
    RULES = ROOT / ".github/ruleset.json"

    def test_it_requires_the_pipeline_s_one_check_with_no_bypass(self):
        rules = json.loads(self.RULES.read_text())
        self.assertEqual(rules["enforcement"], "active")
        self.assertEqual(rules["bypass_actors"], [], "no one bypasses the rule, administrators included")
        self.assertEqual(rules["conditions"]["ref_name"]["include"], ["~DEFAULT_BRANCH"])
        required = next(r for r in rules["rules"] if r["type"] == "required_status_checks")["parameters"]["required_status_checks"]
        # The one required check is the name of pipeline.yml's aggregate job,
        # which runs whatever the others concluded and needs every one of
        # them: a job left out of its needs would not hold main back.
        workflow = (ROOT / ".github/workflows/pipeline.yml").read_text(encoding="utf-8").split("\njobs:\n", 1)[1]
        names = dict(re.findall(r"(?m)^  ([a-z0-9-]+):\n    name: ([^\n]+)", workflow))
        self.assertEqual([c["context"] for c in required], [names["required"]])
        block = workflow.split("\n  required:\n", 1)[1].split("\n    steps:\n", 1)[0]
        self.assertRegex(block, r"\n    if: always\(\)\n")
        needs = re.search(r"\n    needs: \[([^\]]*)\]", block).group(1).replace(" ", "").split(",")
        self.assertEqual(sorted(needs), sorted(set(re.findall(r"(?m)^  ([a-z0-9-]+):\n", workflow)) - {"required"}))
        # Only GitHub Actions can report it.
        self.assertEqual({c["integration_id"] for c in required}, {15368})
        self.assertIn({"type": "non_fast_forward"}, rules["rules"])

    def gh(self, rulesets, *args):
        scratch = Path(tempfile.mkdtemp(prefix="ruleset-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        (scratch / "gh").write_text(GH_STUB)
        (scratch / "gh").chmod(0o755)
        state = scratch / "state.json"
        state.write_text(json.dumps({"calls": [], "rulesets": rulesets}))
        result = subprocess.run(["sh", str(ROOT / ".github/apply-ruleset.sh"), *args], capture_output=True, text=True,
                                env=dict(os.environ, PATH=f"{scratch}:{os.environ['PATH']}", GH_STUB_STATE=str(state)))
        return result, json.loads(state.read_text())

    def test_without_apply_nothing_is_sent(self):
        result, state = self.gh([])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("would be created", result.stdout)
        self.assertIn("nothing was sent", result.stdout)
        self.assertEqual([c for c in state["calls"] if "--method" in c], [])

    def test_apply_creates_once_and_a_second_run_changes_nothing(self):
        result, state = self.gh([], "--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([c[c.index("--method") + 1] for c in state["calls"] if "--method" in c], ["POST"])
        result, again = self.gh(state["rulesets"], "--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("nothing to change", result.stdout)
        self.assertEqual([c for c in again["calls"] if "--method" in c], [])

    def test_a_drifted_rule_is_updated_in_place(self):
        drifted = json.loads(self.RULES.read_text())
        drifted["id"] = 3
        drifted["bypass_actors"] = [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}]
        result, state = self.gh([drifted], "--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([(c[c.index("--method") + 1], c[3]) for c in state["calls"] if "--method" in c],
                         [("PUT", "repos/m7gtw/gateway/rulesets/3")])
        self.assertEqual(state["rulesets"][0]["bypass_actors"], [])

    def test_a_renamed_rule_is_renamed_in_place_never_created_twice(self):
        """The ruleset is found by its branch, not its name: a name changed in
        the file updates the live one. A tag ruleset is never touched."""
        live = json.loads(self.RULES.read_text()) | {"id": 3, "name": "main: the four CI checks, no bypass"}
        tags = {"id": 4, "name": "release tags", "target": "tag",
                "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}}, "rules": [], "bypass_actors": []}
        result, state = self.gh([live, tags])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("(id 3) differs", result.stdout)
        result, state = self.gh([live, tags], "--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([(c[c.index("--method") + 1], c[3]) for c in state["calls"] if "--method" in c],
                         [("PUT", "repos/m7gtw/gateway/rulesets/3")])
        self.assertEqual([r["name"] for r in state["rulesets"]], [json.loads(self.RULES.read_text())["name"], "release tags"])
        result, _ = self.gh(state["rulesets"], "--apply")
        self.assertIn("nothing to change", result.stdout)
        # Two rulesets on the default branch: nothing is sent.
        result, state = self.gh([live, live | {"id": 5}], "--apply")
        self.assertEqual(result.returncode, 1)
        self.assertIn("two branch rulesets", result.stderr)
        self.assertEqual([c for c in state["calls"] if "--method" in c], [])

    def test_the_name_states_no_count(self):
        # The name once said "four CI checks" while seven were required.
        self.assertNotRegex(json.loads(self.RULES.read_text())["name"], r"\b(one|two|three|four|five|six|seven|eight|nine|ten|\d+)\b")


if __name__ == "__main__":
    unittest.main()
