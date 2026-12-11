#!/usr/bin/env python3
"""The public profile of the gate, the only one a workflow runs, is the whole gate.

scripts/quality-gate.sh public runs scripts/quality-gate-checks.sh with
GATEWAY_GATE_PROFILE=public. The test runs a copy of the checks script in a
scratch tree where every command only logs its arguments, once per profile,
and proves that every script the public run names exists in this tree, and
that no command runs only in a profile no workflow runs (the profiles are
read from the workflows' own scripts/quality-gate.sh lines): a section kept
to such a profile runs nowhere while CI stays green, as about twenty did
after the code moved to one repository. It also proves the split by
stage CI uses (GATEWAY_GATE_STAGES): the stages' runs add up to exactly the
whole gate, each step in one stage, and the public workflow has a job for
every stage that has a step, and a job for every shard of a sharded stage
(GATEWAY_GATE_SHARD). It holds the workflow's cache rules (restored only on a
pull request but the pinned security tools, saved only by a push to main
whose job passed, the setup actions' own caches off), runs the required
job's verdict step, which fails on any result but success, and proves that
what the public release gate leaves to the same run's other jobs is what
those jobs run. Offline; nothing real runs.
"""
from collections import Counter
import functools
import importlib.util
import os
import re
import shutil
import subprocess
import tempfile
import textwrap
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/quality-gate-checks.sh"
# The private repository: these tests read what the public export leaves out
# (the export itself, the documentation site, the isolated runner's launcher).
IN_PRIVATE_TREE = (ROOT / "scripts/export-public.py").is_file()
COMMANDS = ("python3", "node", "npm", "go", "gofmt", "kubectl", "git", "date")
# The sections that ran in no job while they were kept to the profile no
# workflow runs: one command of each, which the public fast gate now runs.
REVIVED = ("python3 scripts/verify-docs.py", "python3 scripts/check-paragraph-length.py", "python3 scripts/design-tokens.py check",
           "python3 scripts/render-performance.py --check", "python3 scripts/render-feature-flags.py --check",
           "python3 scripts/check-docs-coverage.py", "python3 scripts/check-config-parity.py",
           "python3 scripts/check-feature-flags.py", "python3 scripts/check-release-content.py --release-gate",
           "python3 scripts/check-security-proofs.py", "python3 scripts/check-dependency-health.py",
           "python3 scripts/check-sleep-budget-growth.py", "python3 scripts/test_gate_groups.py",
           "python3 scripts/test_host_isolation.py", "python3 scripts/test_ci_local.py",
           "python3 scripts/test_check_sleep_budget_growth.py", "python3 scripts/test_check_release_content.py",
           "python3 scripts/test_design_tokens.py", "python3 scripts/test_verify_docs.py",
           "python3 scripts/test_terraform_local.py", "node --test site/test/*.test.ts",
           "npm --prefix docs-site run build", "npm --prefix site/landing run build",
           "python3 scripts/check-benchmark-site.py")


STAGES = ("static", "unit", "go", "postgres", "browser-export")
# What the release gate requires of its runner (scripts/with-test-services.py
# provides the endpoints; the stubs never connect).
RELEASE_ENV = (("GATEWAY_TEST_DATABASE_URL", "postgres://stub"), ("GATEWAY_TEST_REDIS_URL", "redis://stub"),
               ("GATEWAY_TEST_MEMCACHED_ADDRESS", "stub:11211"), ("SECURITY_PUBLICATION", "stub"))
# What every stage's job runs before its own steps: the console build the
# Go packages embed (its dependencies are installed by the workflow).
SETUP = ("npm --prefix web run build",)
# The public repository's workflow: mapped from here in the development
# repository, the workflow itself in the public one.
WORKFLOW = next(path for path in (ROOT / "scripts/public-export/ci.yml", ROOT / ".github/workflows/ci.yml") if path.is_file())


@functools.lru_cache(maxsize=None)
def run(profile, stages=None, mode="fast", owed=None, result_wanted=False, marker=True, shard=None, extra=(), failing=(), slow=(),
        script_text=None, with_cwd=False):
    tmp = Path(tempfile.mkdtemp(prefix="public-gate-"))
    try:
        (tmp / "scripts").mkdir()
        (tmp / "bin").mkdir()
        (tmp / "clients/go").mkdir(parents=True)
        (tmp / "web/node_modules").mkdir(parents=True)
        (tmp / "docs-site/node_modules").mkdir(parents=True)
        log = tmp / "calls.log"
        log.write_text("")
        text = SCRIPT.read_text(encoding="utf-8") if script_text is None else script_text
        (tmp / "scripts/quality-gate-checks.sh").write_text(text, encoding="utf-8")
        stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $(printf "%s" "$*" | tr "\\n" " ")" >> "{}"\n'.format(log)
        if with_cwd:
            # Each command with the directory it runs in: the same argv in
            # another directory (go vet ./... of a client) is another check.
            stub = stub.replace('"$(basename "$0") ', '"[$PWD] $(basename "$0") ')
        if owed:
            # The command that holds this text answers "passed, cleanup
            # owed", with the marker the runner writes for it.
            stub += ('case "$*" in *{}*) [ -z "$STUB_NO_MARKER" ] && [ -n "$GATEWAY_TEST_CLEANUP_OWED_FILE" ] && '
                     ': > "$GATEWAY_TEST_CLEANUP_OWED_FILE"; exit 75 ;; esac\n').format(owed)
        # The records step: its stand-in writes what the run may reuse and
        # defer (RECORDS_REUSABLE, RECORDS_DEFERRABLE), as gate_records.py
        # prepare does.
        stub += ('case "$*" in *"gate_records.py prepare"*) s=$(printf "%s\\n" "$@" | sed -n "/^--state$/{n;p;}"); '
                 'printf "%s" "$RECORDS_REUSABLE" > "$s/reusable"; printf "%s" "$RECORDS_DEFERRABLE" > "$s/deferrable" ;; esac\n')
        for pattern in slow:
            # The command whose arguments hold this text takes a while, says
            # so on its output and logs its end.
            stub += ('case "$*" in *"{0}"*) echo "slow output of {0}"; sleep 2; '
                     'printf "%s\\n" "done {0}" >> "{1}" ;; esac\n').format(pattern, log)
        for pattern in failing:
            # The command whose arguments hold this text fails, after logging.
            stub += 'case "$*" in *"{}"*) exit 1 ;; esac\n'.format(pattern)
        for name in set(re.findall(r"scripts/([A-Za-z0-9_.-]+\.sh)", text)) - {"quality-gate-checks.sh"}:
            path = tmp / "scripts" / name
            path.write_text(stub.replace('$(basename "$0")', "scripts/" + name), encoding="utf-8")
            path.chmod(0o755)
        for name in COMMANDS + ("openapi-python",):
            path = tmp / "bin" / name
            path.write_text(stub, encoding="utf-8")
            path.chmod(0o755)
        # The gate names uname and its harness by absolute path: this copy
        # points them at a Linux uname and a marker (the runner's view).
        (tmp / "harness-runner.sh").touch()
        (tmp / "stub-uname").write_text("#!/bin/sh\necho Linux\n")
        (tmp / "stub-uname").chmod(0o755)
        (tmp / "scripts/quality-gate-checks.sh").write_text(
            text.replace("/usr/bin/uname", str(tmp / "stub-uname")).replace("/harness/runner.sh", str(tmp / "harness-runner.sh")),
            encoding="utf-8")
        env = {"PATH": f"{tmp / 'bin'}:/usr/bin:/bin", "HOME": str(tmp), "GATEWAY_GATE_RUNNER": mode,
               "GATEWAY_GATE_PROFILE": profile, "OPENAPI_PYTHON": str(tmp / "bin/openapi-python"),
               # The isolated runner's marks (the gate refuses a host run).
               "CI_SANDBOX": "1"}
        if stages is not None:
            env["GATEWAY_GATE_STAGES"] = stages
        if shard is not None:
            env["GATEWAY_GATE_SHARD"] = shard
        env["STUB_NO_MARKER"] = "" if marker else "1"
        env.update(dict(extra))
        result = subprocess.run(["sh", str(tmp / "scripts/quality-gate-checks.sh"), mode], env=env,
                                capture_output=True, text=True, timeout=60)
        if failing or slow:
            calls = tuple(l for l in log.read_text().splitlines() if l and l != "date +%s" and "scripts/gate_records.py" not in l)
            return result, calls
        if owed or result_wanted:
            return result
        if result.returncode != 0:
            raise AssertionError(f"{profile} run failed ({result.returncode}): {result.stderr}")
        # The sections' clock (date +%s) and evidence records (gate_records.py),
        # are bookkeeping, not steps.
        return tuple(l.replace(str(tmp), "<tmp>") for l in log.read_text().splitlines() if l and l != "date +%s" and "scripts/gate_records.py" not in l)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


