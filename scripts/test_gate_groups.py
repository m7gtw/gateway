#!/usr/bin/env python3
"""The release gate's groups stay a partition of the whole gate.

scripts/quality-gate-checks.sh tags its steps with in_group, and the
full-suite workflow runs one job per group. The test runs a copy of the
script in a scratch tree where every command it calls is a logging stub,
once with the group unset and once per group, and compares what ran: the
groups together must run exactly the steps of the whole gate, each once,
apart from the setup every group repeats. A step added outside every group,
(it then runs once per group), or behind a condition that only holds in
split mode, fails here. It also
checks that the workflow runs each group through the real gate. Offline;
nothing of the real gate runs.
"""
from collections import Counter
import importlib.util
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/quality-gate-checks.sh"
WORKFLOW = ROOT / ".github/workflows/full.yml"
# Commands on PATH that the script calls; each stub logs its argv.
COMMANDS = ("python3", "node", "npm", "go", "gofmt", "kubectl", "git", "date")
# Repeated by design in every group: the Go toolchain check of the preamble,
# the cleanup an earlier run may still owe (instant when none is) and the
# console build (every group compiles the gateway or serves the UI).
SHARED = Counter({"python3 -I -c": 1, "npm --prefix web run build": 1,
                  "python3 scripts/with-test-services.py --retry-pending-cleanups": 1})
ENV = {"GATEWAY_TEST_DATABASE_URL": "postgres://stub", "GATEWAY_TEST_REDIS_URL": "redis://stub",
       "GATEWAY_TEST_MEMCACHED_ADDRESS": "stub:11211", "OPENAPI_PYTHON": "openapi-python",
       "SDK_PYTHON": "sdk-python", "SECURITY_PUBLICATION": "stub"}


def script_groups(text=None):
    text = text if text is not None else SCRIPT.read_text(encoding="utf-8")
    match = re.search(r"^\s*all \| ([a-z| -]+)\) ;;$", text, re.M)
    return [g.strip() for g in match.group(1).split("|")]


def as_runner(text, directory):
    """The script as the isolated runner's copy would run it: the gate
    names /usr/bin/uname and /harness/runner.sh by absolute path, so the
    stub copy points them at a uname that answers Linux and a marker file.
    The run still needs CI_SANDBOX=1 (runner_env)."""
    directory = Path(directory)
    (directory / "bin").mkdir(exist_ok=True)
    uname = directory / "bin/stub-uname"
    uname.write_text("#!/bin/sh\necho Linux\n")
    uname.chmod(0o755)
    (directory / "harness-runner.sh").touch()
    return text.replace("/usr/bin/uname", str(uname)).replace("/harness/runner.sh", str(directory / "harness-runner.sh"))


def runner_env(_directory=None):
    return {"CI_SANDBOX": "1"}


class StubTree:
    """A scratch copy of the gate script whose every callee only logs."""

    def __init__(self, text):
        self.dir = Path(tempfile.mkdtemp(prefix="gate-groups-"))
        (self.dir / "scripts").mkdir()
        (self.dir / "bin").mkdir()
        (self.dir / "clients/go").mkdir(parents=True)
        # The setup the gate skips when present.
        (self.dir / "web/node_modules").mkdir(parents=True)
        (self.dir / "docs-site/node_modules").mkdir(parents=True)
        self.log = self.dir / "calls.log"
        (self.dir / "scripts/quality-gate-checks.sh").write_text(as_runner(text, self.dir), encoding="utf-8")
        # One log line per call, with newlines inside arguments flattened.
        stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $(printf "%s" "$*" | tr "\\n" " ")" >> "{log}"\n'.format(log=self.log)
        names = set(re.findall(r"scripts/([A-Za-z0-9_.-]+\.sh)", text)) - {"quality-gate-checks.sh"}
        for name in names:
            path = self.dir / "scripts" / name
            path.write_text(stub.replace('$(basename "$0")', "scripts/" + name), encoding="utf-8")
            path.chmod(0o755)
        for name in COMMANDS + ("openapi-python", "sdk-python"):
            path = self.dir / "bin" / name
            path.write_text(stub, encoding="utf-8")
            path.chmod(0o755)

    def run(self, mode, group=None, shard=None, profile=None):
        self.log.write_text("")
        env = {"PATH": f"{self.dir / 'bin'}:/usr/bin:/bin", "HOME": str(self.dir),
               "GATEWAY_GATE_RUNNER": mode, **ENV, **runner_env(self.dir)}
        if group:
            env["GATEWAY_GATE_GROUP"] = group
        if shard is not None:
            env["GATEWAY_GATE_SHARD"] = shard
        if profile is not None:
            env["GATEWAY_GATE_PROFILE"] = profile
        # The stubs for OPENAPI_PYTHON and SDK_PYTHON are called by path.
        env["OPENAPI_PYTHON"] = str(self.dir / "bin/openapi-python")
        env["SDK_PYTHON"] = str(self.dir / "bin/sdk-python")
        result = subprocess.run(["sh", str(self.dir / "scripts/quality-gate-checks.sh"), mode], env=env,
                                capture_output=True, text=True, timeout=60, cwd=self.dir)
        self.stdout = result.stdout
        # The sections' clock (date +%s) and evidence records (gate_records.py),
        # are bookkeeping, not steps.
        calls = [self.normal(line) for line in self.log.read_text().splitlines() if line != "date +%s" and "scripts/gate_records.py" not in line]
        return result.returncode, Counter(calls), result.stderr

    def normal(self, line):
        line = line.replace(str(self.dir) + "/bin/", "")
        # The preamble's inline Python is one step, whatever its text.
        return "python3 -I -c" if line.startswith("python3 -I -c") else line

    def close(self):
        shutil.rmtree(self.dir, ignore_errors=True)


