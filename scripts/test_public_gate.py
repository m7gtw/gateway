#!/usr/bin/env python3
"""The public profile of the gate reads only what the public tree holds.

scripts/quality-gate.sh public runs scripts/quality-gate-checks.sh with
GATEWAY_GATE_PROFILE=public. The test runs a copy of the checks script in a
scratch tree where every command only logs its arguments, once per profile,
and proves that the public run names no private input (the documentation,
the docs site, the landing, the media, the qualification campaigns, the
export tooling), that every script it runs exists in this tree, and that the
private run is a superset of the public one. It also proves the split by
stage CI uses (GATEWAY_GATE_STAGES): the stages' runs add up to exactly the
whole gate, each step in one stage, and the public workflow has a job for
every stage that has a step. Offline; nothing real runs.
"""
from collections import Counter
import functools
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/quality-gate-checks.sh"
COMMANDS = ("python3", "node", "npm", "go", "gofmt", "kubectl", "git", "date")
PRIVATE = re.compile(r"(?<![\w/])(?:docs/|docs-site\b|site/|media/|deploy/validation/(?!test-services)|"
                     r"scripts/(?:export-public|run-quickstart|verify-docs|design-tokens|render-performance|"
                     r"render-feature-flags|check-paragraph-length|check-docs-coverage|check-config-parity|"
                     r"check-feature-flags|bench-|check-benchmark-site|test_gate_groups))")


STAGES = ("static", "unit", "postgres", "browser-export")
# What every stage's job runs before its own steps: the console build the
# Go packages embed (its dependencies are installed by the workflow).
SETUP = ("npm --prefix web run build",)
# The public repository's workflow: mapped from here in the development
# repository, the workflow itself in the public one.
WORKFLOW = next(path for path in (ROOT / "scripts/public-export/ci.yml", ROOT / ".github/workflows/ci.yml") if path.is_file())


@functools.lru_cache(maxsize=None)
def run(profile, stages=None, mode="fast", owed=None, result_wanted=False, marker=True):
    tmp = Path(tempfile.mkdtemp(prefix="public-gate-"))
    try:
        (tmp / "scripts").mkdir()
        (tmp / "bin").mkdir()
        (tmp / "clients/go").mkdir(parents=True)
        (tmp / "web/node_modules").mkdir(parents=True)
        (tmp / "docs-site/node_modules").mkdir(parents=True)
        log = tmp / "calls.log"
        log.write_text("")
        text = SCRIPT.read_text(encoding="utf-8")
        (tmp / "scripts/quality-gate-checks.sh").write_text(text, encoding="utf-8")
        stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $(printf "%s" "$*" | tr "\\n" " ")" >> "{}"\n'.format(log)
        if owed:
            # The command that holds this text answers "passed, cleanup
            # owed", with the marker the runner writes for it.
            stub += ('case "$*" in *{}*) [ -z "$STUB_NO_MARKER" ] && [ -n "$GATEWAY_TEST_CLEANUP_OWED_FILE" ] && '
                     ': > "$GATEWAY_TEST_CLEANUP_OWED_FILE"; exit 75 ;; esac\n').format(owed)
        for name in set(re.findall(r"scripts/([A-Za-z0-9_.-]+\.sh)", text)) - {"quality-gate-checks.sh"}:
            path = tmp / "scripts" / name
            path.write_text(stub.replace('$(basename "$0")', "scripts/" + name), encoding="utf-8")
            path.chmod(0o755)
        for name in COMMANDS + ("openapi-python",):
            path = tmp / "bin" / name
            path.write_text(stub, encoding="utf-8")
            path.chmod(0o755)
        env = {"PATH": f"{tmp / 'bin'}:/usr/bin:/bin", "HOME": str(tmp), "GATEWAY_GATE_RUNNER": mode,
               "GATEWAY_GATE_PROFILE": profile, "OPENAPI_PYTHON": str(tmp / "bin/openapi-python")}
        if stages is not None:
            env["GATEWAY_GATE_STAGES"] = stages
        env["STUB_NO_MARKER"] = "" if marker else "1"
        result = subprocess.run(["sh", str(tmp / "scripts/quality-gate-checks.sh"), mode], env=env,
                                capture_output=True, text=True, timeout=60)
        if owed or result_wanted:
            return result
        if result.returncode != 0:
            raise AssertionError(f"{profile} run failed ({result.returncode}): {result.stderr}")
        # The sections' clock (date +%s) and evidence records (gate_records.py),
        # are bookkeeping, not steps.
        return tuple(l.replace(str(tmp), "<tmp>") for l in log.read_text().splitlines() if l and l != "date +%s" and "scripts/gate_records.py" not in l)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