MATRIX_ENTRY = re.compile(r"^ +- \{job: ([a-z0-9-]+), stage: ([a-z-]+), shard: \"?([0-9/]*)\"?, cache: ([a-z0-9-]+), "
                          r"seed: (true|false), records: (true|false)\}$", re.M)


def matrix(text):
    """[(job, stage, shard, cache, seed, records)] of the stage jobs' matrix."""
    return MATRIX_ENTRY.findall(text.split("\n  stages:\n", 1)[1].split("\n    steps:\n", 1)[0])


def matrix_problems(text, stages):
    """What is wrong with the matrix for these stages (in order): a stage
    without a job, a job of no stage, a sharded stage missing a K/N or
    holding one twice, an unsharded stage in more than one job."""
    entries = matrix(text)
    problems = []
    if not entries:
        return ["no stage matrix"]
    if len({job for job, *_ in entries}) != len(entries):
        problems.append("two jobs with one name")
    order = []
    for _job, stage, *_ in entries:
        if stage not in order:
            order.append(stage)
    if order != list(stages):
        problems.append(f"stages {order}, expected {list(stages)}")
    for stage in order:
        shards = [shard for _job, s, shard, *_ in entries if s == stage]
        if shards == [""]:
            continue
        counts = {shard.split("/")[1] if "/" in shard else "" for shard in shards}
        if len(counts) != 1 or "" in counts:
            problems.append(f"{stage}: shards of different counts {shards}")
            continue
        count = int(counts.pop())
        if sorted(shards) != sorted(f"{k}/{count}" for k in range(1, count + 1)):
            problems.append(f"{stage}: shards {shards} are not 1/{count} to {count}/{count} once each")
    # Gate records only where a job runs whole sections: unsharded, or a
    # static half.
    for job, stage, shard, _cache, _seed, records in entries:
        if (records == "true") != (shard == "" or stage == "static"):
            problems.append(f"{job}: records {records} for a job that runs {'whole' if shard == '' or stage == 'static' else 'part of'} sections")
    return problems


ENTRY = ROOT / "scripts/quality-gate.sh"
WORKFLOWS = ROOT / ".github/workflows"


def entry_profiles():
    """{argument of scripts/quality-gate.sh: the profile it runs}, from the
    entry point's own case arms; an arm that sets none runs the checks
    script's default."""
    default = re.search(r'^profile="\$\{GATEWAY_GATE_PROFILE:-([a-z]+)\}"$', SCRIPT.read_text(encoding="utf-8"), re.M).group(1)
    body = ENTRY.read_text(encoding="utf-8").split('case "$mode" in\n', 1)[1].split("\nesac\n", 1)[0]
    profiles = {}
    for names, action in re.findall(r"^  ([a-z|-]+)\) (.*)$", body, re.M):
        chosen = re.search(r"GATEWAY_GATE_PROFILE=([a-z]+);", action)
        for name in names.split("|"):
            profiles[name] = chosen.group(1) if chosen else default
    return profiles


def workflow_profiles(texts=None):
    """The profiles the workflows' jobs run: every scripts/quality-gate.sh
    ARGUMENT of a line that is neither a comment nor a step's name, in
    every workflow."""
    if texts is None:
        texts = [path.read_text(encoding="utf-8") for path in sorted(WORKFLOWS.glob("*.yml"))]
    known, found = entry_profiles(), set()
    for text in texts:
        for line in text.splitlines():
            if line.lstrip().startswith(("#", "name:", "- name:")):
                continue
            for argument in re.findall(r"scripts/quality-gate\.sh ([a-z-]+)", line):
                found.add(known[argument])
    return found


def script_profiles(text=None):
    """The profiles the checks script accepts."""
    text = SCRIPT.read_text(encoding="utf-8") if text is None else text
    return set(re.search(r'^case "\$profile" in\n  ([a-z| ]+)\) ;;$', text, re.M).group(1).replace("|", " ").split())


def every_group(text):
    """The script as if the public release gate ran every group and left
    nothing to the other jobs."""
    groups = re.search(r"^  all \| ([a-z| -]+)\) ;;$", text, re.M).group(1).replace("|", " ").split()
    listed = re.search(r'^public_release_groups="[a-z -]+"$', text, re.M).group(0)
    covered = '  [ "$profile" = public ] && [ "$mode" = release ] || return 1\n'
    assert text.count(covered) == 1
    return text.replace(listed, 'public_release_groups="' + " ".join(groups) + '"', 1).replace(covered, "  return 1\n", 1)


def unrun_profile_problems(script_text=None, workflow_texts=None):
    """Each command the fast or the release gate runs only in a profile no
    workflow job runs. What a run profile's release gate leaves to the same
    CI run's other jobs is not this test's (left_out_problems): the
    comparison is with that profile running every group."""
    text = SCRIPT.read_text(encoding="utf-8") if script_text is None else script_text
    ran = workflow_profiles(workflow_texts)
    by_ci = set()
    for profile in sorted(ran & script_profiles(text)):
        by_ci |= set(run(profile, script_text=text, with_cwd=True))
        if profile == "public":
            by_ci |= set(run(profile, mode="release", extra=RELEASE_ENV, script_text=every_group(text), with_cwd=True))
        else:
            by_ci |= set(run(profile, mode="release", extra=RELEASE_ENV, script_text=text, with_cwd=True))
    problems = []
    for profile in sorted(script_profiles(text) - ran):
        for mode in ("fast", "release"):
            calls = run(profile, mode=mode, extra=RELEASE_ENV if mode == "release" else (), script_text=text, with_cwd=True)
            problems += [f"only the {profile} profile's {mode} gate runs it, and no workflow runs that profile: {command}"
                         for command in sorted(set(calls) - by_ci)]
    return problems


