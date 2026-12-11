#!/usr/bin/env python3
"""The local reproduction of the public CI (scripts/ci_local.py).

Offline: Docker is a stand-in. The tests hold the record rules (a pass is
keyed by the commit's tree hash; a second run runs nothing; a failed run
resumes at the job that failed; another tree has no pass; a clean run does
not accept a cached pass), the clone each job runs on (the commit asked
for, with its history, nothing uncommitted), and the three things that would
let the container drift from the workflow: its image's pins, the workflow's
steps, and the workflow's jobs. The jobs run through the isolated runner's
launcher (scripts/sandbox.py, its own tests in scripts/test_sandbox.py).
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
spec = importlib.util.spec_from_file_location("ci_local", ROOT / "scripts/ci_local.py")
ci = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ci)
# The recorded main checkout (~/.config/m7gtw-sandbox/harness) is this
# machine's; the tests stand this checkout in for it.
RECORDED_HARNESS = ci.harness_root
ci.harness_root = lambda: ROOT

DOCKERFILE = (ROOT / "scripts/ci-local/Dockerfile").read_text(encoding="utf-8")
JOB = (ROOT / "scripts/ci-local/job.sh").read_text(encoding="utf-8")
WORKFLOW = ci.WORKFLOW.read_text(encoding="utf-8")


sb_spec = importlib.util.spec_from_file_location("sandbox", ROOT / "scripts/sandbox.py")
sandbox = importlib.util.module_from_spec(sb_spec)
sb_spec.loader.exec_module(sandbox)


class RecordedHarness(unittest.TestCase):
    def home(self, text):
        home = Path(tempfile.mkdtemp(prefix="ci-local-home-"))
        self.addCleanup(shutil.rmtree, home, ignore_errors=True)
        if text is not None:
            (home / ".config/m7gtw-sandbox").mkdir(parents=True)
            (home / ".config/m7gtw-sandbox/harness").write_text(text)
        return home

    def test_the_jobs_run_the_recorded_main_checkout_s_launcher_never_this_tree_s(self):
        home = self.home("# main\n/opt/main\n/opt/try\n")
        with mock.patch.dict(os.environ, {"HOME": str(home)}):
            os.environ.pop("M7GTW_SANDBOX_HARNESS", None)
            self.assertEqual(RECORDED_HARNESS(), Path("/opt/main").resolve())
            os.environ["M7GTW_SANDBOX_HARNESS"] = "/opt/try"
            self.assertEqual(RECORDED_HARNESS(), Path("/opt/try").resolve())
            os.environ["M7GTW_SANDBOX_HARNESS"] = str(ROOT)
            self.assertEqual(RECORDED_HARNESS(), Path("/opt/main").resolve())
        for text in (None, "relative/path\n", "# only a comment\n"):
            with self.subTest(text=text), mock.patch.dict(os.environ, {"HOME": str(self.home(text))}), \
                    self.assertRaises(SystemExit):
                RECORDED_HARNESS()
        self.assertEqual(ci.HARNESS_READER, sandbox.HARNESS_READER)


class FakeDocker:
    """Stands for the launcher: records the jobs it is asked to run; fails
    the ones in `failing`."""

    def __init__(self, failing=()):
        self.failing, self.ran, self.clean = set(failing), [], []

    def run_job(self, job, source, clean, cpus, log):
        self.ran.append(job)
        self.clean.append(clean)
        Path(log).write_text("log\n")
        return 1 if job in self.failing else 0


class Records(unittest.TestCase):
    def setUp(self):
        self.records = Path(tempfile.mkdtemp(prefix="ci-local-"))
        self.addCleanup(shutil.rmtree, self.records, ignore_errors=True)
        self.tree = "a" * 40

    def clone(self, rev, out):
        return "c" * 40, self.tree

    def run_ci(self, docker, **kw):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            status = ci.run(docker=docker, clone=self.clone, directory=self.records, **kw)
        return status, out.getvalue()

    def test_a_pass_is_recorded_under_the_tree_and_a_second_run_runs_nothing(self):
        docker = FakeDocker()
        status, output = self.run_ci(docker)
        self.assertEqual(status, 0, output)
        self.assertEqual(docker.ran, list(ci.ORDER))
        record = json.loads((self.records / f"{self.tree}.json").read_text())
        self.assertTrue(ci.passed(record))
        self.assertEqual(record["commit"], "c" * 40)
        self.assertIn("PASSED", output)

        again = FakeDocker()
        status, output = self.run_ci(again)
        self.assertEqual(status, 0)
        self.assertEqual(again.ran, [])
        self.assertIn("nothing to run", output)
        # Forced, every job runs again.
        forced = FakeDocker()
        self.run_ci(forced, rerun=True)
        self.assertEqual(forced.ran, list(ci.ORDER))

    def test_a_failed_run_has_no_pass_and_resumes_at_the_failed_job(self):
        docker = FakeDocker(failing={"unit"})
        status, output = self.run_ci(docker)
        self.assertEqual(status, 1)
        self.assertEqual(docker.ran, ["hygiene", "static-1", "static-2", "unit"])  # stops at the failure
        self.assertIn("FAILED in job unit", output)
        record = ci.load_record(self.tree, self.records)
        self.assertFalse(ci.passed(record))
        self.assertEqual(record["jobs"]["unit"]["result"], "failed")

        fixed = FakeDocker()
        status, output = self.run_ci(fixed)
        self.assertEqual(status, 0)
        self.assertEqual(fixed.ran, list(ci.ORDER[ci.ORDER.index("unit"):]))
        self.assertIn("static-1 reused", output)
        self.assertTrue(ci.passed(ci.load_record(self.tree, self.records)))

    def test_another_tree_has_no_pass(self):
        self.run_ci(FakeDocker())
        self.tree = "b" * 40
        docker = FakeDocker()
        self.run_ci(docker)
        self.assertEqual(docker.ran, list(ci.ORDER))

    def test_a_clean_run_does_not_accept_a_cached_pass(self):
        self.run_ci(FakeDocker())
        docker = FakeDocker()
        status, _ = self.run_ci(docker, clean=True)
        self.assertEqual(status, 0)
        self.assertEqual(docker.ran, list(ci.ORDER))
        self.assertEqual(set(docker.clean), {True})
        # A clean pass serves a later cached request.
        later = FakeDocker()
        self.run_ci(later)
        self.assertEqual(later.ran, [])

    def test_two_cached_runs_at_once_are_refused(self):
        """They would share the cache volumes, and a job empties the tool
        cache when its pins differ."""
        outer = self

        class Reentering(FakeDocker):
            def run_job(self, job, *args):
                if job == "hygiene":
                    with outer.assertRaises(ci.CILocalError) as refused:
                        ci.run(docker=FakeDocker(), clone=lambda rev, out: ("d" * 40, "b" * 40), directory=outer.records)
                    outer.assertIn("another ci-local run", str(refused.exception))
                    # A clean run uses no volume and may run beside it.
                    beside = FakeDocker()
                    with contextlib.redirect_stdout(io.StringIO()):
                        ci.run(docker=beside, clone=lambda rev, out: ("d" * 40, "b" * 40), directory=outer.records, clean=True)
                    outer.assertEqual(beside.ran, list(ci.ORDER))
                return super().run_job(job, *args)

        status, output = self.run_ci(Reentering())
        self.assertEqual(status, 0, output)
        # The lock is released with the run.
        status, _ = self.run_ci(FakeDocker(), rerun=True)
        self.assertEqual(status, 0)

    def test_a_pass_under_another_image_or_other_steps_is_not_a_pass(self):
        """The record's key holds the container's definition and the job's
        steps: when either changes, the tree runs again."""
        self.run_ci(FakeDocker())
        self.assertTrue(ci.passed(ci.load_record(self.tree, self.records)))
        with mock.patch.object(ci, "harness", lambda: "another-harness"):
            self.assertFalse(ci.passed(ci.load_record(self.tree, self.records)))
            docker = FakeDocker()
            self.run_ci(docker)
            self.assertEqual(docker.ran, list(ci.ORDER))
        self.assertEqual(len(ci.harness()), 16)

    def test_one_job_alone_is_not_a_pass(self):
        docker = FakeDocker()
        self.run_ci(docker, jobs=["hygiene"])
        self.assertEqual(docker.ran, ["hygiene"])
        self.assertFalse(ci.passed(ci.load_record(self.tree, self.records)))

    def test_a_damaged_or_foreign_record_is_no_record(self):
        self.records.mkdir(exist_ok=True)
        (self.records / f"{self.tree}.json").write_text("{not json")
        self.assertEqual(ci.load_record(self.tree, self.records)["jobs"], {})
        (self.records / f"{self.tree}.json").write_text(json.dumps({"tree": "b" * 40, "jobs": {j: {"result": "passed", "harness": ci.harness()} for j in ci.ORDER}}))
        self.assertFalse(ci.passed(ci.load_record(self.tree, self.records)))


def git(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, capture_output=True, text=True, check=True).stdout.strip()


class Clone(unittest.TestCase):
    """The jobs run on a clone of the commit, straight from this repository."""

    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="ci-local-clone-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
        self.repo = self.scratch / "repo"
        self.repo.mkdir()
        git(self.repo, "init", "-q", "-b", "main")
        for name, value in (("user.name", "test"), ("user.email", "test@example.invalid"), ("commit.gpgsign", "false")):
            git(self.repo, "config", name, value)
        (self.repo / "a.txt").write_text("one\n")
        git(self.repo, "add", "a.txt")
        git(self.repo, "commit", "-q", "-m", "first")
        self.first = git(self.repo, "rev-parse", "HEAD")
        (self.repo / "a.txt").write_text("two\n")
        git(self.repo, "commit", "-q", "-am", "second")
        # Uncommitted and ignored files are not the commit's.
        (self.repo / "a.txt").write_text("uncommitted\n")
        (self.repo / "loose.txt").write_text("untracked\n")

    def test_the_clone_is_the_commit_asked_for_with_its_history(self):
        out = self.scratch / "clone"
        commit, tree = ci.clone_tree("HEAD~1", out, root=self.repo)
        self.assertEqual(commit, self.first)
        self.assertEqual(tree, git(self.repo, "rev-parse", "HEAD~1^{tree}"))
        self.assertEqual(git(out, "rev-parse", "HEAD"), self.first)
        self.assertEqual((out / "a.txt").read_text(), "one\n")
        self.assertFalse((out / "loose.txt").exists())
        self.assertEqual(git(out, "status", "--porcelain"), "")
        # The bundle the launcher sends holds HEAD and its history.
        self.assertEqual(git(out, "rev-list", "--count", "HEAD"), "1")
        commit, _ = ci.clone_tree("HEAD", self.scratch / "head", root=self.repo)
        self.assertEqual(git(self.scratch / "head", "rev-list", "--count", "HEAD"), "2")
        self.assertEqual((self.scratch / "head/a.txt").read_text(), "two\n")

    def test_a_name_that_is_no_commit_is_refused(self):
        with self.assertRaises(ci.CILocalError) as refused:
            ci.clone_tree("no-such-branch", self.scratch / "none", root=self.repo)
        self.assertIn("cannot read no-such-branch", str(refused.exception))
        self.assertFalse((self.scratch / "none").exists())

    def test_check_names_the_missing_jobs_and_the_command(self):
        records = self.scratch / "records"
        commit, tree = ci.public_tree("HEAD", root=self.repo)
        with mock.patch.object(ci, "public_tree", lambda rev="HEAD": (commit, tree)):
            ok, message = ci.check(directory=records)
            self.assertFalse(ok)
            self.assertIn("missing: " + ", ".join(ci.ORDER), message)
            self.assertIn(f"scripts/ci-local.sh --rev {commit[:12]}", message)
            ci.save_record({"tree": tree, "jobs": {job: {"result": "passed", "time": "2026-12-09T03:00:00+00:00",
                                                         "harness": ci.harness()} for job in ci.ORDER}}, records)
            ok, message = ci.check(directory=records)
            self.assertTrue(ok, message)
            self.assertIn("passed the clean-Linux run", message)


class Container(unittest.TestCase):
    """What would let the container drift from the hosted runner."""

    def test_the_image_is_pinned_and_follows_the_tree(self):
        stages = re.findall(r"^FROM (\S+)", DOCKERFILE, re.M)
        self.assertEqual(len(stages), 4)
        for image in stages:
            self.assertRegex(image, r"^[a-z]+:[0-9][A-Za-z0-9.-]*@sha256:[0-9a-f]{64}$")
        go = re.search(r"^toolchain go(\S+)$", (ROOT / "go.mod").read_text(), re.M).group(1)
        node = re.search(r"^FROM .*node:([0-9.]+)-alpine@sha256:", (ROOT / "Dockerfile").read_text(), re.M).group(1)
        python = re.search(r'python-version: "([0-9.]+)"', WORKFLOW).group(1)
        self.assertIn(f"FROM golang:{go}-bookworm@", DOCKERFILE, "move scripts/ci-local/Dockerfile with go.mod's toolchain")
        self.assertIn(f"FROM node:{node}-bookworm-slim@", DOCKERFILE, "move scripts/ci-local/Dockerfile with the Dockerfile's Node")
        self.assertIn(f"FROM python:{python}-bookworm@", DOCKERFILE, "move scripts/ci-local/Dockerfile with the workflow's Python")
        # The job refuses an image behind the tree instead of running on it.
        self.assertIn("Move the pins in scripts/ci-local/Dockerfile", JOB)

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

    def test_the_job_runs_the_workflow_steps(self):
        """Every run step of the workflow's gate and hygiene jobs has its
        command in the container's job; a step added to the workflow fails
        here until the job follows."""
        # Each step's counterpart: its file of the harness and the text that
        # does it there (a tool the workflow installs is in the image; the
        # dependencies are phase one's; the service images the launcher's).
        files = {"job": JOB, "image": DOCKERFILE, "fetch": (ROOT / "scripts/ci-local/fetch.sh").read_text(encoding="utf-8"),
                 "launcher": (ROOT / "scripts/sandbox.py").read_text(encoding="utf-8")}
        mirrored = {
            "Node version of the image build": ("job", "want_node=$(sed -n 's/^FROM .*node:"),
            "Pinned helm and kubectl": ("image", "scripts/install-ci-tools.py --dir /opt/m7gtw-tooling/ci-bin helm kubectl"),
            "Locked Python environment (OpenAPI semantics)": ("image", "--require-hashes --only-binary=:all: -r scripts/openapi-validation-requirements.lock"),
            "Dependencies (explicit setup; the gate never downloads)": ("fetch", 'go mod download\n'),
            "Site dependencies (the documentation site and the landing)": ("launcher", 'NPM_PROJECTS = ("web", "docs-site", "site/landing")'),
            "Pinned security tools": ("image", "SECURITY_TOOLS=/opt/m7gtw-tooling/bin sh scripts/install-security-tools.sh"),
            "Test service images (pinned by digest)": ("launcher", 'self.docker.call(["pull", "--quiet", image_ref])'),
            "Allow unprivileged user namespaces": ("job", "unshare --net --map-root-user true"),
            "scripts/quality-gate.sh public (one stage or shard)": ("job", "GATEWAY_GATE_STAGES=$stage GATEWAY_GATE_SHARD=$shard scripts/quality-gate.sh public"),
            "Pinned gitleaks and actionlint": ("image", "--dir /opt/m7gtw-tooling/hygiene-bin gitleaks actionlint"),
            "Secret scan (history, index and working tree)": ("job", "python3 scripts/security_secrets.py --tool"),
            "Public tree rules (records, Portuguese quotes, links, contributor guide)": ("job", "python3 scripts/check-public-tree.py"),
            "No local gate": ("job", "python3 scripts/check-no-local-gate.py"),
            "One release version everywhere": ("job", "python3 -I scripts/check-release-version.py"),
            "No job runs only on main": ("job", "python3 scripts/check-main-only-jobs.py"),
            "No tracked build output": ("job", "python3 scripts/check-tracked-artifacts.py"),
            "actionlint": ("job", "-no-color -shellcheck= -pyflakes= .github/workflows/*.yml"),
        }
        self.assertIn('npm --prefix "$project" ci --ignore-scripts', files["fetch"])
        # The base of the ratchets, which the workflow's gate step names.
        self.assertIn("GATEWAY_PARITY_BASE_REF: ${{ github.event.pull_request.base.sha }}", WORKFLOW)
        self.assertIn("GATEWAY_PARITY_BASE_REF=$(git rev-parse --verify -q 'HEAD^{commit}^' || true)\nexport GATEWAY_PARITY_BASE_REF\n", JOB)
        # Reporting and cache steps change no verdict.
        # The task-ID step reads a pull request's commits, head branch and title,
        # which a clone of one commit has none of.
        # The review-record step reads the pull request's description.
        unmirrored = {"Coverage report", "Coverage profile of the shard", "Every stage passed",
                      "No task ID in the commit messages, the branch name or the title",
                      "The pull request's description, as it is now",
                      "Sensitive paths carry their review record"}
        jobs = re.split(r"\n  (?=[a-z-]+:\n    name: )", WORKFLOW.split("\njobs:\n", 1)[1])
        seen = set()
        for job in jobs:
            name = job.strip().split(":", 1)[0]
            if name not in ("stages", "hygiene"):
                continue
            for chunk in re.split(r"\n      - ", job)[1:]:
                named = re.search(r"(?:^|\n\s+)name: ([^\n]+)", chunk)
                if named is None or not re.search(r"(?:^|\n\s+)run:", chunk):
                    continue
                step = named.group(1)
                seen.add(step)
                if step in unmirrored:
                    continue
                self.assertIn(step, mirrored, f"workflow step {step!r} has no counterpart in the isolated runner")
                where, text = mirrored[step]
                self.assertIn(text, files[where], step)
        self.assertEqual(sorted(set(mirrored) - seen), [], "a mirrored step the workflow no longer has")

    def test_the_jobs_are_the_workflow_jobs(self):
        matrix = re.findall(r"^ +- \{job: ([a-z0-9-]+), stage: ([a-z-]+), shard: \"?([0-9/]*)\"?,", WORKFLOW, re.M)
        self.assertGreater(len(matrix), 3)
        self.assertEqual(list(ci.ORDER), ["hygiene"] + [job for job, _stage, _shard in matrix])
        self.assertEqual(sorted(ci.ORDER), sorted(ci.JOBS))
        for job, minutes in ci.JOBS.items():
            block = WORKFLOW.split("\n  hygiene:\n" if job == "hygiene" else "\n  stages:\n", 1)[1]
            self.assertEqual(int(re.search(r"timeout-minutes: (\d+)", block).group(1)), minutes, job)
        # The job reads its stage and shard from the same matrix lines.
        for job, stage, shard in matrix:
            line = next(l for l in WORKFLOW.splitlines() if l.lstrip().startswith(f"- {{job: {job}, "))
            for expression, want in (("s/.*stage: ([a-z-]+),.*/\\1/", stage), ('s/.*shard: "?([0-9/]*)"?,.*/\\1/', shard)):
                got = subprocess.run(["sed", "-E", expression], input=line + "\n", capture_output=True, text=True).stdout.strip()
                self.assertEqual(got, want, (job, expression))
        self.assertIn("grep -E \"^ +- \\{job: $job, stage: \" .github/workflows/ci.yml", JOB)

    def test_a_clean_run_reads_no_cache_and_looks_like_a_push(self):
        calls = []

        class Process:
            stdout = []

            def wait(self):
                return 0

        def popen(command, **kw):
            calls.append(command)
            return Process()

        scratch = Path(tempfile.mkdtemp(prefix="ci-local-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        with mock.patch.object(subprocess, "Popen", popen):
            runner = ci.Sandbox(ROOT)
            runner.run_job("static-1", scratch, True, None, scratch / "clean.log")
            runner.run_job("postgres-2", scratch, False, "4", scratch / "cached.log")
        clean, cached = calls
        self.assertEqual(clean[1:5], ["-I", "-S", str(ROOT / "scripts/sandbox.py"), "job"])
        self.assertIn("--clean", clean)
        self.assertNotIn("--clean", cached)
        self.assertEqual(json.loads(cached[cached.index("--entry") + 1]), {"stage": "postgres", "shard": "2/2"})
        self.assertEqual(cached[cached.index("--cpus") + 1], "4")
        self.assertEqual(cached[cached.index("--timeout") + 1], str(ci.JOBS["postgres-2"] * 60))
        # The launcher gives the two runs their environments.
        self.assertEqual(sandbox.job_env(True)["GITHUB_EVENT_NAME"], "push")
        self.assertNotIn("GATEWAY_GATE_RECORDS", sandbox.job_env(True))
        self.assertEqual(sandbox.job_env(False)["GITHUB_EVENT_NAME"], "pull_request")
        self.assertEqual(sandbox.job_env(False)["GATEWAY_GATE_RECORDS"], sandbox.CACHES["records"])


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
    """The prepared rule of the public repository: main advances only on the
    eight checks, for everyone. Prepared, never applied by a test or a gate."""
    RULES = ROOT / ".github/ruleset.json"

    def test_it_requires_exactly_the_workflow_checks_with_no_bypass(self):
        rules = json.loads(self.RULES.read_text())
        self.assertEqual(rules["enforcement"], "active")
        self.assertEqual(rules["bypass_actors"], [], "no one bypasses the rule, administrators included")
        self.assertEqual(rules["conditions"]["ref_name"]["include"], ["~DEFAULT_BRANCH"])
        required = next(r for r in rules["rules"] if r["type"] == "required_status_checks")["parameters"]["required_status_checks"]
        # The names the checks report under are the jobs' names; the stage
        # jobs report through the one job that needs them all.
        jobs = dict(re.findall(r"\n  ([a-z-]+):\n    name: ([^\n]+)", WORKFLOW))
        review = re.findall(r"\n  review:\n    name: ([^\n]+)",
                            (ROOT / ".github/workflows/dependency-review.yml").read_text(encoding="utf-8"))
        self.assertEqual(sorted(c["context"] for c in required),
                         sorted([jobs[name] for name in ("gate", "hygiene", "private-lists", "semgrep", "security",
                                                          "release-gate", "release-build", "site")] + review))
        self.assertEqual(review, ["Dependency review"])
        self.assertEqual(sorted(jobs), ["dynamic-scan-judge", "gate", "hygiene", "private-lists", "release", "release-binaries", "release-build",
                                        "release-gate", "release-image", "release-pack", "release-scan", "security", "security-scan",
                                        "semgrep", "site", "stages"])
        # Everything runs on the pull request, the release gate and the
        # release build included: each reports through its one aggregate
        # job, which runs on every pull request (the build's is skipped only
        # for a fork's, which never reaches main through the pipeline).
        for name in ("release-gate", "release-build", "security", "gate"):
            self.assertRegex(WORKFLOW.split(f"\n  {name}:\n", 1)[1].split("\n    steps:\n", 1)[0], r"\n    if: (?:>-\n      )?\$\{\{ always\(\)")
        # Only GitHub Actions can report them.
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
