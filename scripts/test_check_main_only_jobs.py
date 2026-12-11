#!/usr/bin/env python3
"""scripts/check-main-only-jobs.py: a job only a push to main runs needs a
pull-request job with the same inputs, or its reason.

The real workflows pass with exactly their three entries, and the state the
check exists for (the site built only by the deploy) fails. Planted
workflows in a scratch tree prove each condition shape, the list's rules
and what is out of scope. Offline; standard library only.
"""
import contextlib
import importlib.util
import io
from pathlib import Path
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_main_only_jobs", ROOT / "scripts/check-main-only-jobs.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

BOTH = "on:\n  push:\n    branches: [main]\n  pull_request:\n"
PUSH = "on:\n  push:\n    branches: [main]\n"


def job(name="build", condition="", steps="      - name: Build\n        run: make build\n", env=""):
    return (f"  {name}:\n    name: {name}\n" + (f"    if: {condition}\n" if condition else "")
            + (f"    env:\n      {env}\n" if env else "") + "    runs-on: ubuntu-24.04\n    steps:\n" + steps)


def workflow(on, *jobs):
    return f"name: planted\n{on}\npermissions: {{}}\n\njobs:\n" + "\n".join(jobs)


class Tree(unittest.TestCase):
    def tree(self, workflows, listed=""):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        (root / ".github/workflows").mkdir(parents=True)
        (root / "scripts").mkdir()
        for name, text in workflows.items():
            (root / ".github/workflows" / name).write_text(text, encoding="utf-8")
        (root / "scripts/main-only-jobs.txt").write_text(listed, encoding="utf-8")
        return root

    def found(self, workflows, listed=""):
        return check.problems(self.tree(workflows, listed))[0]

    def only_main(self, text):
        return [key for key, _why in check.main_only(check.read(self.tree({"w.yml": text})))]


class RealTree(unittest.TestCase):
    def test_the_workflows_pass_with_exactly_their_entries(self):
        found, count = check.problems(ROOT)
        self.assertEqual(found, [])
        self.assertEqual(count, 3)
        self.assertEqual(sorted(key for key, _why in check.main_only(check.read(ROOT))),
                         ["deploy-site.yml:build", "deploy-site.yml:deploy", "scorecard.yml:analysis"])

    def test_the_hygiene_job_runs_it_with_its_test(self):
        ci = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        hygiene = ci.split("\n  hygiene:\n", 1)[1].split("\n  site:\n", 1)[0]
        self.assertIn("python3 scripts/test_check_main_only_jobs.py\n", hygiene)
        self.assertIn("python3 scripts/check-main-only-jobs.py\n", hygiene)


class TheSiteCase(Tree):
    """The first case: the deploy built the site and no pull request did."""

    def real(self):
        return {name: (ROOT / ".github/workflows" / name).read_text(encoding="utf-8")
                for name in ("ci.yml", "deploy-site.yml")}

    LIST = ("deploy-site.yml:build | pull-request | ci.yml:site | sh scripts/build-site.sh\n"
            "deploy-site.yml:deploy | no-content | uploads what the pull request built, nothing else\n")

    def test_with_the_pull_request_s_site_job_it_passes(self):
        self.assertEqual(self.found(self.real(), self.LIST), [])

    def test_without_it_the_deploy_s_build_is_refused(self):
        workflows = self.real()
        before, rest = workflows["ci.yml"].split("\n  site:\n", 1)
        workflows["ci.yml"] = before + "\n  security-scan:\n" + rest.split("\n  security-scan:\n", 1)[1]
        self.assertEqual(self.found(workflows, self.LIST),
                         ["deploy-site.yml:build: its pull-request job ci.yml:site does not exist"])
        # And with no entry at all, as before the site job existed.
        found = self.found(workflows, self.LIST.splitlines()[1] + "\n")
        self.assertEqual(len(found), 1)
        self.assertIn("deploy-site.yml:build: runs on a push to main and on no pull request "
                      "(the workflow does not start on pull_request)", found[0])

    def test_the_pull_request_job_runs_the_same_command_on_the_same_paths(self):
        workflows = self.real()
        workflows["ci.yml"] = workflows["ci.yml"].replace("run: sh scripts/build-site.sh", "run: sh scripts/other.sh")
        self.assertIn("deploy-site.yml:build: `sh scripts/build-site.sh` is not run by both it and ci.yml:site",
                      self.found(workflows, self.LIST))
        workflows = self.real()
        workflows["ci.yml"] = workflows["ci.yml"].replace("scripts/site-paths.py", "scripts/own-list.py")
        found = self.found(workflows, self.LIST)
        self.assertEqual(len(found), 1)
        self.assertIn("must read the same paths with scripts/site-paths.py", found[0])

    def test_a_pull_request_job_that_does_not_always_run_is_no_counterpart(self):
        for change in (lambda ci: ci.replace("  site:\n    name: Site build (when the change touches it)\n",
                                             "  site:\n    name: Site build (when the change touches it)\n"
                                             "    if: github.event_name != 'pull_request'\n"),
                       lambda ci: ci.replace("  pull_request:\n", "  pull_request:\n    paths:\n      - \"site/**\"\n", 1)):
            workflows = self.real()
            workflows["ci.yml"] = change(workflows["ci.yml"])
            self.assertIn("deploy-site.yml:build: ci.yml:site does not run on every pull request",
                          self.found(workflows, self.LIST))


