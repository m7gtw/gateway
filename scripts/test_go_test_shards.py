"""Hermetic coverage and failure controls for the gate's Go grouping."""

import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("go_test_shards", Path(__file__).with_name("go-test-shards.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


def completed(stdout="", status=0):
    return subprocess.CompletedProcess([], status, stdout, "")


def listing(names):
    return "\n".join([*names, "ok  " + module.GATEWAY + "\t0.123s"]) + "\n"


class Discovery(unittest.TestCase):
    def outputs(self, names, packages=None):
        return [completed("\n".join(packages or [module.GATEWAY, "github.com/m7gtw/gateway/internal/config"]) + "\n"), completed(listing(names))]

    def test_complete_stable_bounded_groups_include_examples_fuzz_and_unicode(self):
        names = [f"TestCase{i:03}" for i in range(module.GROUP_SIZE * 2 + 1)] + ["Example", "ExampleClient_Method_suffix", "FuzzInput", "TestÉcriture"]
        with patch.object(module.subprocess, "run", side_effect=self.outputs(list(reversed(names)))):
            plan = module.plan([])
        self.assertEqual([n for group in plan["groups"] for n in group], sorted(names))
        self.assertTrue(all(0 < len(group) <= module.GROUP_SIZE for group in plan["groups"]))
        self.assertEqual(plan["other_packages"], ["github.com/m7gtw/gateway/internal/config"])
        for group in plan["groups"]:
            pattern = re.compile("^(" + "|".join(re.escape(n) for n in group) + ")$")
            self.assertEqual([n for n in sorted(names) if pattern.fullmatch(n)], group)
            self.assertFalse(pattern.fullmatch(group[0] + "Neighbor"))

    def test_race_discovery_and_release_count_use_same_build_flags(self):
        with patch.object(module.subprocess, "run", side_effect=self.outputs(["TestOne"])) as run:
            module.plan(["-race", "-count=1"])
        self.assertEqual(run.call_args_list[0].args[0], ["go", "list", "-race", "./..."])
        self.assertEqual(run.call_args_list[1].args[0], ["go", "test", "-race", "-count=1", "-list", module.RUNNABLE, module.GATEWAY])

    def test_invalid_or_missing_packages_fail_before_test_listing(self):
        for text in ("", "other/package\n", module.GATEWAY + "\n" + module.GATEWAY + "\n", module.GATEWAY + "\n-args\n", module.GATEWAY + "\nunsafe name\n", module.GATEWAY + "\ngithub.com/m7gtw/gateway/../escape\n", module.GATEWAY + "\ngithub.com/m7gtw/gateway/./escape\n", module.GATEWAY + "\ngithub.com/m7gtw/gateway//escape\n", module.GATEWAY + "\ngithub.com/m7gtw/gateway/\n"):
            with self.subTest(text=text), patch.object(module.subprocess, "run", return_value=completed(text)) as run:
                with self.assertRaises(module.InventoryError): module.plan([])
                self.assertEqual(run.call_count, 1)

    def test_empty_duplicate_unsafe_or_unknown_names_and_bad_summary_fail(self):
        bad = [listing([]), listing(["TestOne", "TestOne"]), listing(["TestOne/subtest"]), listing(["BenchmarkOne"]), listing(["-run"]), listing(["TestOne", "unexpected output"]), "TestOne\n", "TestOne\nok wrong/package 0.1s\n", "TestOne\nFAIL\n", "TestOne\nok " + module.GATEWAY + " ...s\n"]
        for text in bad:
            with self.subTest(text=text), patch.object(module.subprocess, "run", side_effect=[completed(module.GATEWAY + "\n"), completed(text)]):
                with self.assertRaises(module.InventoryError): module.plan([])

    def test_each_discovery_command_failure_stops(self):
        for outputs in ([completed(status=17)], [completed(module.GATEWAY + "\n"), completed(status=19)]):
            with patch.object(module.subprocess, "run", side_effect=outputs) as run:
                with self.assertRaises(module.InventoryError): module.plan([])
                self.assertEqual(run.call_count, len(outputs))


class Execution(unittest.TestCase):
    def setUp(self):
        self.plan = {"gateway_package": module.GATEWAY, "other_packages": ["github.com/m7gtw/gateway/a", "github.com/m7gtw/gateway/b"], "groups": [["Example", "FuzzInput", "TestOne"], ["TestÉcriture"]]}

    def test_other_packages_once_then_exact_sequential_groups_with_original_flags(self):
        with patch.object(module.subprocess, "run", return_value=completed()) as run, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(module.run_groups(self.plan, ["-race", "-count=1"]), 0)
        commands = [c.args[0] for c in run.call_args_list]
        self.assertEqual(commands[0], ["go", "test", "-race", "-count=1", "github.com/m7gtw/gateway/a", "github.com/m7gtw/gateway/b"])
        self.assertEqual(commands[1], ["go", "test", "-race", "-count=1", "-run", "^(Example|FuzzInput|TestOne)$", module.GATEWAY])
        self.assertEqual(commands[2][-3:], ["-run", "^(TestÉcriture)$", module.GATEWAY])
        self.assertTrue(all(not any(arg.startswith("-timeout") for arg in c) for c in commands))

    def test_coverage_profiles_one_per_invocation_in_an_empty_absolute_directory(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary) / "profiles"
            with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: str(directory)}), \
                    patch.object(module, "plan", return_value=self.plan), \
                    patch.object(module.subprocess, "run", return_value=completed()) as run, \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(module.main([]), 0)
            commands = [c.args[0] for c in run.call_args_list]
            self.assertEqual(commands[0], ["go", "test", f"-coverprofile={directory}/packages.out", "github.com/m7gtw/gateway/a", "github.com/m7gtw/gateway/b"])
            self.assertEqual(commands[1][:3], ["go", "test", f"-coverprofile={directory}/gateway-001.out"])
            self.assertEqual(commands[2][2], f"-coverprofile={directory}/gateway-002.out")
            (directory / "stale.out").write_text("mode: set\n")
            for value in (str(directory), "relative/profiles"):
                with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: value}), \
                        patch.object(module, "plan", return_value=self.plan), \
                        patch.object(module.subprocess, "run") as run, contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(module.main([]), 1)
                    run.assert_not_called()

    def test_timeout_reaches_every_test_invocation_but_not_the_inventory(self):
        with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: ""}), \
                patch.object(module, "plan", return_value=self.plan) as plan, \
                patch.object(module.subprocess, "run", return_value=completed()) as run, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(module.main(["--count=1", "--timeout=90m"]), 0)
        plan.assert_called_once_with(["-count=1"])
        commands = [c.args[0] for c in run.call_args_list]
        self.assertEqual(len(commands), 3)
        self.assertTrue(all(c[2:4] == ["-count=1", "-timeout=90m"] for c in commands), commands)

    def test_deny_network_runs_every_go_test_inside_the_proven_wrapper(self):
        # The whole go command runs inside the wrapper (not -exec, which
        # turns the test cache off), offline, with the denied-run marker.
        with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: ""}), \
                patch.object(module, "plan", return_value=self.plan) as plan, \
                patch.object(module.deny_network, "prepare", return_value="/scratch/denynet") as prepare, \
                patch.object(module.subprocess, "run", return_value=completed()) as run, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(module.main(["--deny-network", "--race"]), 0)
        prepare.assert_called_once()
        plan.assert_called_once_with(["-race"])
        commands = [c.args[0] for c in run.call_args_list]
        self.assertEqual(len(commands), 3)
        prefix = ["/scratch/denynet", "go", "test", *module.deny_network.DENIED_FLAGS, "-race"]
        self.assertTrue(all(c[:len(prefix)] == prefix and "-exec" not in c for c in commands), commands)
        for call in run.call_args_list:
            self.assertEqual((call.kwargs["env"]["GOPROXY"], call.kwargs["env"]["GOTOOLCHAIN"]), ("off", "local"))

    def test_deny_network_unproven_stops_before_any_test(self):
        with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: ""}), \
                patch.object(module, "plan", return_value=self.plan), \
                patch.object(module.deny_network, "prepare", side_effect=module.deny_network.DenialError("not proven")), \
                patch.object(module.subprocess, "run") as run, contextlib.redirect_stderr(io.StringIO()) as errors:
            self.assertEqual(module.main(["--deny-network"]), 1)
        run.assert_not_called()
        self.assertIn("not proven", errors.getvalue())

    def test_without_deny_network_no_wrapper(self):
        with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: ""}), \
                patch.object(module, "plan", return_value=self.plan), \
                patch.object(module.deny_network, "prepare") as prepare, \
                patch.object(module.subprocess, "run", return_value=completed()) as run, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(module.main([]), 0)
        prepare.assert_not_called()
        self.assertTrue(all(c.args[0][:2] == ["go", "test"] and c.kwargs["env"] is None for c in run.call_args_list))

    def test_without_coverage_no_profile_flag(self):
        with patch.dict(os.environ, {"GOFLAGS": "", module.COVERAGE_ENV: ""}), \
                patch.object(module, "plan", return_value=self.plan), \
                patch.object(module.subprocess, "run", return_value=completed()) as run, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(module.main([]), 0)
        self.assertFalse(any(a.startswith("-cover") for c in run.call_args_list for a in c.args[0]))

    def test_failure_is_preserved_and_stops_without_retries(self):
        for failure_index in range(3):
            results = [completed() for _ in range(failure_index)] + [completed(status=17)]
            with patch.object(module.subprocess, "run", side_effect=results) as run, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(module.run_groups(self.plan, []), 17)
                self.assertEqual(run.call_count, failure_index + 1)

    def test_no_other_packages_does_not_run_empty_go_test(self):
        self.plan["other_packages"] = []
        with patch.object(module.subprocess, "run", return_value=completed()) as run, contextlib.redirect_stdout(io.StringIO()):
            module.run_groups(self.plan, [])
        self.assertEqual(run.call_count, 2)
        self.assertTrue(all(c.args[0][-1] == module.GATEWAY for c in run.call_args_list))

    def test_a_selection_plan_and_a_shard_combine(self):
        """The pull request's race jobs split the affected part: each shard
        of the plan's inventory runs, and the shards together are that part."""
        selected = {"github.com/m7gtw/gateway/a", module.GATEWAY}
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "plan.json"
            path.write_text(json.dumps({"go_unit": sorted(selected)}))
            parts = []
            for k in (1, 2):
                output = io.StringIO()
                with patch.dict(os.environ, {"GOFLAGS": ""}), \
                        patch.object(module, "plan", return_value=self.plan) as plan, \
                        patch.object(module, "load_weights", return_value=None), contextlib.redirect_stdout(output):
                    self.assertEqual(module.main(["--list", "--race", "--plan", str(path), "--shard", f"{k}/2"]), 0)
                plan.assert_called_once_with(["-race"], selected)
                parts.append(json.loads(output.getvalue().splitlines()[-1]))
        self.assertEqual(sorted(p for part in parts for p in part["other_packages"]), self.plan["other_packages"])
        self.assertEqual(sorted(n for part in parts for n in part["group_numbers"]), [1, 2])

    def test_list_mode_is_inspection_only(self):
        output = io.StringIO()
        with patch.dict(os.environ, {"GOFLAGS": ""}), patch.object(module, "plan", return_value=self.plan), patch.object(module, "run_groups") as run, contextlib.redirect_stdout(output):
            self.assertEqual(module.main(["--list", "--race", "--count=1"]), 0)
        self.assertEqual(json.loads(output.getvalue()), self.plan)
        run.assert_not_called()

    def test_runner_errors_and_signal_status_fail_closed(self):
        for error in (OSError("controlled failure"), module.InventoryError("controlled failure")):
            with patch.dict(os.environ, {"GOFLAGS": ""}), patch.object(module, "plan", side_effect=error), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(module.main([]), 1)
        with patch.dict(os.environ, {"GOFLAGS": ""}), patch.object(module, "plan", return_value=self.plan), patch.object(module, "run_groups", return_value=-15):
            self.assertEqual(module.main([]), 143)

    def test_inherited_test_filters_cannot_hide_coverage(self):
        for flag in ("-run=TestOne", "-skip=.", "-list=.", "-count=0", "-test.run=TestOne", "-timeout=30m", "-shuffle=on", "-short", "-test.short", "'unterminated"):
            with patch.dict(os.environ, {"GOFLAGS": flag}), patch.object(module, "plan") as plan, contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(module.main([]), 1)
                plan.assert_not_called()

    def test_unrecognized_arguments_and_count_zero_fail(self):
        for args in (["--count=0"], ["--ra"], ["--timeout=30s"], ["--timeout=0m"], ["--timeout=1h"], ["--", "-run=TestOne"]):
            with patch.object(module, "plan") as plan, contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit) as stopped: module.main(args)
                self.assertEqual(stopped.exception.code, 2)
                plan.assert_not_called()