def partition_problems(text):
    tree = StubTree(text)
    try:
        status, whole, err = tree.run("release")
        if status:
            return [f"whole gate stub run failed: {err.strip()[-300:]}"]
        union = Counter()
        for group in script_groups(text):
            status, calls, err = tree.run("release", group)
            if status:
                return [f"group {group} stub run failed: {err.strip()[-300:]}"]
            union += calls - SHARED
            union += SHARED & calls if group == "checks" else Counter()
        problems = []
        for step, count in sorted((whole - union).items()):
            problems.append(f"in the whole gate but in no group: {step} (x{count})")
        for step, count in sorted((union - whole).items()):
            problems.append(f"in a group but not in the whole gate, or twice: {step} (x{count})")
        return problems
    finally:
        tree.close()


class GateGroups(unittest.TestCase):
    def test_groups_partition_the_release_gate(self):
        self.assertEqual(partition_problems(SCRIPT.read_text(encoding="utf-8")), [])

    def test_a_step_outside_every_group_is_caught(self):
        # Outside every group it runs once per group: the union counts it
        # five times against once in the whole gate.
        text = SCRIPT.read_text(encoding="utf-8") + "./scripts/new-check.sh\n"
        problems = partition_problems(text)
        self.assertTrue(any("new-check.sh" in p and "twice" in p for p in problems), problems)

    def test_a_step_only_in_split_mode_is_caught(self):
        text = SCRIPT.read_text(encoding="utf-8") + 'if ! in_group go; then python3 scripts/split-only.py; fi\n'
        problems = partition_problems(text)
        self.assertTrue(any("split-only.py" in p for p in problems), problems)

    def test_the_semgrep_scan_of_both_trees_runs_in_full_and_release_only(self):
        # Over the fast gate's time budget: full and release run it, in the
        # security group; the fast gate keeps only its offline test.
        step, test = "python3 scripts/semgrep-gate.py", "python3 scripts/test_semgrep_gate.py"
        tree = StubTree(SCRIPT.read_text(encoding="utf-8"))
        try:
            runs = {mode: tree.run(mode) for mode in ("fast", "full", "release")}
            runs["security"] = tree.run("release", "security")
            for name, (status, calls, err) in runs.items():
                self.assertEqual(status, 0, f"{name}: {err[-300:]}")
                # Its offline test needs the export, so the gate runs it only
                # where the export is (a private-only line of the gate).
                self.assertEqual(calls[test], 1 if (ROOT / "scripts/export-public.py").is_file() else 0, name)
                self.assertEqual(calls[step], 0 if name == "fast" else 1, name)
        finally:
            tree.close()

    def test_the_site_browser_specs_run_in_full_and_release_only(self):
        # Over the fast gate's time budget (about 5.7 minutes): full and
        # release run them in the browser group; plain fast never does.
        # Only the development repository's script has them.
        step = "npm --prefix web run test:docs-hosted"
        if step not in SCRIPT.read_text(encoding="utf-8"):
            self.skipTest("the site's browser specs are not in this tree's gate")
        tree = StubTree(SCRIPT.read_text(encoding="utf-8"))
        try:
            runs = {mode: tree.run(mode) for mode in ("fast", "full", "release")}
            runs["browser"] = tree.run("release", "browser")
            runs["checks"] = tree.run("release", "checks")
            for name, (status, calls, err) in runs.items():
                self.assertEqual(status, 0, f"{name}: {err[-300:]}")
                self.assertEqual(calls[step], 0 if name in ("fast", "checks") else 1, name)
        finally:
            tree.close()

    def test_groups_refused_outside_release(self):
        tree = StubTree(SCRIPT.read_text(encoding="utf-8"))
        try:
            for mode in ("fast", "full"):
                status, calls, _ = tree.run(mode, "go")
                self.assertEqual(status, 2)
                self.assertEqual(calls, Counter())
            status, _, _ = tree.run("release", "unknown")
            self.assertEqual(status, 2)
        finally:
            tree.close()

    def test_a_shard_changes_only_the_sharded_command(self):
        # With GATEWAY_GATE_SHARD=K/N a sharded group runs the same
        # steps; only its test runner gets the shard selector. The runners'
        # own shards cover their plans (Playwright's --shard;
        # test_go_test_shards.py for the Go rounds).
        tree = StubTree(SCRIPT.read_text(encoding="utf-8"))
        # The browser group runs two Playwright suites: the console's and,
        # in the development repository, the site's.
        runners = {"browser": ["npm --prefix web run test:browser"]
                   + (["npm --prefix web run test:docs-hosted"] if "test:docs-hosted" in SCRIPT.read_text(encoding="utf-8") else []),
                   "go": ["python3 scripts/go-test-shards.py --deny-network --count=1 --timeout=60m"],
                   "go-race": ["python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout=60m"]}
        suffix = {"browser": " -- --shard=2/3", "go": " --shard 2/3", "go-race": " --shard 2/3"}
        try:
            for group, group_runners in runners.items():
                with self.subTest(group=group):
                    status, plain, err = tree.run("release", group)
                    self.assertEqual(status, 0, err)
                    status, sharded, err = tree.run("release", group, "2/3")
                    self.assertEqual(status, 0, err)
                    expected = plain.copy()
                    for runner in group_runners:
                        self.assertEqual(plain[runner], 1, runner)
                        del expected[runner]
                        expected[runner + suffix[group]] = 1
                    self.assertEqual(sharded, expected)
            for group, shard in (("checks", "1/2"), ("security", "1/2"), ("go", "3/2"), ("go", "0/2"),
                                 ("go", "1"), ("browser", "a/b"), ("go", "1/2 --run=x"), (None, "1/2")):
                with self.subTest(group=group, shard=shard):
                    status, calls, _ = tree.run("release", group, shard)
                    self.assertEqual(status, 2)
                    self.assertEqual(calls, Counter())
        finally:
            tree.close()

    def test_workflow_runs_every_group_through_the_release_gate(self):
        if not WORKFLOW.is_file():
            self.skipTest("the repository-root workflow is not in this checkout")
        text = WORKFLOW.read_text(encoding="utf-8")
        jobs = re.findall(r'^          - \{group: ([a-z-]+), shard: ("?)([0-9/]*)\2,', text, re.M)
        self.assertEqual(sorted({group for group, _, _ in jobs}), sorted(script_groups()))
        shards = {}
        for group, _, shard in jobs:
            shards.setdefault(group, []).append(shard)
        for group, listed in shards.items():
            with self.subTest(group=group):
                if listed == [""]:
                    continue
                count = int(listed[0].split("/")[1])
                # Every K of one N, each once: no shard dropped or repeated.
                self.assertEqual(sorted(listed), sorted(f"{k}/{count}" for k in range(1, count + 1)))
                self.assertIn(group, ("browser", "go", "go-race"))
        self.assertIn("GATEWAY_GATE_GROUP: ${{ matrix.group }}", text)
        self.assertIn("GATEWAY_GATE_SHARD: ${{ matrix.shard }}", text)
        self.assertRegex(text, r"(?m)^\s+scripts/quality-gate\.sh release$")