class PublicProfile(unittest.TestCase):
    def test_the_public_run_holds_the_sections_once_kept_to_another_profile(self):
        calls = run("public")
        self.assertEqual([c for c in REVIVED if c not in calls], [])
        self.assertTrue(any("check-public-tree.py" in c for c in calls))
        self.assertTrue(any("go-test-shards.py" in c for c in calls))
        # The private lists are secrets of a job of their own (ci.yml,
        # private-lists): the gate, which has no list, does not run them.
        # The test of the names check reads the list too, and requires it
        # under CI.
        self.assertEqual([c for c in calls if "check-private-data.py" in c or "check-neutral-names.py" in c
                          or "test_check_neutral_names.py" in c], [])
        lists = job_block(WORKFLOW.read_text(encoding="utf-8"), "private-lists")
        self.assertIn("python3 scripts/check-private-data.py --require-list", lists)
        self.assertIn("python3 scripts/check-neutral-names.py --require-list", lists)
        self.assertIn("python3 scripts/test_check_neutral_names.py", lists)

    def test_every_script_it_runs_is_in_this_tree(self):
        for call in run("public"):
            for script in re.findall(r"(?:^|\s)(scripts/[A-Za-z0-9_.-]+)", call):
                with self.subTest(script=script):
                    self.assertTrue((ROOT / script).is_file(), script)

    def test_no_command_runs_only_in_a_profile_no_workflow_runs(self):
        self.assertEqual(workflow_profiles(), {"public"})
        self.assertEqual(script_profiles(), {"private", "public"})
        self.assertEqual(unrun_profile_problems(), [])

    def test_a_section_or_a_block_kept_to_an_unrun_profile_is_caught(self):
        text = SCRIPT.read_text(encoding="utf-8")
        section = "if in_group checks && section 'documentation checks' always; then"
        block = "python3 scripts/check-sleep-budget-growth.py\n"
        for planted, lost in ((text.replace(section, 'if in_group checks && [ "$profile" != public ] && ' + section[len("if in_group checks && "):], 1),
                               "python3 scripts/verify-docs.py"),
                              (text.replace(block, 'if [ "$profile" != public ]; then\n' + block + "fi\n", 1),
                               "python3 scripts/check-sleep-budget-growth.py"),
                              # Only the release mode of the unrun profile.
                              (text.replace("python3 scripts/check-security-proofs.py\n",
                                            'python3 scripts/check-security-proofs.py\n[ "$profile$mode" != privaterelease ] || python3 scripts/planted-check.py\n', 1),
                               "python3 scripts/planted-check.py")):
            with self.subTest(lost=lost):
                self.assertNotEqual(planted, text)
                problems = unrun_profile_problems(planted)
                self.assertTrue(any(lost in p and "private" in p for p in problems), problems)

    def test_a_profile_a_workflow_runs_is_not_reported(self):
        # The same planted block passes once a workflow job runs that
        # profile: scripts/quality-gate.sh release is the private one.
        text = SCRIPT.read_text(encoding="utf-8")
        block = "python3 scripts/check-sleep-budget-growth.py\n"
        planted = text.replace(block, 'if [ "$profile" != public ]; then\n' + block + "fi\n", 1)
        workflow = "        run: scripts/quality-gate.sh release\n"
        self.assertEqual(workflow_profiles([workflow]), {"private"})
        self.assertEqual([p for p in unrun_profile_problems(planted, [workflow]) if "check-sleep-budget-growth.py" in p], [])
        # A comment or a step's name that names the entry point runs nothing.
        self.assertEqual(workflow_profiles(["# scripts/quality-gate.sh release\n",
                                            "      - name: scripts/quality-gate.sh release (one group)\n"]), set())

    def test_public_profile_is_fast_or_release_only(self):
        linux = Path(tempfile.mkdtemp(prefix="uname-"))
        self.addCleanup(shutil.rmtree, linux, ignore_errors=True)
        (linux / "uname").write_text("#!/bin/sh\necho Linux\n")
        (linux / "uname").chmod(0o755)
        (linux / "marker").touch()
        copy = linux / "quality-gate-checks.sh"
        copy.write_text(SCRIPT.read_text(encoding="utf-8").replace("/usr/bin/uname", str(linux / "uname"))
                        .replace("/harness/runner.sh", str(linux / "marker")), encoding="utf-8")
        env = {"PATH": os.environ["PATH"], "GATEWAY_GATE_RUNNER": "full", "GATEWAY_GATE_PROFILE": "public",
               "GATEWAY_TEST_DATABASE_URL": "postgres://stub", "CI_SANDBOX": "1"}
        result = subprocess.run(["sh", str(copy), "full"], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 2)
        self.assertIn("profile of the fast and release gates", result.stderr)
        calls = run("public", mode="release", extra=RELEASE_ENV)
        self.assertTrue(any("go-test-shards.py --deny-network --race" in c for c in calls))


GO_COMMAND = re.compile(r"\bgo (?:run|vet|build|test)\b((?:\s+-[A-Za-z][\w=.-]*)*)((?:\s+\./[\w./-]+)+)")


def go_before_the_console_build(text):
    """[(line, packages)] of every go command the checks script runs before
    its console build section."""
    head = text.split("section 'console build'", 1)[0]
    found = []
    for line in head.splitlines():
        if line.lstrip().startswith("#"):
            continue
        for match in GO_COMMAND.finditer(line):
            found.append((line.strip(), match.group(2).split()))
    return found


def needing_the_console_build(text):
    """The go commands before the console build that need it: their packages
    reach the package that embeds the build (web/dist), or they type-check
    the gateway, which does. On a fresh checkout they fail, while a
    workstation with a build left behind passes."""
    embedding = "github.com/m7gtw/gateway/web"
    wrong = []
    for line, packages in go_before_the_console_build(text):
        listed = subprocess.run(["go", "list", "-e", "-deps", "-f", "{{.ImportPath}}", *packages], cwd=ROOT,
                                capture_output=True, text=True, env=dict(os.environ, GOFLAGS="-mod=mod"), timeout=120)
        # A tool that type-checks the tree (go/types) compiles the gateway
        # at run time, which no import of its own shows.
        if {embedding, "go/types"} & set(listed.stdout.split()):
            wrong.append(line)
    return wrong


class Ordering(unittest.TestCase):
    """A check that compiles the gateway cannot run before the console build:
    the gateway embeds it. A workstation always has an earlier build, so the
    mistake shows only on a fresh checkout, a CI round later."""

    def test_no_go_command_before_the_console_build_needs_it(self):
        text = SCRIPT.read_text(encoding="utf-8")
        self.assertGreater(len(go_before_the_console_build(text)), 3)
        self.assertEqual(needing_the_console_build(text), [],
                         "move the check into a section after 'console build' (it compiles a package that embeds web/dist)")

    def test_a_planted_check_ahead_of_the_build_is_found(self):
        text = SCRIPT.read_text(encoding="utf-8")
        planted = text.replace("go run ./cmd/loggingcheck\n", "go run ./cmd/loggingcheck\ngo run ./cmd/timeoutcheck\n", 1)
        self.assertNotEqual(planted, text)
        self.assertEqual(needing_the_console_build(planted), ["go run ./cmd/timeoutcheck"])


class OwedCleanup(unittest.TestCase):
    """The PostgreSQL tests passed and only the teardown of their services
    failed: the section is recorded as passed (a rerun reuses it), the gate
    fails for the cleanup alone, and the next run finishes the cleanup
    before anything else."""

    def test_a_pass_with_the_cleanup_owed_is_recorded_as_a_pass(self):
        result = run("public", owed="gateway-postgres-tests.py")
        self.assertEqual(result.returncode, 1)
        self.assertIn("gate: PostgreSQL and analytics store passed in", result.stdout)
        self.assertIn("FAILED on the cleanup of the test services only", result.stderr)
        # Not reported as a failed section.
        self.assertNotIn("gate: FAILED in stage postgres", result.stderr)

    def test_exit_75_without_the_runners_marker_is_a_failed_section(self):
        """A test command that exits 75 by itself is not a pass."""
        result = run("public", owed="gateway-postgres-tests.py", marker=False)
        self.assertEqual(result.returncode, 75)
        self.assertNotIn("gate: PostgreSQL and analytics store passed in", result.stdout)
        self.assertIn("gate: FAILED in stage postgres, section PostgreSQL and analytics store", result.stderr)

    def test_a_failed_test_run_is_a_failed_section(self):
        result, _calls = run("public", failing=("gateway-postgres-tests.py",))
        self.assertEqual(result.returncode, 1)
        self.assertIn("gate: FAILED in stage postgres, section PostgreSQL and analytics store", result.stderr)
        self.assertNotIn("gate: PostgreSQL and analytics store passed in", result.stdout)

    def test_an_owed_cleanup_is_finished_before_the_first_stage(self):
        text = SCRIPT.read_text(encoding="utf-8")
        self.assertLess(text.index("--retry-pending-cleanups"), text.index("\nstage static\n"))
        result = run("public", owed="--retry-pending-cleanups")
        self.assertEqual(result.returncode, 1)
        self.assertIn("a cleanup owed by an earlier run still fails", result.stderr)
        self.assertNotIn("gate stage static", result.stdout)


