#!/usr/bin/env python3
"""The fast gate's gateway PostgreSQL step: offline, with a stub go."""

import importlib.util
import os
import re
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest

SCRIPT = Path(__file__).resolve().parent / "gateway-postgres-tests.py"
spec = importlib.util.spec_from_file_location("gateway_postgres_tests", SCRIPT)
step = importlib.util.module_from_spec(spec)
spec.loader.exec_module(step)

# A stub `go` whose `test -c -o PATH` writes a fake test binary: it lists
# three tests and the names in STUB_EXTRA (one per line), fails a part
# whose -test.run pattern names TestBad, and times out, as go test does, a
# part whose pattern names TestHang.
STUB_GO = textwrap.dedent("""\
    #!/bin/sh
    if [ "$1" = build ]; then
    cat > "$3" <<'WRAP'
    #!/bin/sh
    if [ "$1" = -prove ]; then
      [ -n "$STUB_UNPROVEN" ] && { echo 'denynet: network denial not proven: stub' >&2; exit 1; }
      echo 'network denial proven: stub'; exit 0
    fi
    echo "wrapped $1" >> "$STUB_WRAP_LOG"
    exec "$@"
    WRAP
    chmod +x "$3"
    exit 0
    fi
    out=$4
    cat > "$out" <<'BIN'
    #!/bin/sh
    if [ "$1" = -test.list ]; then printf 'TestA\\nTestB\\n%s\\n' "${STUB_THIRD:-TestC}"; [ -n "$STUB_EXTRA" ] && printf '%s\\n' "$STUB_EXTRA"; exit 0; fi
    case "$*" in *TestBad*) echo '--- FAIL: TestBad (0.00s)'; echo '    x_test.go:1: broken'; exit 1;; esac
    case "$*" in *TestHang*) printf 'panic: test timed out after 20m0s\\n\\trunning tests:\\n\\t\\tTestHang (19m58s)\\n\\ngoroutine 7 [select]:\\n\\tx_test.go:9 +0x2f\\n'; i=0; while [ $i -lt 70 ]; do echo 'goroutine dump line'; i=$((i+1)); done; exit 2;; esac
    echo PASS
    BIN
    chmod +x "$out"
    """)


# What the owned fixture supplies (scripts/test_services.py).
SERVICES = {"GATEWAY_TEST_DATABASE_URL": "postgres://stub", "GATEWAY_TEST_CLICKHOUSE_ADDRESS": "127.0.0.1:9000",
            "GATEWAY_TEST_CLICKHOUSE_USER": "stub", "GATEWAY_TEST_CLICKHOUSE_PASSWORD": "stub"}


