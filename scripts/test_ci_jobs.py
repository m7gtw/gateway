#!/usr/bin/env python3
"""The pipeline's own shape: workflows, job scripts, the required check, the runner image.

What keeps the pipeline of docs/ci.md from drifting, read from the files
themselves: every job script is run by a workflow and every script's test by
a job; the one required check needs every job; the branch rule requires
exactly that check; the isolated runner's image follows the tree's pins.
Offline; the ruleset script runs against a stand-in `gh`.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import textwrap
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
WORKFLOWS = ROOT / ".github/workflows"
WORKFLOW = (WORKFLOWS / "ci.yml").read_text(encoding="utf-8")
ACTIONS = sorted((ROOT / ".github/actions").glob("*/action.yml"))
JOBS = ROOT / "scripts/ci"
DOCKERFILE = (ROOT / "scripts/ci-local/Dockerfile").read_text(encoding="utf-8")
# Imported by the tests of the test services, not tests themselves.
LIBRARIES = {"test_process.py", "test_services.py"}

sb_spec = importlib.util.spec_from_file_location("sandbox", ROOT / "scripts/sandbox.py")
sandbox = importlib.util.module_from_spec(sb_spec)
sb_spec.loader.exec_module(sandbox)


def pipeline_text():
    """Everything a workflow runs: the workflows, their local actions and
    the job scripts."""
    files = [*sorted(WORKFLOWS.glob("*.yml")), *ACTIONS, *sorted(JOBS.glob("*.sh"))]
    return "\n".join(path.read_text(encoding="utf-8") for path in files)


def jobs_of(workflow):
    """{job id: its text} of a workflow's jobs."""
    body = workflow.split("\njobs:\n", 1)[1]
    parts = re.split(r"(?m)^  ([a-z][a-z0-9-]*):\n", body)
    return dict(zip(parts[1::2], parts[2::2]))