class Scope(Tree):
    def test_a_job_both_events_run_needs_nothing(self):
        self.assertEqual(self.only_main(workflow(BOTH, job())), [])
        self.assertEqual(self.only_main(workflow("on: [push, pull_request]", job())), [])

    def test_a_workflow_only_a_push_to_main_starts(self):
        self.assertEqual(self.only_main(workflow(PUSH, job(), job("report"))), ["w.yml:build", "w.yml:report"])
        self.assertEqual(self.only_main(workflow("on: push", job())), ["w.yml:build"])
        self.assertEqual(self.only_main(workflow("on:\n  push:\n", job())), ["w.yml:build"])
        self.assertEqual(self.only_main(workflow('on:\n  push:\n    branches:\n      - "ma*"\n', job())), ["w.yml:build"])

    def test_tags_other_branches_schedules_and_manual_runs_are_out_of_scope(self):
        for on in ('on:\n  push:\n    tags: ["v*"]\n', 'on:\n  push:\n    branches: ["release/*"]\n',
                   'on:\n  schedule:\n    - cron: "1 2 * * *"\n  workflow_dispatch:\n', "on:\n  pull_request:\n"):
            with self.subTest(on=on):
                self.assertEqual(self.only_main(workflow(on, job())), [])

    def test_job_conditions(self):
        seed = "SEED: ${{ github.event_name == 'push' && github.ref == 'refs/heads/main' }}"
        for condition, env, only in (
                ("github.event_name == 'push'", "", True),
                ("${{ always() && github.event_name == 'push' }}", "", True),
                ("github.ref == 'refs/heads/main'", "", True),
                ("github.event_name != 'pull_request'", "", True),
                ("env.SEED == 'true'", seed, True),
                (">-\n      ${{ github.event_name == 'push'\n      && github.repository == 'm7gtw/gateway' }}", "", True),
                # Not decidable: the event's payload. It counts as main only.
                ("github.event.pull_request.draft == false", "", True),
                ("github.base_ref == ''", "", True),
                # Negated, they are still not decided.
                ("${{ !startsWith(github.ref, 'refs/pull/') }}", "", True),
                ("!github.base_ref", "", True),
                ("!(github.event.pull_request.draft == true) && github.repository == 'm7gtw/gateway'", "", True),
                # A push does not run these at all.
                ("github.event_name != 'push'", "", False),
                ("github.event_name == 'pull_request'", "", False),
                ("${{ always() && github.event_name != 'push' }}", "", False),
                ("github.event_name == 'workflow_dispatch' || (github.event_name == 'pull_request' "
                 "&& github.event.pull_request.user.login != 'dependabot[bot]')", "", False),
                # Both events run these.
                ("${{ always() }}", "", False),
                ("${{ !cancelled() }}", "", False),
                ("github.repository == 'm7gtw/gateway'", "", False),
                ("github.event_name == 'pull_request' || env.SEED == 'true'", seed, False),
                ("matrix.stage == 'go' && contains(fromJSON('[\"a\"]'), matrix.job)", "", False)):
            with self.subTest(condition=condition):
                self.assertEqual(self.only_main(workflow(BOTH, job(condition=condition, env=env))),
                                 ["w.yml:build"] if only else [])

    def test_a_run_step_only_a_push_runs(self):
        seed = "SEED: ${{ github.event_name == 'push' && github.ref == 'refs/heads/main' }}"
        steps = ("      - name: Build\n        run: make build\n"
                 "      - name: Seed the cache\n        if: env.SEED == 'true'\n        uses: actions/cache/save@abc\n"
                 "      - name: Only on a pull request\n        if: github.event_name == 'pull_request'\n        run: make pr\n"
                 "      - name: Publish the index\n        if: env.SEED == 'true' && matrix.seed\n        run: make index\n")
        self.assertEqual(self.only_main(workflow(BOTH, job(steps=steps, env=seed))), ["w.yml:build:Publish the index"])

    def test_a_pull_request_trigger_that_does_not_cover_main(self):
        for trigger, only in (("    branches: [develop]\n", True), ("    types: [closed]\n", True),
                              ("    branches-ignore: [main]\n", True), ("    branches: [main]\n", False),
                              ('    branches:\n      - "ma*"\n', False)):
            with self.subTest(trigger=trigger):
                on = "on:\n  push:\n    branches: [main]\n  pull_request:\n" + trigger
                self.assertEqual(self.only_main(workflow(on, job())), ["w.yml:build"] if only else [])

    def test_a_push_that_ignores_branches(self):
        self.assertEqual(self.only_main(workflow("on:\n  push:\n    branches-ignore: [docs]\n", job())), ["w.yml:build"])
        self.assertEqual(self.only_main(workflow('on:\n  push:\n    tags: ["v*"]\n    branches-ignore: [docs]\n', job())),
                         ["w.yml:build"])
        self.assertEqual(self.only_main(workflow("on:\n  push:\n    branches-ignore: [main]\n", job())), [])

    def test_a_pull_request_trigger_narrower_than_the_push(self):
        on = 'on:\n  push:\n    branches: [main]\n  pull_request:\n    paths:\n      - "docs/**"\n'
        self.assertEqual(self.only_main(workflow(on, job())), ["w.yml:build"])
        same = ('on:\n  push:\n    branches: [main]\n    paths:\n      - "docs/**"\n'
                '  pull_request:\n    paths:\n      - "docs/**"\n')
        self.assertEqual(self.only_main(workflow(same, job())), [])

    def test_a_condition_it_cannot_parse_is_no_verdict(self):
        root = self.tree({"w.yml": workflow(BOTH, job(condition="github.event_name == 'push' &&"))})
        with self.assertRaises(check.Unreadable):
            check.problems(root)
        with contextlib.redirect_stderr(io.StringIO()) as errors:
            self.assertEqual(check.main(["--root", str(root)]), 2)
        self.assertIn("no verdict", errors.getvalue())