class StaticListsEveryFailure(unittest.TestCase):
    """The static stage runs every selected section and lists every failure
    in one run; every later stage stops at its first failure, and
    the console's dependencies and build, which later sections read, stop
    the gate at once."""

    def test_two_static_failures_are_both_listed_and_the_stage_runs_to_its_end(self):
        result, calls = run("public", failing=("check-product-name.py", "format:check"))
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("gate: FAILED in stage static, section whole-tree invariants", result.stderr)
        self.assertIn("gate: FAILED in stage static, section console format", result.stderr)
        self.assertIn("gate: FAILED in stage static: 2 section(s) failed; every other selected section of the stage ran:"
                      "\n  whole-tree invariants\n  console format", result.stderr)
        text = "\n".join(calls)
        # The whole-tree invariants stopped at their own failing command...
        self.assertNotIn("check-engine-names.py", text)
        # ...and every later section of the stage ran, the build included.
        for later in ("cmd/loggingcheck", "npm --prefix web run build", "cmd/timeoutcheck", "dead-code.sh",
                      "deprecated-api.py"):
            self.assertIn(later, text)
        # The stage failed at its end: no unit test ran.
        self.assertNotIn("gate stage unit", result.stdout)
        self.assertNotIn("test_test_services.py", text)
        self.assertIn("gate: selection map passed in", result.stdout)

    def test_a_unit_failure_stops_at_once(self):
        result, calls = run("public", failing=("test_test_services.py",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("gate: FAILED in stage unit, section gate runner and fixtures", result.stderr)
        self.assertNotIn("static stage runs its other sections", result.stderr)
        self.assertNotIn("test_go_test_shards.py", "\n".join(calls))
        self.assertNotIn("test_gate_select.py", "\n".join(calls))

    def test_a_failed_console_build_stops_the_gate_and_names_the_earlier_failures(self):
        result, calls = run("public", failing=("check-product-name.py", "web run build"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("gate: FAILED in stage static, section console build", result.stderr)
        self.assertIn("gate: FAILED in stage static: 1 section(s) failed; every other selected section of the stage ran:"
                      "\n  whole-tree invariants", result.stderr)
        self.assertNotIn("cmd/timeoutcheck", "\n".join(calls))

    def test_every_static_section_but_the_producers_goes_on_after_a_failure(self):
        """A new static section that forgets the wrapper would stop the stage
        again; the console's dependencies and build must not have it."""
        text = SCRIPT.read_text(encoding="utf-8")
        static = text.split("\nstage static\n", 1)[1].split("\nstage unit\n", 1)[0]
        import gate_records
        for name, _areas, body in gate_records.sections("stage static\n" + static):
            with self.subTest(section=name):
                wrapped = body.lstrip("\n").startswith("gate_try; (set -e\n") and "\n); gate_tried $?\nfi" in body
                self.assertEqual(wrapped, name not in ("console dependencies", "console build"), body[:200])


class PostgresBesideTheBrowserStage(unittest.TestCase):
    """The PostgreSQL section runs in the background beside the
    browser-export stage; its lines carry a prefix, the gate waits for
    it, and a failure on either side fails the gate with both results."""

    @unittest.skipUnless(IN_PRIVATE_TREE, "private repository only: the public fast gate has no browser-export step")
    def test_the_browser_export_stage_runs_while_the_postgresql_section_does(self):
        result, calls = run("private", slow=("gateway-postgres-tests.py",))
        self.assertEqual(result.returncode, 0, result.stderr)
        order = [c for c in calls if "gateway-postgres-tests.py" in c or "export-public.py --check" in c]
        self.assertEqual(len(order), 3, calls)
        self.assertIn("with-test-services.py", order[0])
        self.assertIn("export-public.py --check", order[1])
        self.assertEqual(order[2], "done gateway-postgres-tests.py")
        self.assertIn("postgres | slow output of gateway-postgres-tests.py", result.stdout)
        self.assertIn("gate stage postgres: its PostgreSQL section goes on in the background", result.stdout)
        self.assertRegex(result.stdout, r"gate: PostgreSQL and analytics store passed in [0-9]+s")
        # The browser-export stage ran before the wait, and its last
        # section was closed before it: the wait is in no section's time.
        self.assertLess(result.stdout.index("gate stage browser-export"),
                        result.stdout.index("gate: waiting for PostgreSQL and analytics store"))
        self.assertLess(result.stdout.index("gate: public export passed in"),
                        result.stdout.index("gate: waiting for PostgreSQL and analytics store"))

    @unittest.skipUnless(IN_PRIVATE_TREE, "private repository only: the public fast gate has no browser-export step")
    def test_a_browser_export_failure_still_reports_the_postgresql_result(self):
        result, calls = run("private", failing=("export-public.py",), slow=("gateway-postgres-tests.py",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("gate: FAILED in stage browser-export, section public export", result.stderr)
        self.assertIn("done gateway-postgres-tests.py", calls)
        self.assertIn("gate: PostgreSQL and analytics store passed in", result.stdout)

    def test_a_postgresql_failure_fails_the_gate_after_the_browser_export_stage(self):
        result, calls = run("private" if IN_PRIVATE_TREE else "public", failing=("gateway-postgres-tests.py",))
        self.assertEqual(result.returncode, 1)
        self.assertIn("gate: FAILED in stage postgres, section PostgreSQL and analytics store", result.stderr)
        if IN_PRIVATE_TREE:
            self.assertTrue(any("export-public.py --check" in c for c in calls))


class DeferredProducers(unittest.TestCase):
    """a producer with a pass on identical inputs (the console build)
    is deferred; it runs right before the first later section that runs,
    and not at all when every later section is reused."""

    @staticmethod
    def records(reused_but=()):
        import gate_records
        names = [n for n, _a, _b in gate_records.sections(SCRIPT.read_text(encoding="utf-8"))]
        reusable = "".join(f"{n}\trun R1 at T1, commit abc, report /r.json\n" for n in names
                           if n not in gate_records.NEVER_REUSED and n not in reused_but)
        deferrable = "".join(f"{n}\trun R1 at T1, commit abc, report /r.json\n" for n in ("console build", "documentation site"))
        return (("RECORDS_REUSABLE", reusable), ("RECORDS_DEFERRABLE", deferrable))

    def test_everything_reused_builds_nothing(self):
        result, calls = run("public", slow=("never-matches",), extra=self.records())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("gate: static: console build deferred, inputs unchanged since run R1", result.stdout)
        self.assertNotIn("npm --prefix web run build", "\n".join(calls))
        self.assertFalse([c for c in calls if c.startswith(("go ", "npm "))], calls)

    def test_the_benchmark_page_gets_the_site_build_first(self):
        # The documentation site is a producer too: the page the check
        # reads is its build's.
        result, calls = run("public", slow=("never-matches",), extra=self.records(reused_but=("benchmark page",)))
        self.assertEqual(result.returncode, 0, result.stderr)
        steps = [c for c in calls if "docs-site run build" in c or "check-benchmark-site.py" in c]
        self.assertEqual(len(steps), 2, calls)
        self.assertIn("docs-site run build", steps[0])
        self.assertIn("gate: unit: documentation site (deferred until now: a later section runs)", result.stdout)

    def test_a_later_section_that_runs_gets_the_build_first(self):
        result, calls = run("public", slow=("never-matches",), extra=self.records(reused_but=("timeout policy",)))
        self.assertEqual(result.returncode, 0, result.stderr)
        steps = [c for c in calls if "web run build" in c or "cmd/timeoutcheck" in c]
        self.assertEqual(len(steps), 2, calls)
        self.assertIn("web run build", steps[0])
        self.assertIn("gate: static: console build (deferred until now: a later section runs)", result.stdout)
        self.assertIn("gate: console build passed in", result.stdout)

    def test_a_failed_deferred_build_stops_the_gate(self):
        result, calls = run("public", failing=("web run build",), extra=self.records(reused_but=("timeout policy",)))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("gate: FAILED in stage static, section console build (deferred)", result.stderr)
        self.assertNotIn("cmd/timeoutcheck", "\n".join(calls))


class NoLocalGate(unittest.TestCase):
    """There is no local gate: the checks script knows only the CI modes,
    and the entry point offers no mode to a workstation."""

    def test_the_local_modes_are_gone(self):
        for mode in ("changed", "pre", "local", "fix"):
            with self.subTest(mode=mode):
                done = run("private", mode=mode, result_wanted=True)
                self.assertEqual(done.returncode, 2)
                self.assertIn("usage: scripts/quality-gate.sh [fast|full|release]", done.stderr)
        for stages in ("quick", "local"):
            with self.subTest(stages=stages), self.assertRaises(AssertionError) as raised:
                run("private", stages, "fast")
            self.assertIn("names static, unit, go, postgres and browser-export", str(raised.exception))

    def test_the_entry_point_hands_nothing_to_a_launcher(self):
        entry = (ROOT / "scripts/quality-gate.sh").read_text(encoding="utf-8")
        block = entry.split("if ! gate_isolated; then\n", 1)[1].split("\nfi\n", 1)[0]
        self.assertNotIn("sandbox.py", entry)
        self.assertIn("integration-pipeline.py", block)
        self.assertIn("exit 2", block)


class Stages(unittest.TestCase):
    """CI runs the gate as one job per stage, so a failed stage reruns
    alone. Nothing may fall between two jobs, and nothing may run twice."""

    @staticmethod
    def preamble(profile):
        """What every job runs whatever its stage: the steps outside any
        section (the toolchain guard) and the console build."""
        common = None
        for stage in STAGES:
            calls = Counter(run(profile, stage))
            common = calls if common is None else common & calls
        return common

    def test_the_stages_add_up_to_the_whole_gate(self):
        for profile in ("public", "private"):
            with self.subTest(profile=profile):
                whole, preamble = Counter(run(profile)), self.preamble(profile)
                for step in SETUP:
                    self.assertEqual(preamble[step], 1, "every stage's job must build the console")
                parts = Counter()
                for stage in STAGES:
                    parts += Counter(run(profile, stage)) - preamble
                self.assertEqual(parts + preamble, whole)
        # Several stages in one job run each of them, and the preamble once.
        preamble = self.preamble("public")
        self.assertEqual(Counter(run("public", "static unit go")) + Counter(run("public", "postgres browser-export"))
                         - preamble, Counter(run("public")))

    def test_the_public_workflow_has_a_job_for_every_stage_with_a_step(self):
        preamble = self.preamble("public")
        with_steps = [stage for stage in STAGES if Counter(run("public", stage)) - preamble]
        text = WORKFLOW.read_text(encoding="utf-8")
        self.assertEqual(matrix_problems(text, with_steps), [])
        self.assertIn("GATEWAY_GATE_STAGES: ${{ matrix.stage }}", text)
        self.assertIn("GATEWAY_GATE_SHARD: ${{ matrix.shard }}", text)
        # The check a branch rule requires waits for every stage's job.
        required = re.search(r"\n  gate:\n    name: Public quality gate and Go coverage\n(?:    .*\n|\n)*?    needs: \[stages\]\n", text)
        self.assertIsNotNone(required, "the required check must need every stage job")
        self.assertIn("if: ${{ always() }}", text)
        # A stage, or a shard, the workflow dropped would be a part of the
        # gate CI never runs.
        for planted in (re.sub(r"\n *- \{job: unit,[^\n]*", "", text),
                        re.sub(r"\n *- \{job: postgres-2,[^\n]*", "", text),
                        text.replace("job: postgres-2, stage: postgres, shard: 2/2", "job: postgres-2, stage: postgres, shard: 1/2", 1)):
            self.assertNotEqual(planted, text)
            self.assertNotEqual(matrix_problems(planted, with_steps), [])

    def test_a_shard_runs_its_part_of_the_go_round_or_the_postgresql_step(self):
        go = run("public", "go", shard="2/3")
        self.assertIn("python3 scripts/go-test-shards.py --deny-network --shard 2/3", go)
        postgres = "\n".join(run("public", "postgres", shard="4/4"))
        self.assertIn("gateway-postgres-tests.py --deny-network --shard 4/4", postgres)
        # Unsharded, the same commands without a shard.
        self.assertIn("python3 scripts/go-test-shards.py --deny-network", run("public", "go"))
        self.assertNotIn("--shard", "\n".join(run("public", "postgres")))

    def test_the_static_halves_add_up_to_the_static_stage(self):
        """Two jobs run the static stage: 2/2 the Go analyses, 1/2 the
        rest, each section whole in one of them."""
        preamble = Counter(self.preamble("public"))
        whole = Counter(run("public", "static")) - preamble
        first = Counter(run("public", "static", shard="1/2")) - preamble
        second = Counter(run("public", "static", shard="2/2")) - preamble
        self.assertEqual(first + second, whole)
        self.assertTrue(first and second)
        self.assertTrue(any(c.startswith("scripts/dead-code.sh") for c in second), second)
        self.assertFalse(any(c.startswith("scripts/dead-code.sh") for c in first), first)
        self.assertIn("python3 scripts/gate_select.py --check", first)

    def test_a_shard_belongs_to_one_go_or_postgres_stage_of_the_fast_gate(self):
        for stages, shard in (("unit", "1/2"), ("go postgres", "1/2"), (None, "1/2"), ("go", "3/2"), ("go", "x"),
                              ("static", "1/3"), ("static", "3/3"), ("static unit", "1/2")):
            with self.subTest(stages=stages, shard=shard):
                result = run("public", stages, shard=shard, result_wanted=True)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("GATEWAY_GATE_SHARD", result.stderr)

    def test_only_the_fast_gate_is_split_and_only_by_its_stages(self):
        for stages, mode, message in (("static lint", "fast", "names static, unit, go, postgres and browser-export"),
                                      ("static", "full", "splits only the fast gate")):
            with self.subTest(stages=stages, mode=mode):
                with self.assertRaises(AssertionError) as raised:
                    run("private", stages, mode)
                self.assertIn(message, str(raised.exception))


def steps(text, job):
    """[step text] of a job."""
    block = text.split(f"\n  {job}:\n", 1)[1]
    block = re.split(r"\n  [a-z-]+:\n    name: ", block, maxsplit=1)[0]
    return ["- " + chunk for chunk in re.split(r"\n      - ", "\n" + block.split("\n    steps:\n", 1)[1])[1:]]


def field(step, name):
    found = re.search(rf"(?:^|\n)\s*(?:- )?{name}: ([^\n]+)", step)
    return found.group(1).strip() if found else ""


PULL_REQUEST = "github.event_name == 'pull_request'"
# The one cache every event restores: the pinned security tools, by the
# exact key of their pins and installer, which only a passed push to main
# saves (a pull request's caches never reach main or a tag).
TOOLS_KEY = "security-tools-${{ runner.os }}-${{ runner.arch }}-${{ hashFiles('scripts/security-inputs.lock.json', 'scripts/install-security-tools.sh', 'go.mod') }}"


def cache_problems(text):
    """Where the workflow's caches break the rule: a restore that a push can
    run, a save that is neither a pull request's own gate records nor a
    passed push to main's seed, a setup action with its own cache on, a
    seed whose key no restore looks for."""
    problems = []
    seed = re.search(r"\n      SEED: \$\{\{ (.+) \}\}\n", text)
    if not seed or seed.group(1) != "github.event_name == 'push' && github.ref == 'refs/heads/main'":
        problems.append("SEED is not exactly a push to main")
    for job in re.findall(r"\n  ([a-z-]+):\n    name: ", text):
        restores = []
        for step in steps(text, job):
            uses, condition = field(step, "uses"), field(step, "if")
            if uses.startswith("actions/cache/restore@"):
                pinned_tools = field(step, "key") == TOOLS_KEY and "restore-keys" not in step
                if PULL_REQUEST not in condition and not pinned_tools:
                    problems.append(f"{job}: a restore a push can run: {field(step, 'name')}")
                restores.append(step)
            elif uses.startswith("actions/cache/save@"):
                own_records = PULL_REQUEST in condition and "m7gtw-gate-records" in step
                seeded = condition.startswith("env.SEED == 'true'") and "always()" not in condition and "!cancelled()" not in condition
                if not (own_records or seeded):
                    problems.append(f"{job}: a save outside a passed push to main: {field(step, 'name')}")
                if seeded:
                    key = field(step, "key")
                    prefix = key.rsplit("-${{ github.sha }}", 1)[0]
                    if not any(prefix in r for r in restores):
                        problems.append(f"{job}: no restore looks for the seed {key}")
            elif uses.startswith("actions/cache@"):
                problems.append(f"{job}: actions/cache restores and saves on every event")
            elif uses.startswith("actions/setup-go@") and "cache: false" not in step:
                problems.append(f"{job}: setup-go's own cache is on")
            elif uses.startswith("actions/setup-node@") and ("package-manager-cache: false" not in step or "\n          cache:" in step):
                problems.append(f"{job}: setup-node's own cache is on")
    return problems


class Caches(unittest.TestCase):
    """Caches seeded by main: a push to main reads none (its verdict is the
    release's evidence) and, once its job passed, saves what it built; a
    pull request restores them."""

    def test_the_workflow_keeps_the_cache_rules(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        self.assertEqual(cache_problems(text), [])
        # Every kind of cache the export pull requests need is seeded.
        seeds = " ".join(field(step, "key") for step in steps(text, "stages") if "(seed)" in field(step, "name"))
        for kind in ("go-build-", "go-mod-", "npm-", "ci-tools-", "security-tools-", "gate-records-"):
            self.assertIn(kind, seeds)
        self.assertIn("hygiene-tools-", " ".join(field(step, "key") for step in steps(text, "hygiene")
                                                 if "(seed)" in field(step, "name")))
        # The gate sets the file times Go's test cache compares.
        self.assertIn('GATEWAY_GATE_CONTENT_MTIMES: "1"', text)

    def test_a_broken_rule_is_found(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        plants = {
            "restore on a push": text.replace("        if: github.event_name == 'pull_request'\n        uses: actions/cache/restore@",
                                              "        if: always()\n        uses: actions/cache/restore@", 1),
            "save on any event": text.replace("        if: env.SEED == 'true' && matrix.seed\n", "        if: always()\n", 1),
            "save after a failure": text.replace("        if: env.SEED == 'true' && matrix.seed\n",
                                                 "        if: ${{ !cancelled() && env.SEED == 'true' }}\n", 1),
            "setup-go cache": text.replace("          go-version-file: go.mod\n          cache: false\n",
                                           "          go-version-file: go.mod\n", 1),
            "seed of a push to any branch": text.replace("github.event_name == 'push' && github.ref == 'refs/heads/main'",
                                                         "github.event_name == 'push'", 1),
            # The pinned tools only by their exact key: a fallback could
            # restore tools of other pins.
            "tools with a fallback key": text.replace("          key: " + TOOLS_KEY + "\n      - name: Pinned security tools\n",
                                                      "          key: " + TOOLS_KEY + "\n          restore-keys: security-tools-\n"
                                                      "      - name: Pinned security tools\n", 1),
            "tools of other pins": text.replace("          key: " + TOOLS_KEY + "\n      - name: Pinned security tools\n",
                                                "          key: security-tools-${{ runner.os }}\n"
                                                "      - name: Pinned security tools\n", 1),
        }
        for name, planted in plants.items():
            with self.subTest(plant=name):
                self.assertNotEqual(planted, text)
                self.assertNotEqual(cache_problems(planted), [])

    def test_the_required_job_fails_unless_every_job_passed(self):
        """needs.stages.result is the matrix's one result: success only when
        every job succeeded. The verdict step, run as the workflow runs it."""
        text = WORKFLOW.read_text(encoding="utf-8")
        verdict = next(step for step in steps(text, "gate") if field(step, "name") == "Every stage passed")
        self.assertEqual(steps(text, "gate")[0], verdict, "the verdict comes before anything else")
        self.assertIn("RESULT: ${{ needs.stages.result }}", verdict)
        script = textwrap.dedent(verdict.split("run: |\n", 1)[1])
        for result, status in (("success", 0), ("failure", 1), ("cancelled", 1), ("skipped", 1), ("", 1)):
            with self.subTest(result=result):
                done = subprocess.run(["bash", "-e", "-c", script], env={"PATH": os.environ["PATH"], "RESULT": result,
                                                                          "GITHUB_RUN_ID": "1"}, capture_output=True, text=True)
                self.assertEqual(done.returncode, status, done.stdout + done.stderr)


def evidence_module():
    spec = importlib.util.spec_from_file_location("release_evidence", ROOT / "scripts/release-evidence.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def release_groups_problems(text, workflow_text):
    """What the public release gate runs that no release job of the
    workflow runs: each listed group once (its shards together run the
    group, scripts/test_gate_groups.py), against the whole gate."""
    daily = (ROOT / ".github/workflows/daily.yml").read_text(encoding="utf-8")
    try:
        evidence_module().expected_jobs(workflow_text, text, daily)
    except Exception as error:  # the evidence check's own refusal
        return [str(error)]
    groups = sorted({group for group, _shard in evidence_module().release_matrix(workflow_text)}
                    | {group for group, _shard in evidence_module().daily_matrix(daily)} - {"browser"})
    whole = Counter(run("public", mode="release", extra=RELEASE_ENV))
    parts = Counter()
    for group in groups:
        parts += Counter(run("public", mode="release", extra=RELEASE_ENV + (("GATEWAY_GATE_GROUP", group),)))
    return [f"in the public release gate but in no release job: {step}" for step in sorted(whole - parts)]


def job_block(text, job):
    """The text of one job, up to the next job."""
    block = text.split(f"\n  {job}:\n", 1)[1]
    return re.split(r"\n\n  (?:# [^\n]*\n  )*[a-z-]+:\n", block, maxsplit=1)[0]


def release_job_problems(text):
    """How a release job could pass without running its group: the job may
    fail and still pass (continue-on-error), the gate step can be skipped or
    its failure swallowed, the group or shard is not the matrix's, or the job
    runs on a push to main (which only seeds caches) instead of every pull
    request and manual run."""
    problems = []
    block = job_block(text, "release")
    head = block.split("\n    steps:\n", 1)[0]
    if "\n    if: github.event_name != 'push'\n" not in "\n" + head + "\n":
        problems.append("the job's condition is not every event but a push")
    if "continue-on-error" in block:
        problems.append("continue-on-error")
    gate = [step for step in steps(text, "release") if "scripts/quality-gate.sh public-release" in step and "run:" in step]
    if len(gate) != 1:
        return problems + [f"{len(gate)} gate steps"]
    step = gate[0]
    if field(step, "if"):
        problems.append("the gate step has a condition")
    if "|| true" in step or "continue-on-error" in step:
        problems.append("the gate step swallows its failure")
    if not re.search(r"(?m)^\s+scripts/quality-gate\.sh public-release$", step):
        problems.append("the gate step does not end with the gate")
    for variable, value in (("GATEWAY_GATE_GROUP", "${{ matrix.group }}"), ("GATEWAY_GATE_SHARD", "${{ matrix.shard }}")):
        if field(step, variable) != value:
            problems.append(f"{variable} is not {value}")
    return problems


class ReleaseJobs(unittest.TestCase):
    """The public CI runs the release gate on every pull request and manual
    run, by group and shard (the race round and the fuzzing as the change's
    plan sizes them), and a tag is released only from a commit where every
    one of those jobs passed (scripts/release-evidence.py)."""

    def test_the_release_jobs_cover_the_public_release_gate(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        self.assertEqual(release_groups_problems(SCRIPT.read_text(encoding="utf-8"), text), [])
        for planted in (re.sub(r"\n +- \{group: package,[^\n]*", "", text),
                        re.sub(r"\n +- \{group: dynamic-scan, shard: 2/3,[^\n]*", "", text),
                        text.replace("{group: dynamic-scan, shard: 2/3,", "{group: dynamic-scan, shard: 1/3,", 1)):
            with self.subTest(planted=len(planted)):
                self.assertNotEqual(planted, text)
                self.assertNotEqual(release_groups_problems(SCRIPT.read_text(encoding="utf-8"), planted), [])

    def test_they_run_on_pull_requests_and_manual_runs_never_on_pushes(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        self.assertEqual(release_job_problems(text), [])
        job = job_block(text, "release")
        self.assertIn("fail-fast: false", job)
        # They test the pull request's own commit, the one a tag names.
        self.assertIn("ref: ${{ github.event.pull_request.head.sha || github.sha }}", job)
        # No cache but the pinned security tools by their exact key, and on
        # a pull request main's Go build caches (Caches above); none is saved.
        self.assertNotIn("actions/cache/save", job)
        self.assertNotRegex(job, r"\n +max-parallel:")
        # The race round, the fuzzing and the browser suite run daily on
        # main, not on the pull request.
        for group in ("go-race", "fuzz", "browser"):
            self.assertNotIn(f"group: {group}", text)
            self.assertIn(f"group: {group}, shard:", (ROOT / ".github/workflows/daily.yml").read_text(encoding="utf-8"))
        restores = re.findall(r"key: ([^\n]+)", "\n".join(s for s in steps(text, "release") if "actions/cache/restore@" in s))
        self.assertEqual(restores, [TOOLS_KEY, "go-build-${{ runner.os }}-${{ runner.arch }}-static-${{ hashFiles('go.sum') }}-"
                                               "${{ github.event.pull_request.base.sha }}"])
        self.assertLessEqual(len(evidence_module().release_matrix(text)), 16)
        aggregate = job_block(text, "release-gate")
        self.assertIn("    name: Release gate (every group passed)\n", aggregate)
        self.assertIn("    needs: [release, dynamic-scan-judge]\n", aggregate)
        accepted = job_block(text, "dynamic-scan-judge")
        self.assertIn('python3 scripts/dast-scan.py --judge "$RUNNER_TEMP/dast/all-flags-inference" "$RUNNER_TEMP/dast/all-flags-admin"', accepted)
        self.assertIn("    if: ${{ always() && github.event_name != 'push' }}\n", aggregate)
        # The workflow runs on pushes to main and release lines (seeding
        # caches), pull requests and manual runs; a tag runs no gate of its
        # own (release.yml reads the pull request's run).
        self.assertRegex(text, r'(?m)^  push:\n    branches: \[main, "release/\*"\]\n  pull_request:\n  workflow_dispatch:\n')
        self.assertNotIn("tags:", text.split("\njobs:\n", 1)[0])
        self.assertEqual(evidence_module().AGGREGATE, "Release gate (every group passed)")

    def test_a_job_green_without_running_its_group_is_caught(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        gate = "      - name: scripts/quality-gate.sh public-release (one group or shard)\n"
        release = job_block(text, "release")

        def in_release(old, new):
            return text.replace(release, release.replace(old, new, 1), 1)

        plants = {
            "continue-on-error": text.replace("    timeout-minutes: ${{ matrix.timeout }}\n",
                                              "    timeout-minutes: ${{ matrix.timeout }}\n    continue-on-error: true\n", 1),
            "a condition on the gate step": text.replace(gate, gate + "        if: matrix.group != 'go-race'\n", 1),
            "|| true": text.replace("          scripts/quality-gate.sh public-release\n",
                                    "          scripts/quality-gate.sh public-release || true\n", 1),
            "a fixed group": text.replace("GATEWAY_GATE_GROUP: ${{ matrix.group }}", "GATEWAY_GATE_GROUP: checks", 1),
            # The stage jobs set the same variable: plant it in a release job's.
            "no shard": "GATEWAY_GATE_SHARD: ''".join(text.rsplit("GATEWAY_GATE_SHARD: ${{ matrix.shard }}", 1)),
            "on every event": in_release("    if: github.event_name != 'push'\n", ""),
            "on pull requests only": in_release("    if: github.event_name != 'push'\n",
                                                "    if: github.event_name == 'pull_request'\n"),
        }
        for name, planted in plants.items():
            with self.subTest(plant=name):
                self.assertNotEqual(planted, text)
                self.assertNotEqual(release_job_problems(planted), [])

    def test_the_verdict_fails_unless_every_job_passed(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        verdict = steps(text, "release-gate")[0]
        self.assertIn("RESULT: ${{ needs.release.result }}", verdict)
        self.assertIn("ACCEPTED: ${{ needs.dynamic-scan-judge.result }}", verdict)
        script = textwrap.dedent(verdict.split("run: |\n", 1)[1])
        for result in ("success", "failure", "cancelled", "skipped", ""):
            for accepted in ("success", "failure", "skipped"):
                with self.subTest(result=result, accepted=accepted):
                    done = subprocess.run(["bash", "-e", "-c", script], env={"PATH": os.environ["PATH"], "RESULT": result,
                                                                              "ACCEPTED": accepted, "GITHUB_RUN_ID": "1"},
                                          capture_output=True, text=True)
                    self.assertEqual(done.returncode, 0 if (result, accepted) == ("success", "success") else 1,
                                     done.stdout + done.stderr)

    def test_the_entry_point_runs_the_release_gate_in_the_public_profile(self):
        entry = (ROOT / "scripts/quality-gate.sh").read_text(encoding="utf-8")
        line = next(l for l in entry.splitlines() if l.strip().startswith("public-release)"))
        self.assertIn("mode=release", line)
        self.assertIn("GATEWAY_GATE_PROFILE=public", line)

    def test_the_tag_requires_the_evidence(self):
        release = (ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        self.assertIn('python3 scripts/release-evidence.py check --repository "$REPOSITORY" --sha "$GITHUB_SHA"', release)


# What the public release gate leaves to the same CI run's other jobs, with
# where they run it. Everything else it leaves out must be a command the
# public fast gate's jobs run.
# The free loopback port the site's browser specs serve the build on.
SITE_PORT = ('python3 -I -c import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); '
             'print(s.getsockname()[1]); s.close()')
LEFT_TO_OTHER_JOBS = {
    # The fast gate's Go jobs (every package, no service), its PostgreSQL
    # jobs (the gateway package, the Enterprise modules that drive a
    # gateway and the analytics store, with every service) and the go-race
    # group (every test with every service, race detector on).
    "python3 scripts/go-test-shards.py --deny-network --count=1 --timeout=60m": "go-race",
    # The Security scan jobs: the same scanners, rules and policies, live.
    "scripts/security-scan.sh --publication stub": "security",
    # The daily run's browser jobs (GATEWAY_GATE_GROUP=browser, daily.yml).
    "node web/scripts/check-browser.mjs": "browser",
    "npm --prefix web run test:browser": "browser",
    # The same jobs: the site's browser specs, on the site built there.
    "node web/scripts/check-browser.mjs chromium webkit": "browser",
    "scripts/build-site.sh --offline": "browser",
    SITE_PORT: "browser",
    "npm --prefix web run test:docs-hosted": "browser",
}


def all_groups_text():
    """The gate as if the public release gate ran every group and left
    nothing to the other jobs: the baseline of what it leaves out."""
    return every_group(SCRIPT.read_text(encoding="utf-8"))


def left_out_problems(script_text=None, workflow_text=None):
    """Each command the public release gate leaves out that the public fast
    gate does not run, and each named exception whose job is gone."""
    workflow_text = workflow_text or WORKFLOW.read_text(encoding="utf-8")
    everything = Counter(run("public", mode="release", extra=RELEASE_ENV, script_text=all_groups_text(), with_cwd=True))
    kept = Counter(run("public", mode="release", extra=RELEASE_ENV, script_text=script_text, with_cwd=True))
    fast = set(run("public", script_text=script_text, with_cwd=True))
    problems = []
    for command in sorted(everything - kept):
        if command in fast:
            continue
        if command.split("] ", 1)[1] not in LEFT_TO_OTHER_JOBS or not command.startswith("[<tmp>] "):
            problems.append(f"left out of the release gate and run by no fast gate job: {command}")
    # The exceptions' jobs: go-race stays a release group, the Security scan
    # jobs run the whole live scan on every pull request and manual run, and
    # the fast gate keeps its Go and PostgreSQL jobs.
    text = script_text or SCRIPT.read_text(encoding="utf-8")
    if "go-race" not in re.search(r'^public_release_groups="([a-z -]+)"$', text, re.M).group(1).split():
        problems.append("the race round is no public release group")
    security = job_block(workflow_text, "security-scan")
    head = security.split("\n    steps:\n", 1)[0]
    if ("\n    if: github.event_name != 'push'\n" not in head or "\n        part: [1/2, 2/2]\n" not in head
            or "\n          SECURITY_SCAN_PART: ${{ matrix.part }}\n        run: scripts/security-scan.sh\n" not in security):
        problems.append("the Security scan jobs do not run both parts of scripts/security-scan.sh on every pull request")
    if {stage for _job, stage, *_ in matrix(workflow_text)} < {"go", "postgres", "static", "unit"}:
        problems.append("the fast gate lost a stage job")
    daily = (ROOT / ".github/workflows/daily.yml").read_text(encoding="utf-8")
    if "{group: browser, shard: 1/8}" not in daily or "scripts/quality-gate.sh public-release" not in daily:
        problems.append("no daily job runs the browser suite")
    return problems


class ReleaseLeavesOnlyWhatTheRunRuns(unittest.TestCase):
    """The public release gate does not run twice what the same run's other
    jobs run on the same commit; it leaves out nothing else."""

    def test_what_the_release_gate_leaves_out_runs_in_the_same_run(self):
        self.assertEqual(left_out_problems(), [])
        # Something left out really is left out: the checks group and the
        # dead code section run in the fast gate's jobs only.
        kept = run("public", mode="release", extra=RELEASE_ENV)
        self.assertNotIn("scripts/dead-code.sh", kept)
        self.assertNotIn("python3 scripts/gate_select.py --check", kept)
        self.assertIn("python3 scripts/fuzz-targets.py --fuzztime 20s", kept)

    def test_a_release_only_command_left_out_is_caught(self):
        text = SCRIPT.read_text(encoding="utf-8")
        # The release-only form of a check marked as covered: the fast gate
        # runs another command, so leaving it out loses it.
        covered = "'workflow lint' | 'dependency capability tooling'"
        planted = text.replace(covered, "'malicious packages' | " + covered, 1)
        self.assertNotEqual(planted, text)
        problems = left_out_problems(planted)
        self.assertTrue(any("check-malicious-packages.py --release" in p for p in problems), problems)
        # A group dropped from the public release gate whose commands the
        # fast gate does not run.
        planted = text.replace('public_release_groups="go-race package ', 'public_release_groups="go-race ', 1)
        self.assertNotEqual(planted, text)
        self.assertTrue(any("go vet ./..." in p for p in left_out_problems(planted)))
        # The Security scan jobs made conditional, or one part dropped.
        workflow = WORKFLOW.read_text(encoding="utf-8")
        for planted in (workflow.replace("    name: Security scan ${{ matrix.part }}\n    if: github.event_name != 'push'\n",
                                         "    name: Security scan ${{ matrix.part }}\n    if: github.event_name == 'workflow_dispatch'\n", 1),
                        workflow.replace("        part: [1/2, 2/2]\n", "        part: [1/2]\n", 1)):
            self.assertNotEqual(planted, workflow)
            self.assertTrue(any("Security scan" in p for p in left_out_problems(workflow_text=planted)))


class SecurityScanParts(unittest.TestCase):
    """The two Security scan jobs (SECURITY_SCAN_PART) together run the
    whole live scan, each command once: run with every tool a stand-in that
    logs its arguments."""

    def scan(self, part, refused=False):
        tmp = Path(tempfile.mkdtemp(prefix="security-parts-"))
        try:
            (tmp / "scripts").mkdir()
            (tmp / "bin").mkdir()
            tools = tmp / "tools"
            tools.mkdir()
            log = tmp / "calls.log"
            stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $*" >> "{}"\n'.format(log)
            shutil.copy(ROOT / "scripts/security-scan.sh", tmp / "scripts/security-scan.sh")
            for name in ("python3", "helm"):
                (tmp / "bin" / name).write_text(stub)
                (tmp / "bin" / name).chmod(0o755)
            for name in ("govulncheck", "gosec", "golangci", "deadcode", "staticcheck", "gitleaks", "osvscanner",
                         "capslock", "trivy", "syft", "zizmor"):
                (tools / name).write_text(stub)
                (tools / name).chmod(0o755)
            (tmp / "scripts/dead-code.sh").write_text(stub)
            (tmp / "scripts/dead-code.sh").chmod(0o755)
            env = {"PATH": f"{tmp / 'bin'}:/usr/bin:/bin", "SECURITY_TOOLS": str(tools), "HOME": str(tmp)}
            if part:
                env["SECURITY_SCAN_PART"] = part
            done = subprocess.run(["/bin/sh", str(tmp / "scripts/security-scan.sh")], env=env, capture_output=True, text=True,
                                  timeout=60, cwd=tmp)
            if refused:
                self.assertEqual(done.returncode, 2, done.stderr)
                self.assertIn("SECURITY_SCAN_PART must be", done.stderr)
                self.assertNotIn("govulncheck", log.read_text() if log.exists() else "")
                return None
            self.assertEqual(done.returncode, 0, done.stderr)
            return Counter(l.replace(str(tmp), "<tmp>") for l in log.read_text().splitlines())
        finally:
            shutil.rmtree(tmp, ignore_errors=True)

    def test_the_two_parts_add_up_to_the_whole_scan(self):
        whole, first, second = self.scan(None), self.scan("1/2"), self.scan("2/2")
        inputs = Counter({line: 1 for line in whole if "check-security-inputs.py" in line})
        self.assertTrue(inputs, "each part checks the pinned tools first")
        self.assertEqual(first + second - inputs, whole)
        self.assertTrue(any(l.startswith("govulncheck") for l in second))
        self.assertTrue(any(l.startswith("syft") for l in first))
        self.assertFalse(any(l.startswith("syft") for l in second))

    def test_another_part_is_refused(self):
        for part in ("3/2", "1/3", "all"):
            with self.subTest(part=part):
                self.scan(part, refused=True)


if __name__ == "__main__":
    unittest.main()