class GatewayPostgresStepTest(unittest.TestCase):
    def run_step(self, env, *args):
        with tempfile.TemporaryDirectory() as bin_dir:
            go = Path(bin_dir) / "go"
            go.write_text(STUB_GO)
            go.chmod(go.stat().st_mode | stat.S_IXUSR)
            full = {"PATH": bin_dir + os.pathsep + os.environ["PATH"], "STUB_EXTRA": "\n".join(step.MONEY_TESTS), **env}
            return subprocess.run([sys.executable, str(SCRIPT), *args], env=full, text=True, capture_output=True)

    def test_parts_cover_every_test_once_and_none_is_empty(self):
        names = [f"Test{i}" for i in range(10)]
        for jobs in (1, 3, 4, 16):
            parts = step.split(names, jobs)
            self.assertEqual(sorted(n for p in parts for n in p), names)
            self.assertTrue(all(parts))
            self.assertEqual(len(parts), min(jobs, len(names)))

    def test_the_shards_run_every_test_of_the_step_exactly_once(self):
        """The public CI's PostgreSQL jobs (--shard K/N): every package of
        the step is built by some shard, every gateway test runs in exactly
        one, and none is left empty."""
        names = [f"Test{i:03}" for i in range(101)]
        for count in (1, 2, 4, 7):
            with self.subTest(count=count):
                shards = [(k, count) for k in range(1, count + 1)]
                packages = [step.shard_packages(list(step.STEP_PACKAGES), s) for s in shards]
                for chosen in packages:
                    self.assertEqual(chosen[0], step.PACKAGE)
                    self.assertEqual(chosen, [p for p in step.STEP_PACKAGES if p in chosen], "the step's order")
                others = [p for chosen in packages for p in chosen if p != step.PACKAGE]
                self.assertEqual(sorted(others), sorted(set(step.STEP_PACKAGES) - {step.PACKAGE}))
                self.assertEqual(len(others), len(set(others)), "a package in two shards")
                shared = [n for s in shards for n in step.shard_names(names, s)]
                self.assertEqual(sorted(shared), names)
                self.assertTrue(all(step.shard_names(names, s) for s in shards))

    def test_recorded_times_balance_the_shards_and_parts(self):
        """With recorded times, every gateway test still runs in exactly one
        shard, the same split for every shard, and the slowest bin stays
        within the longest single test of the fastest."""
        names = [f"Test{i:03}" for i in range(101)]
        times = {name: (30.0 if i % 17 == 0 else 0.5 + i % 5) for i, name in enumerate(names)}
        for count in (1, 2, 6, 7):
            with self.subTest(count=count):
                shards = [step.shard_names(names, (k, count), times) for k in range(1, count + 1)]
                self.assertEqual(sorted(n for shard in shards for n in shard), names)
                self.assertTrue(all(shards))
                loads = [sum(times[n] for n in shard) for shard in shards]
                self.assertLessEqual(max(loads) - min(loads), max(times.values()))
                self.assertEqual(shards, [step.shard_names(names, (k, count), times) for k in range(1, count + 1)])
        parts = step.split(names, 4, times)
        self.assertEqual(sorted(n for part in parts for n in part), names)
        loads = [sum(times[n] for n in part) for part in parts]
        self.assertLessEqual(max(loads) - min(loads), max(times.values()))
        # No file keeps the round robin, and so does a file with a time that
        # is not positive and finite.
        bad = Path(tempfile.mkdtemp()) / "times.json"
        for value in ("0", "-1", "NaN"):
            bad.write_text('{"tests": {"Test001": ' + value + '}}', encoding="utf-8")
            self.assertEqual(step.load_times(bad), {}, value)
        # A test the file does not name is still placed once.
        self.assertEqual(step.shard_names(names, (2, 4)), names[1::4])
        self.assertEqual(sorted(n for k in range(1, 4) for n in step.shard_names(names + ["TestNew"], (k, 3), times)),
                         sorted(names + ["TestNew"]))

    def test_a_shard_runs_its_share_and_passes(self):
        # The stub lists 3 + len(MONEY_TESTS) names for every package: each
        # of four shards takes at least two of the gateway's, in two parts,
        # and the whole packages are spread over the shards, each once.
        whole = len(step.MODULE_PACKAGES) + 1 + len(step.STORE_PACKAGES)
        parts = 0
        for index in range(1, 5):
            with self.subTest(shard=index):
                result = self.run_step(SERVICES, "--jobs", "2", "--shard", f"{index}/4")
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn(f"shard {index}/4: a share of {step.PACKAGE}'s tests", result.stdout)
                parts += len([line for line in result.stdout.splitlines() if " part " in line])
        self.assertEqual(parts, 4 * 2 + whole)

    def test_a_shard_refuses_bad_specs_and_a_selection_plan(self):
        for spec in ("0/4", "5/4", "1/17", "x"):
            with self.subTest(spec=spec):
                self.assertEqual(self.run_step(SERVICES, "--shard", spec).returncode, 2)
        with tempfile.TemporaryDirectory() as scratch:
            plan = Path(scratch) / "plan.json"
            plan.write_text('{"go_postgres": "all"}')
            result = self.run_step(SERVICES, "--shard", "1/2", "--plan", str(plan))
        self.assertEqual(result.returncode, 2)
        self.assertIn("do not combine", result.stderr)

    def test_a_shard_with_no_gateway_test_fails(self):
        # Three gateway tests over four shards leave the fourth none.
        result = self.run_step({**SERVICES, "STUB_EXTRA": ""}, "--shard", "4/4")
        self.assertEqual(result.returncode, 1)
        self.assertIn("shard 4/4 has none of ./internal/gateway's tests to run", result.stderr)

    def test_refuses_to_run_without_the_database(self):
        result = self.run_step({})
        self.assertEqual(result.returncode, 2)
        self.assertIn("GATEWAY_TEST_DATABASE_URL", result.stderr)

    def test_refuses_to_run_without_clickhouse(self):
        # Without these every analytics-store test would skip.
        for name in step.REQUIRED_ENV:
            with self.subTest(missing=name):
                env = {k: v for k, v in SERVICES.items() if k != name}
                result = self.run_step(env)
                self.assertEqual(result.returncode, 2)
                self.assertIn(name + " is not set", result.stderr)
                self.assertNotIn("parallel parts", result.stdout)

    def test_passes_when_every_part_passes(self):
        result = self.run_step(SERVICES, "--jobs", "2")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        # The gateway package's tests in two parts, each module package (the
        # stub lists the same names for it) as one more part, the store's
        # money-path tests, only those, as one more, and then each store
        # package whole once those have ended.
        modules, money, stores = len(step.MODULE_PACKAGES), len(step.MONEY_TESTS), len(step.STORE_PACKAGES)
        listed = 3 + money
        self.assertIn(f"{listed + listed * modules + money + listed * stores} runnable functions in {2 + modules + 1} parallel parts, then {stores}", result.stdout)
        self.assertIn(f"({step.MONEY_PACKAGE}, {money} functions,", result.stdout)
        # Every part reports once, and the store packages' parts last.
        reported = [line for line in result.stdout.splitlines() if " part " in line]
        self.assertEqual(len(reported), 2 + modules + 1 + stores)
        self.assertTrue(all(any(p in line for p in step.STORE_PACKAGES) for line in reported[-stores:]))

    def test_a_missing_money_test_fails_the_step(self):
        # A renamed or deleted invariant test must not stop running unseen.
        kept = "\n".join(step.MONEY_TESTS[1:])
        result = self.run_step({**SERVICES, "STUB_EXTRA": kept})
        self.assertEqual(result.returncode, 1)
        self.assertIn("money-path tests missing from ./internal/store: " + step.MONEY_TESTS[0], result.stderr)

    def test_every_money_test_exists(self):
        sources = "".join(path.read_text() for path in (step.ROOT / "internal" / "store").glob("*_test.go"))
        for name in step.MONEY_TESTS:
            self.assertIn(f"func {name}(t *testing.T)", sources)

    def test_every_module_with_gateway_tests_is_listed(self):
        # A module whose tests drive a whole gateway on PostgreSQL keeps them
        # in *_gateway_test.go files; without its entry they would skip in
        # the fast gate.
        with_tests = sorted({"./" + path.parent.relative_to(step.ROOT).as_posix() for path in (step.ROOT / "ee").glob("*/*_gateway_test.go")})
        self.assertEqual(sorted(step.MODULE_PACKAGES), with_tests)

    def test_every_package_using_the_fixture_clickhouse_is_listed(self):
        # A package whose tests take the fixture's ClickHouse through
        # internal/testservices runs in this step, or its analytics-store
        # tests would skip in the fast gate. (Its PostgreSQL, Redis and
        # Memcached helpers are used more widely.)
        users = set()
        for path in step.ROOT.glob("**/*_test.go"):
            if "node_modules" in path.parts:
                continue
            if "testservices.ClickHouse(" in path.read_text(errors="replace"):
                users.add("./" + path.parent.relative_to(step.ROOT).as_posix())
        users.discard("./internal/testservices")
        self.assertTrue(users)
        self.assertEqual(sorted(users), sorted({step.PACKAGE, *step.MODULE_PACKAGES, *step.STORE_PACKAGES} & users))
        self.assertEqual(sorted(step.STORE_PACKAGES), sorted(users - {step.PACKAGE, *step.MODULE_PACKAGES}))

    def test_deny_network_runs_every_part_through_the_proven_wrapper(self):
        with tempfile.TemporaryDirectory() as scratch:
            log = Path(scratch) / "wrapped.log"
            result = self.run_step({**SERVICES, "STUB_WRAP_LOG": str(log)}, "--jobs", "3", "--deny-network")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("network denial proven: stub", result.stdout)
            counts = re.search(r"in (\d+) parallel parts, then (\d+)", result.stdout)
            parts = int(counts.group(1)) + int(counts.group(2))
            self.assertEqual(len(log.read_text().splitlines()), parts)

    def test_deny_network_unproven_stops_before_any_part(self):
        with tempfile.TemporaryDirectory() as scratch:
            log = Path(scratch) / "wrapped.log"
            result = self.run_step({**SERVICES, "STUB_WRAP_LOG": str(log), "STUB_UNPROVEN": "1"}, "--deny-network")
            self.assertEqual(result.returncode, 1)
            self.assertIn("not proven", result.stderr)
            self.assertFalse(log.exists())

    def test_one_failing_part_fails_the_step_and_shows_why(self):
        result = self.run_step({**SERVICES, "STUB_THIRD": "TestBad"}, "--jobs", "3")
        self.assertEqual(result.returncode, 1)
        self.assertIn("FAILED", result.stdout)
        self.assertIn("x_test.go:1: broken", result.stdout)

    def test_a_timed_out_part_names_the_test_that_hung(self):
        # The goroutine dump is longer than the last lines the step prints,
        # so the "running tests:" block must come with the failures.
        result = self.run_step({**SERVICES, "STUB_THIRD": "TestHang"}, "--jobs", "3")
        self.assertEqual(result.returncode, 1)
        failures = result.stdout.split("failures", 1)[1].split("last 60 lines", 1)[0]
        self.assertIn("panic: test timed out after 20m0s\n\trunning tests:\n\t\tTestHang (19m58s)\n", failures)
        self.assertNotIn("goroutine 7", failures)


if __name__ == "__main__":
    unittest.main()