class TheList(Tree):
    def test_a_reason_or_a_pull_request_job_settles_a_main_only_job(self):
        workflows = {"w.yml": workflow(PUSH, job("upload")), "ci.yml": workflow(BOTH, job("check"))}
        self.assertEqual(len(self.found(workflows)), 1)
        self.assertEqual(self.found(workflows, "w.yml:upload | no-content | uploads the artifact the pull request built\n"), [])
        self.assertEqual(self.found(workflows, "w.yml:upload | pull-request | ci.yml:check | make build\n"), [])
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(check.main(["--root", str(self.tree(
                workflows, "w.yml:upload | pull-request | ci.yml:check | make build\n"))]), 0)
        self.assertIn("(1 listed)", out.getvalue())

    def test_a_step_is_listed_by_its_name(self):
        steps = "      - name: Publish the index\n        if: github.event_name == 'push'\n        run: make index\n"
        workflows = {"w.yml": workflow(BOTH, job(steps=steps))}
        with contextlib.redirect_stderr(io.StringIO()) as errors:
            self.assertEqual(check.main(["--root", str(self.tree(workflows))]), 1)
        self.assertIn("w.yml:build:Publish the index: runs on a push to main and on no pull request", errors.getvalue())
        self.assertEqual(self.found(workflows, "w.yml:build:Publish the index | no-content | writes the search index, from the build\n"), [])

    def test_a_stale_entry_fails(self):
        workflows = {"w.yml": workflow(BOTH, job())}
        self.assertEqual(self.found(workflows, "w.yml:build | no-content | it once ran only on a push to main\n"),
                         ["scripts/main-only-jobs.txt: w.yml:build is no longer a job or step only main runs; remove the entry"])

    def test_a_malformed_or_missing_list_is_no_verdict(self):
        workflows = {"w.yml": workflow(PUSH, job())}
        for listed in ("w.yml:build | no-content | short\n", "w.yml:build | no-content\n", "w.yml:build\n",
                       "w.yml:build | pull-request | ci.yml:check\n", "w.yml:build | skip | because it is fine to skip it\n",
                       "w.yml:build | no-content | uploads the artifact the pull request built\n" * 2):
            with self.subTest(listed=listed), self.assertRaises(check.Unreadable):
                check.problems(self.tree(workflows, listed))
        root = self.tree(workflows)
        (root / "scripts/main-only-jobs.txt").unlink()
        with self.assertRaisesRegex(check.Unreadable, "is missing"):
            check.problems(root)
        (root / ".github/workflows/w.yml").unlink()
        with self.assertRaisesRegex(check.Unreadable, "no workflow"):
            check.problems(root)


if __name__ == "__main__":
    unittest.main()