class PublicProfile(unittest.TestCase):
    def test_public_run_reads_no_private_input(self):
        calls = run("public")
        private = [c for c in calls if PRIVATE.search(c)]
        self.assertEqual(private, [])
        self.assertTrue(any("check-public-tree.py" in c for c in calls))
        self.assertTrue(any("go-test-shards.py" in c for c in calls))

    def test_every_script_it_runs_is_in_this_tree(self):
        for call in run("public"):
            for script in re.findall(r"(?:^|\s)(scripts/[A-Za-z0-9_.-]+)", call):
                with self.subTest(script=script):
                    self.assertTrue((ROOT / script).is_file(), script)

    def test_private_run_contains_the_public_run(self):
        private, public = run("private"), run("public")
        self.assertEqual([c for c in public if c not in private and "check-public-tree.py" not in c], [])
        # The public repository's copy has no private steps at all.
        if "private_tree" in SCRIPT.read_text(encoding="utf-8"):
            self.assertGreater(len(private), len(public))
        else:
            self.assertEqual(private, public)

    def test_public_profile_is_fast_only(self):
        env = {"PATH": os.environ["PATH"], "GATEWAY_GATE_RUNNER": "full", "GATEWAY_GATE_PROFILE": "public",
               "GATEWAY_TEST_DATABASE_URL": "postgres://stub"}
        result = subprocess.run(["sh", str(SCRIPT), "full"], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 2)
        self.assertIn("profile of the fast gate", result.stderr)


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
        text = SCRIPT.read_text(encoding="utf-8")
        block = text.split("section 'PostgreSQL and analytics store'", 1)[1].split("\nfi\n", 1)[0]
        self.assertIn('elif [ "$gate_owed" != 0 ]; then\n    exit "$gate_owed"', block)

    def test_an_owed_cleanup_is_finished_before_the_first_stage(self):
        text = SCRIPT.read_text(encoding="utf-8")
        self.assertLess(text.index("--retry-pending-cleanups"), text.index("\nstage static\n"))
        result = run("public", owed="--retry-pending-cleanups")
        self.assertEqual(result.returncode, 1)
        self.assertIn("a cleanup owed by an earlier run still fails", result.stderr)
        self.assertNotIn("gate stage static", result.stdout)


class BeforeDelivery(unittest.TestCase):
    """scripts/quality-gate.sh pre: the fixers, then the static checks the
    change's diff selects that need no console build."""

    def test_quick_runs_the_static_checks_ahead_of_the_build_and_nothing_else(self):
        calls = run("private", "quick", mode="changed")
        text = "\n".join(calls)
        for expected in ("gate_select.py --check", "check-product-name.py", "gofmt -l", "format:check", "cmd/loggingcheck"):
            self.assertIn(expected, text)
        for later in ("npm --prefix web run build", "cmd/timeoutcheck", "dead-code.sh", "go-test-shards.py",
                      "gateway-postgres-tests.py", "npm --prefix web test"):
            self.assertNotIn(later, text)

    def test_quick_belongs_to_the_changed_gate(self):
        with self.assertRaises(AssertionError) as raised:
            run("private", "quick", mode="fast")
        self.assertIn("quality-gate.sh pre", str(raised.exception))

    def test_pre_fixes_first_then_checks(self):
        entry = (ROOT / "scripts/quality-gate.sh").read_text(encoding="utf-8")
        block = entry.split("  pre)\n", 1)[1].split(";;", 1)[0]
        self.assertLess(block.index("gate_fix.py"), block.index("GATEWAY_GATE_STAGES=quick"))
        self.assertIn("mode=changed", block)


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
        self.assertEqual(Counter(run("public", "static unit")) + Counter(run("public", "postgres browser-export"))
                         - preamble, Counter(run("public")))

    def test_the_public_workflow_has_a_job_for_every_stage_with_a_step(self):
        preamble = self.preamble("public")
        with_steps = [stage for stage in STAGES if Counter(run("public", stage)) - preamble]
        text = WORKFLOW.read_text(encoding="utf-8")
        matrix = re.search(r"^\s+stage: \[([a-z, -]+)\]$", text, re.M)
        self.assertIsNotNone(matrix, f"{WORKFLOW} has no stage matrix")
        self.assertEqual([name.strip() for name in matrix.group(1).split(",")], with_steps)
        self.assertIn("GATEWAY_GATE_STAGES: ${{ matrix.stage }}", text)
        # The check a branch rule requires waits for every stage's job.
        required = re.search(r"\n  gate:\n    name: Public quality gate and Go coverage\n(?:    .*\n|\n)*?    needs: \[stages\]\n", text)
        self.assertIsNotNone(required, "the required check must need every stage job")
        self.assertIn("if: ${{ always() }}", text)
        # A stage the workflow dropped would be a part of the gate CI never runs.
        planted = text.replace("stage: [static, unit, postgres]", "stage: [static, unit]")
        self.assertNotEqual(planted, text)
        dropped = re.search(r"^\s+stage: \[([a-z, -]+)\]$", planted, re.M).group(1)
        self.assertNotEqual([name.strip() for name in dropped.split(",")], with_steps)

    def test_only_the_fast_gate_is_split_and_only_by_its_stages(self):
        for stages, mode, message in (("static lint", "fast", "names static, unit, postgres and browser-export"),
                                      ("static", "changed", "splits only the fast gate")):
            with self.subTest(stages=stages, mode=mode):
                with self.assertRaises(AssertionError) as raised:
                    run("private", stages, mode)
                self.assertIn(message, str(raised.exception))


if __name__ == "__main__":
    unittest.main()