class Shards(unittest.TestCase):
    """CI runs the Go plan as N parallel jobs; together they are the plan."""

    def plan(self, groups=7):
        return {"gateway_package": module.GATEWAY, "other_packages": ["github.com/m7gtw/gateway/a", "github.com/m7gtw/gateway/b"],
                "groups": [[f"Test{g:02}{i}" for i in range(3)] for g in range(groups)]}

    def units(self, part):
        return [(0, (p,)) for p in part["other_packages"]] + \
            [(n, tuple(g)) for n, g in zip(part["group_numbers"], part["groups"])]

    def weights(self, groups):
        return {"packages": {"github.com/m7gtw/gateway/a": 30, "github.com/m7gtw/gateway/b": 5},
                "gateway_groups": {str(n): (100 if n == 2 else 10) for n in range(1, groups + 1)}}

    def test_shards_partition_the_plan_exactly_once(self):
        for weights in (None, "recorded"):
            for groups in (1, 2, 3, 7, 35):
                whole = self.plan(groups)
                recorded = self.weights(groups) if weights else None
                expected = self.units(module.select_shard(whole, (1, 1), recorded))
                for count in range(2, min(groups + 2, 8) + 1):
                    with self.subTest(weights=weights, groups=groups, count=count):
                        seen = [u for k in range(1, count + 1)
                                for u in self.units(module.select_shard(whole, (k, count), recorded))]
                        self.assertEqual(sorted(seen), sorted(expected))
                        self.assertEqual(len(seen), len(set(seen)))

    def test_recorded_times_balance_the_shards(self):
        # 2 + 7 units: group 2 (100 s) alone, the others spread so no shard
        # holds more than the longest unit.
        whole, recorded = self.plan(7), self.weights(7)
        loads = []
        for k in (1, 2, 3):
            part = module.select_shard(whole, (k, 3), recorded)
            loads.append(sum(recorded["packages"][p] for p in part["other_packages"])
                         + sum(recorded["gateway_groups"][str(n)] for n in part["group_numbers"]))
        self.assertEqual(loads, [100, 50, 45])
        self.assertEqual(module.select_shard(whole, (1, 3), recorded)["group_numbers"], [2])
        # A unit the record does not name weighs its kind's median: the
        # same plan and record always give the same shards.
        partial = {"packages": {}, "gateway_groups": {"1": 10, "2": 100, "3": 10}}
        self.assertEqual(module.select_shard(whole, (1, 3), partial), module.select_shard(whole, (1, 3), partial))
        self.assertEqual(module.select_shard(whole, (1, 3), partial)["group_numbers"], [2])

    def test_the_recorded_times_must_be_seconds(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "times.json"
            self.assertIsNone(module.load_weights(path))
            for body in ("{", "[]", '{"packages": {}}', '{"packages": {"a": "1"}, "gateway_groups": {}}',
                         '{"packages": {"a": -1}, "gateway_groups": {}}', '{"packages": {"a": true}, "gateway_groups": {}}'):
                with self.subTest(body=body):
                    path.write_text(body)
                    with self.assertRaises(module.InventoryError):
                        module.load_weights(path)
            path.write_text('{"packages": {"a": 1.5}, "gateway_groups": {"1": 2}}')
            self.assertEqual(module.load_weights(path), {"packages": {"a": 1.5}, "gateway_groups": {"1": 2}})
        # The repository's own record loads.
        self.assertIsNotNone(module.load_weights())

    def test_a_shard_with_nothing_to_run_fails(self):
        with self.assertRaises(module.InventoryError):
            module.select_shard(self.plan(1), (4, 4))
        empty = {**self.plan(2), "other_packages": []}
        with self.assertRaises(module.InventoryError):
            module.select_shard(empty, (3, 3))

    def test_shard_spec_is_strict(self):
        self.assertEqual(module.shard_spec("2/4"), (2, 4))
        for value in ("0/4", "5/4", "1/0", "4", "1/4/2", "01/4", "1/65", " 1/4", "a/b"):
            with self.subTest(value=value), self.assertRaises(module.argparse.ArgumentTypeError):
                module.shard_spec(value)

    def test_a_shard_keeps_whole_plan_group_numbers(self):
        whole = self.plan(7)
        with patch.object(module.subprocess, "run", return_value=completed()) as run, \
                contextlib.redirect_stdout(io.StringIO()) as out:
            # Equal weights: a, b, then the groups, each to the least loaded
            # shard; shard 3 gets groups 1 and 5.
            self.assertEqual(module.run_groups(module.select_shard(whole, (3, 4)), []), 0)
        self.assertIn("Go gateway group 1/7:", out.getvalue())
        self.assertIn("Go gateway group 5/7:", out.getvalue())
        patterns = [c.args[0][-2] for c in run.call_args_list]
        self.assertEqual(patterns, ["^(" + "|".join(whole["groups"][n - 1]) + ")$" for n in (1, 5)])

    def test_shard_reaches_main_and_list(self):
        output = io.StringIO()
        with patch.dict(os.environ, {"GOFLAGS": ""}), patch.object(module, "plan", return_value=self.plan(3)), \
                patch.object(module, "load_weights", return_value=None), contextlib.redirect_stdout(output):
            self.assertEqual(module.main(["--list", "--shard", "1/2"]), 0)
        listed = json.loads(output.getvalue())
        # Equal weights: a and groups 1 and 3 here, b and group 2 in 2/2.
        self.assertEqual(listed["group_numbers"], [1, 3])
        self.assertEqual(listed["other_packages"], ["github.com/m7gtw/gateway/a"])


if __name__ == "__main__":
    unittest.main()