# The development repository's split of the release gate: the public
# CI runs the sections marked public_ci on the exported commit, in its
# release jobs (scripts/quality-gate.sh public-release), and the release-local
# profile runs everything else here. Neither the profile nor the export's
# manifest is in the public tree.
PUBLIC_WORKFLOW = ROOT / "scripts/public-export/ci.yml"
IN_PRIVATE_TREE = (ROOT / "scripts/export-public.py").is_file()
PUBLIC_CI = re.compile(r"public_ci && section '([^']+)'")


def evidence_module():
    spec = importlib.util.spec_from_file_location("release_evidence", ROOT / "scripts/release-evidence.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def release_split_problems(text, workflow_text):
    """What the release gate (the private profile, every group) runs that
    neither the release-local profile here nor the public CI's release jobs
    run: each of the CI's groups once in the public profile (its shards
    together run the group's steps, test_a_shard_changes_only_the_sharded_command),
    each group once in release-local."""
    ci_groups = sorted({group for group, _shard in evidence_module().release_matrix(workflow_text)})
    tree = StubTree(text)
    try:
        status, whole, err = tree.run("release")
        if status:
            return [f"whole gate stub run failed: {err.strip()[-300:]}"]
        covered = Counter()
        for group in script_groups(text):
            status, calls, err = tree.run("release", group, profile="release-local")
            if status:
                return [f"release-local {group} stub run failed: {err.strip()[-300:]}"]
            covered += calls
        for group in ci_groups:
            status, calls, err = tree.run("release", group, profile="public")
            if status:
                return [f"public-release {group} stub run failed: {err.strip()[-300:]}"]
            covered += calls
        return [f"in the release gate but run neither here nor by the public CI: {step}"
                for step in sorted(whole - covered)]
    finally:
        tree.close()


@unittest.skipUnless(IN_PRIVATE_TREE, "the development repository's release split")
class ReleaseSplit(unittest.TestCase):
    """A release runs the whole gate: the public CI's release jobs on the
    exported commit, the release-local profile here on the commit it was
    exported from. Nothing falls between the two."""

    def test_the_two_parts_cover_the_release_gate(self):
        self.assertEqual(release_split_problems(SCRIPT.read_text(encoding="utf-8"),
                                                PUBLIC_WORKFLOW.read_text(encoding="utf-8")), [])

    def test_a_group_dropped_from_the_public_ci_is_caught(self):
        workflow = PUBLIC_WORKFLOW.read_text(encoding="utf-8")
        planted = re.sub(r"\n +- \{group: go-race, [^\n]*", "", workflow)
        self.assertNotEqual(planted, workflow)
        problems = release_split_problems(SCRIPT.read_text(encoding="utf-8"), planted)
        self.assertTrue(any("--race" in p for p in problems), problems)

    def test_a_private_section_marked_public_ci_is_caught(self):
        # The public tree has no site specs: marked public_ci, they would run
        # nowhere.
        text = SCRIPT.read_text(encoding="utf-8")
        planted = text.replace("in_group browser && private_tree && section 'site browser specs'",
                               "in_group browser && private_tree && public_ci && section 'site browser specs'", 1)
        self.assertNotEqual(planted, text)
        problems = release_split_problems(planted, PUBLIC_WORKFLOW.read_text(encoding="utf-8"))
        self.assertTrue(any("test:docs-hosted" in p for p in problems), problems)

    def test_release_local_skips_exactly_the_public_ci_sections(self):
        text = SCRIPT.read_text(encoding="utf-8")
        marked = PUBLIC_CI.findall(text)
        self.assertIn("Go race round", marked)
        self.assertIn("browser suite", marked)
        self.assertIn("dynamic scan", marked)
        tree = StubTree(text)
        try:
            status, calls, err = tree.run("release", profile="release-local")
            self.assertEqual(status, 0, err)
            skipped = re.findall(r"^  [a-z-]+: (.+) \(the public CI's release groups run it", tree.stdout, re.M)
            self.assertEqual(sorted(skipped), sorted(marked))
            # In place of the Go rounds: the Go tests the export changes.
            self.assertEqual(calls["python3 scripts/release_local_go.py run"], 1)
            self.assertNotIn("python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout=60m", calls)
            # The private steps stay: the site specs, the export, Semgrep.
            for step in ("npm --prefix web run test:docs-hosted", "python3 scripts/semgrep-gate.py"):
                self.assertEqual(calls[step], 1, step)
            # The whole private profile's Go round already runs them.
            status, whole, err = tree.run("release")
            self.assertEqual(status, 0, err)
            self.assertEqual(whole["python3 scripts/release_local_go.py run"], 0)
        finally:
            tree.close()

    def test_release_local_belongs_to_the_release_gate(self):
        tree = StubTree(SCRIPT.read_text(encoding="utf-8"))
        try:
            for mode in ("fast", "full"):
                status, calls, err = tree.run(mode, profile="release-local")
                self.assertEqual(status, 2, err)
                self.assertIn("profile of the release gate", err)
                self.assertEqual(calls, Counter())
        finally:
            tree.close()

    def test_a_mark_belongs_to_the_section_that_follows(self):
        """public_ci only sets a mark section() reads and clears: called
        anywhere but right before section in a condition, it would hand its
        mark to some later section."""
        for number, line in enumerate(SCRIPT.read_text(encoding="utf-8").splitlines(), 1):
            if "public_ci" in line and not line.lstrip().startswith("#") and "gate_public_ci" not in line \
                    and line.strip() != "public_ci() {":
                with self.subTest(line=number):
                    self.assertRegex(line, r"&& public_ci && section '")


# What the export leaves out of the trees the public_ci sections read (Go,
# the console, the clients, the deployment files, the contract, the
# configuration), each with the reason none of those sections needs it.
NOT_EXPORTED = (
    ("**_docs_test.go", "read the documentation; scripts/release_local_go.py runs them here"),
    ("web/tests/*.docs.test.mjs", "console unit tests reading the documentation; that section runs here"),
    ("web/tests/docs-site/**", "the site's browser specs, a private section"),
    ("web/playwright.docs.config.mjs", "the site's browser specs, a private section"),
    ("web/tests/video/**", "the presentation video's tooling, in no gate"),
    ("web/scripts/export-brand-mark.mjs", "the brand assets' tooling, in no gate"),
    ("clients/python/tests/test_*_docs.py", "a client test reading the documentation; that section runs here"),
    ("deploy/validation/**", "the qualification campaigns; the fixtures read only deploy/validation/test-services"),
)
# Exported files the export rewrites (a private-only block) under those trees.
REWRITTEN = (
    ("**/AGENTS.md", "area guides: no public_ci section reads them, and the Go tests that read a "
                     "file are scripts/release_local_go.py's"),
)
INPUT_ROOTS = ("api/", "cmd/", "clients/", "config/", "deploy/", "ee/", "extensions/", "internal/", "release/", "web/")


def public_ci_input_problems(paths, exported, private_blocks):
    """Inputs of the public_ci sections the public tree does not hold as
    they are here: a file left out without one of the reasons above, or an
    exported one the export rewrites (a private-only block)."""
    export = export_module()
    allowed = [export.glob_regex(glob) for glob, _reason in NOT_EXPORTED]
    rewritable = [export.glob_regex(glob) for glob, _reason in REWRITTEN]
    problems = []
    for path in paths:
        # Go files of the root module (a nested module, such as a benchmark
        # kit's, is in no Go round), and everything under the input trees.
        if not (path.startswith(INPUT_ROOTS) or path in ("go.mod", "go.sum")
                or (path.endswith(".go") and not any(path.startswith(m) for m in nested_modules(paths)))):
            continue
        if path not in exported:
            if not any(rx.match(path) for rx in allowed):
                problems.append(f"left out of the export, read by a public_ci section: {path}")
        elif path in private_blocks and not any(rx.match(path) for rx in rewritable):
            problems.append(f"rewritten by the export (a private-only block): {path}")
    return problems


IMPORT = re.compile(r"^\s*(?:import ([A-Za-z_][\w, ]*)|from ([A-Za-z_]\w*) import )", re.M)
SOURCED = re.compile(r"^\s*(?:\.|source)\s+\"?(?:\$\{?\w+\}?/)*([\w./-]+\.sh)\"?", re.M)


def script_closure(scripts, root=ROOT):
    """The scripts and, transitively, the repository scripts they load: a
    Python import (import x, import x, y, from x import ...) of a module in
    scripts/, and a shell script sourced with . or source."""
    pending, seen = list(scripts), set()
    while pending:
        script = pending.pop()
        if script in seen or not (root / script).is_file():
            continue
        seen.add(script)
        source = (root / script).read_text(encoding="utf-8")
        if script.endswith(".py"):
            for plain, origin in IMPORT.findall(source):
                for module in ([m.strip() for m in plain.split(",")] if plain else [origin]):
                    candidate = f"scripts/{module.split(' ')[0]}.py"
                    if (root / candidate).is_file():
                        pending.append(candidate)
        else:
            # Sourced, or run by path: every script a shell script names.
            names = SOURCED.findall(source) + re.findall(r"scripts/[\w.-]+\.(?:py|sh)", source)
            for name in names:
                candidate = name if name.startswith("scripts/") else f"scripts/{Path(name).name}"
                if (root / candidate).is_file():
                    pending.append(candidate)
    return seen


def gate_records_module():
    if str(ROOT / "scripts") not in sys.path:
        sys.path.insert(0, str(ROOT / "scripts"))
    spec = importlib.util.spec_from_file_location("gate_records", ROOT / "scripts/gate_records.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def nested_modules(paths):
    return tuple(p[: -len("go.mod")] for p in paths if p.endswith("/go.mod"))


def export_module():
    spec = importlib.util.spec_from_file_location("export_public", ROOT / "scripts/export-public.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@unittest.skipUnless(IN_PRIVATE_TREE, "the export's manifest")
class PublicCiInputs(unittest.TestCase):
    """A section marked public_ci runs only on the exported commit, so its
    inputs there must be the ones here."""

    def tree(self):
        export = export_module()
        paths = subprocess.run(["git", "ls-files"], cwd=ROOT, capture_output=True, text=True, check=True).stdout.split()
        manifest = export.parse_manifest((ROOT / "scripts/public-export/manifest.txt").read_text(encoding="utf-8"))
        exported = set(export.select(paths, manifest).values())
        blocks = set(subprocess.run(["git", "grep", "-l", "private-only" + ":begin"], cwd=ROOT,
                                    capture_output=True, text=True).stdout.split())
        return paths, exported, blocks

    def test_the_public_tree_holds_their_inputs_unchanged(self):
        self.assertEqual(public_ci_input_problems(*self.tree()), [])

    def test_a_go_file_left_out_or_rewritten_is_caught(self):
        paths, exported, blocks = self.tree()
        planted = sorted(paths) + ["internal/gateway/secret_private.go"]
        self.assertEqual(public_ci_input_problems(planted, exported, blocks),
                         ["left out of the export, read by a public_ci section: internal/gateway/secret_private.go"])
        rewritten = next(p for p in sorted(exported) if p.startswith("internal/") and p.endswith(".go"))
        self.assertEqual(public_ci_input_problems(paths, exported, blocks | {rewritten}),
                         [f"rewritten by the export (a private-only block): {rewritten}"])

    def test_the_closure_follows_every_way_a_script_loads_another(self):
        scratch = Path(tempfile.mkdtemp(prefix="closure-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        (scratch / "scripts").mkdir()
        files = {"a.py": "import b, c\nfrom d import x\nimport os\n", "b.py": "", "c.py": "", "d.py": "",
                 "run.sh": '. "$root/scripts/lib.sh"\nsource scripts/other.sh\npython3 scripts/tool.py\n',
                 "lib.sh": "", "other.sh": "", "tool.py": ""}
        for name, text in files.items():
            (scratch / "scripts" / name).write_text(text, encoding="utf-8")
        self.assertEqual(script_closure({"scripts/a.py", "scripts/run.sh"}, root=scratch),
                         {f"scripts/{n}" for n in files})

    def test_the_scripts_they_run_are_exported_unchanged(self):
        """The scripts a public_ci section's body names, and the ones those
        import, are in the public tree without a private-only block."""
        text = SCRIPT.read_text(encoding="utf-8")
        _paths, exported, blocks = self.tree()
        scripts = set()
        for name in PUBLIC_CI.findall(text):
            body = text.split(f"section '{name}'", 1)[1].split("\nfi\n", 1)[0]
            scripts |= set(re.findall(r"scripts/[A-Za-z0-9_.-]+\.(?:py|sh)", body))
            # What a section runs through another tool (the browser suite's
            # console preview, through npm): the gate records' extra inputs.
            scripts |= {p for p in gate_records_module().EXTRA.get(name, {}).get("paths", []) if p.startswith("scripts/")}
        scripts = script_closure(scripts)
        self.assertIn("scripts/with-console-preview.py", scripts)
        self.assertIn("scripts/go-test-shards.py", scripts)
        self.assertIn("scripts/deny_network.py", scripts)
        for script in sorted(scripts):
            with self.subTest(script=script):
                self.assertIn(script, exported)
                self.assertNotIn(script, blocks)


if __name__ == "__main__":
    unittest.main()