class JobScripts(unittest.TestCase):
    def test_every_job_script_is_run_by_a_workflow_and_exists(self):
        scripts = {path.name for path in JOBS.glob("*.sh")} - {"lib.sh"}
        called = set(re.findall(r"sh scripts/ci/([a-z-]+\.sh)", "\n".join(p.read_text() for p in WORKFLOWS.glob("*.yml"))))
        self.assertEqual(called, scripts, "a job script no workflow runs, or a workflow naming a missing one")

    def test_every_script_test_runs_in_a_job(self):
        """A test file no job runs proves nothing: it is listed in
        scripts/ci/unit.sh (or run by a workflow step), by its name or by a
        discover pattern that matches it."""
        text = pipeline_text()
        named = set(re.findall(r"scripts/(test_[a-z0-9_]+\.py)", text))
        named |= set(re.findall(r"-s scripts -p '?(test_[a-z0-9_]+\.py)'?", text))
        patterns = re.findall(r"-s scripts -p '(test_[a-z0-9_*]+\.py)'", text)
        missing = []
        for path in sorted((ROOT / "scripts").glob("test_*.py")):
            if path.name in LIBRARIES or path.name in named:
                continue
            if any(re.fullmatch(pattern.replace("*", ".*"), path.name) for pattern in patterns):
                continue
            missing.append(path.name)
        self.assertEqual(missing, [], "add the test to scripts/ci/unit.sh")
        gone = sorted(name for name in named if not (ROOT / "scripts" / name).is_file())
        self.assertEqual(gone, [], "a job runs a test that does not exist")

    def test_the_job_scripts_parse(self):
        for path in sorted(JOBS.glob("*.sh")):
            done = subprocess.run(["sh", "-n", str(path)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, f"{path.name}: {done.stderr}")


class RequiredCheck(unittest.TestCase):
    """main advances only when the job "CI" passed, for everyone."""
    RULES = ROOT / ".github/ruleset.json"

    def test_the_rule_requires_exactly_the_ci_job_with_no_bypass(self):
        rules = json.loads(self.RULES.read_text())
        self.assertEqual(rules["enforcement"], "active")
        self.assertEqual(rules["bypass_actors"], [], "no one bypasses the rule, administrators included")
        self.assertEqual(rules["conditions"]["ref_name"]["include"], ["~DEFAULT_BRANCH"])
        required = next(r for r in rules["rules"] if r["type"] == "required_status_checks")["parameters"]["required_status_checks"]
        self.assertEqual([c["context"] for c in required], ["CI"])
        # Only GitHub Actions can report it.
        self.assertEqual({c["integration_id"] for c in required}, {15368})
        self.assertIn({"type": "non_fast_forward"}, rules["rules"])
        self.assertIn({"type": "deletion"}, rules["rules"])
        # No other workflow has a job of that name.
        for path in WORKFLOWS.glob("*.yml"):
            names = re.findall(r"(?m)^    name: (.+)$", path.read_text(encoding="utf-8"))
            self.assertEqual(names.count("CI"), 1 if path.name == "ci.yml" else 0, path.name)

    def test_the_ci_job_needs_every_other_job_and_always_runs(self):
        jobs = jobs_of(WORKFLOW)
        ci = jobs.pop("ci")
        self.assertTrue(ci.startswith("    name: CI\n    if: ${{ always() }}\n    needs:\n"), ci[:80])
        needs = re.findall(r"(?m)^      - ([a-z0-9-]+)$", ci.split("    needs:\n", 1)[1].split("    runs-on:", 1)[0])
        self.assertEqual(sorted(needs), sorted(jobs), "the job CI must need every job of ci.yml, so none fails unseen")
        # It fails on anything but success or skipped, and on a selection
        # that did not run.
        self.assertIn('wanted = "success" if job in expected else "skipped"', ci)

    def test_qualification_job_runs_on_pr_without_checking_out_code(self):
        header, steps = jobs_of(WORKFLOW)["qualified-push"].split("    steps:\n", 1)
        self.assertNotIn("\n    if:", header)
        self.assertIn("github.event_name == 'push'", steps.split("      - uses:", 1)[0])
        self.assertRegex(steps, r"uses: actions/checkout@[^\n]+\n        if: steps.event.outputs.protected == 'true'")
        self.assertIn("- id: range\n        if: steps.event.outputs.protected == 'true'", steps)

    def test_semgrep_scans_if_qualification_fails_or_supplies_no_receipt(self):
        job = jobs_of(WORKFLOW)["semgrep"]
        self.assertIn("    needs: qualified-push\n", job)
        self.assertIn("    if: ${{ !cancelled() && (needs.qualified-push.result != 'success' || needs.qualified-push.outputs.run == '') }}\n", job)

    def test_editorial_verdict_refuses_a_skipped_or_missing_selected_job(self):
        text = jobs_of(WORKFLOW)["ci"]
        rule = textwrap.dedent(text.split("python3 -I - <<'PY'\n", 1)[1].split("\n          PY", 1)[0])
        selected = {"qualified-push", "changes", "hygiene", "semgrep", "dependency-review", "private-lists",
                    "site", "browser-site"}
        base = {name: {"result": "success" if name in selected else "skipped"}
                for name in jobs_of(WORKFLOW) if name != "ci"}
        base["changes"]["outputs"] = {"editorial": "true", "policy": json.dumps({"prose": True, "static_parts": [], "unit_parts": [], "contracts": False}), "go": "false", "race": "[]", "fuzz": "false",
                                      "console": "false", "site": "true", "build": "false"}
        for result in ("success", "skipped", "cancelled", "missing", "missing scan"):
            reports = dict(base)
            if result == "missing scan":
                reports["semgrep"] = {"result": "skipped"}
            elif result == "missing":
                del reports["site"]
            else:
                reports["site"] = {"result": result}
            env = dict(os.environ, RESULTS=json.dumps(reports), EVENT="pull_request", OWN_PR="true", BOT_PR="false")
            done = subprocess.run([sys.executable, "-I", "-c", rule], env=env, capture_output=True, text=True)
            self.assertEqual(done.returncode == 0, result == "success", done.stderr)

    def test_race_verdict_requires_compilation_only_for_the_full_matrix(self):
        jobs = jobs_of(WORKFLOW)
        rule = textwrap.dedent(jobs["ci"].split("python3 -I - <<'PY'\n", 1)[1].split("\n          PY", 1)[0])
        full = [f"{index}/12" for index in range(1, 13)]
        required = {"qualified-push", "changes", "hygiene", "semgrep", "private-lists", "dependency-review", "race"}
        cases = [(["changed"], "skipped", True), (["critical"], "skipped", True),
                 (full, "success", True), (full, "skipped", False), (full, "failure", False),
                 (["2/12"], "success", False)]
        for selection, preparation, passes in cases:
            with self.subTest(selection=selection, preparation=preparation):
                reports = {name: {"result": "success" if name in required else "skipped"}
                           for name in jobs if name != "ci"}
                reports["race-prepare"]["result"] = preparation
                policy = {"prose": True, "static_parts": [], "unit_parts": [], "contracts": False}
                plan = dict.fromkeys(("go", "console", "site", "build", "fuzz", "candidate"), "false")
                plan.update(race=json.dumps(selection), policy=json.dumps(policy))
                reports["changes"]["outputs"] = plan
                env = dict(os.environ, RESULTS=json.dumps(reports), EVENT="pull_request", OWN_PR="true", BOT_PR="false")
                result = subprocess.run([sys.executable, "-I", "-c", rule], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode == 0, passes, result.stdout + result.stderr)

    def test_unknown_or_duplicate_unit_parts_fail_the_verdict(self):
        rule = textwrap.dedent(jobs_of(WORKFLOW)["ci"].split("python3 -I - <<'PY'\n", 1)[1].split("\n          PY", 1)[0])
        for parts in (["scripts", "new-suite"], ["web", "console"], ["scripts", "scripts"], "web"):
            with self.subTest(parts=parts):
                outputs = dict(build="false", policy=json.dumps(dict(prose=True, static_parts=[], unit_parts=parts)))
                env = dict(os.environ, RESULTS=json.dumps({"changes": {"result": "success", "outputs": outputs}}),
                           EVENT="pull_request", OWN_PR="true", BOT_PR="false")
                done = subprocess.run([sys.executable, "-I", "-c", rule], env=env, capture_output=True, text=True)
                self.assertNotEqual(done.returncode, 0)
                self.assertIn("selection", done.stderr)

    def test_integrated_candidate_requires_independent_receipt_and_push_checks(self):
        text = jobs_of(WORKFLOW)["ci"]
        rule = textwrap.dedent(text.split("python3 -I - <<'PY'\n", 1)[1].split("\n          PY", 1)[0])
        policy = {"prose": False, "extended": False, "contracts": False, "static_parts": [], "unit_parts": []}
        required = {"qualified-push", "changes", "hygiene", "private-lists"}
        for invalid in (None, "hygiene", "private-lists", "qualified-push", "receipt", "base", "candidate"):
            with self.subTest(invalid=invalid):
                reports = {name: {"result": "success" if name in required else "skipped"}
                           for name in jobs_of(WORKFLOW) if name != "ci"}
                reports["qualified-push"]["outputs"] = {"run": "17", "kind": "release"}
                reports["changes"]["outputs"] = {"policy": json.dumps(policy), "reused": "18" if invalid == "receipt" else "17",
                    "candidate": "false" if invalid == "candidate" else "true", "go": "false", "build": "true",
                    "race": "[]", "console": "false", "site": "false", "fuzz": "false"}
                if invalid in required:
                    reports[invalid]["result"] = "skipped"
                env = dict(os.environ, RESULTS=json.dumps(reports), EVENT="push", OWN_PR="false", BOT_PR="false",
                           PROTECTED_PUSH="false" if invalid == "base" else "true")
                done = subprocess.run([sys.executable, "-I", "-c", rule], env=env, capture_output=True, text=True)
                self.assertEqual(done.returncode == 0, invalid is None, done.stdout + done.stderr)

    def test_a_job_with_a_condition_of_its_own_still_reports_a_failed_need(self):
        """A job that runs after others only when selected is skipped when
        one of them fails; the failed one is in CI's needs, so the run is
        red. The one job that always() runs is the build's record."""
        always = [name for name, text in jobs_of(WORKFLOW).items() if "always()" in text.split("    steps:\n", 1)[0]]
        self.assertEqual(sorted(always), ["ci", "release-build"])

    def test_every_job_has_a_time_limit_within_the_budget(self):
        for path in WORKFLOWS.glob("*.yml"):
            for name, text in jobs_of(path.read_text(encoding="utf-8")).items():
                limit = re.search(r"(?m)^    timeout-minutes: ([0-9]+)$", text)
                with self.subTest(workflow=path.name, job=name):
                    self.assertIsNotNone(limit, "a job without timeout-minutes runs for six hours when it hangs")
                    if path.name in ("ci.yml", "daily.yml"):
                        self.assertLessEqual(int(limit[1]), 20)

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
        live = json.loads(self.RULES.read_text()) | {"id": 3, "name": "main: an earlier name"}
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
        self.assertNotRegex(json.loads(self.RULES.read_text())["name"], r"\b(two|three|four|five|six|seven|eight|nine|ten|\d+)\b")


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



class RunnerImage(unittest.TestCase):
    """What would let the isolated runner drift from the hosted runner."""

    def test_the_image_is_pinned_and_follows_the_tree(self):
        stages = re.findall(r"^FROM (\S+)", DOCKERFILE, re.M)
        self.assertEqual(len(stages), 4)
        for image in stages:
            self.assertRegex(image, r"^[a-z]+:[0-9][A-Za-z0-9.-]*@sha256:[0-9a-f]{64}$")
        go = re.search(r"^toolchain go(\S+)$", (ROOT / "go.mod").read_text(), re.M).group(1)
        node = re.search(r"^FROM .*node:([0-9.]+)-alpine@sha256:", (ROOT / "Dockerfile").read_text(), re.M).group(1)
        python = re.search(r'python-version: "([0-9.]+)"', (ROOT / ".github/actions/setup/action.yml").read_text(encoding="utf-8")).group(1)
        self.assertIn(f"FROM golang:{go}-bookworm@", DOCKERFILE, "move scripts/ci-local/Dockerfile with go.mod's toolchain")
        self.assertIn(f"FROM node:{node}-bookworm-slim@", DOCKERFILE, "move scripts/ci-local/Dockerfile with the Dockerfile's Node")
        self.assertIn(f"FROM python:{python}-bookworm@", DOCKERFILE, "move scripts/ci-local/Dockerfile with the workflows' Python")

    def test_one_python_everywhere(self):
        versions = set(re.findall(r'python-version: "([0-9.]+)"', pipeline_text()))
        self.assertEqual(len(versions), 1, versions)

    def test_every_cache_volume_is_the_runners_own(self):
        """A named volume mounted where the image has no directory is created
        owned by root, and the job, which runs as the runner user, cannot
        write to it (staticcheck's cache failed so: "permission denied")."""
        created = re.search(r"install -d -o runner -g runner ([^\n]+)\n", DOCKERFILE.replace("\\\n", " ")).group(1).split()
        for suffix, mount in sandbox.CACHES.items():
            self.assertIn(mount, created, f"the volume {suffix} needs its directory in scripts/ci-local/Dockerfile")
        self.assertIn(sandbox.SOURCE, created)
        # The image's environment points the tools at them.
        for variable, mount in (("GOCACHE", "gobuild"), ("GOMODCACHE", "gomod"), ("npm_config_cache", "npm"),
                                ("STATICCHECK_CACHE", "staticcheck")):
            self.assertIn(f"{variable}={sandbox.CACHES[mount]}", DOCKERFILE)


if __name__ == "__main__":
    unittest.main()
