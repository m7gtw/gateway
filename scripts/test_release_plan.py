#!/usr/bin/env python3
"""scripts/release-plan.py: the pull request's race and fuzzing jobs, sized by the change.

The recorded times and the fuzz inventory are the real ones of this tree;
the plans are fixtures shaped like scripts/gate_select.py's. Offline.
"""
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/release-plan.py"
spec = importlib.util.spec_from_file_location("release_plan", SCRIPT)
plan = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plan)

WEIGHTS = plan.load("go_test_shards", "go-test-shards.py").load_weights()
INVENTORY = plan.load("fuzz_targets", "fuzz-targets.py").source_inventory(ROOT)
CONFIG = plan.MODULE + "/internal/config"


def jobs(selected):
    return plan.matrix(selected, WEIGHTS, INVENTORY)["include"]


def shards(entries, group):
    found = [e["shard"] for e in entries if e["group"] == group]
    count = len(found)
    return found, count


class Sizing(unittest.TestCase):
    def test_every_package_takes_the_most_race_jobs_and_every_fuzz_job(self):
        entries = jobs(None)
        race, count = shards(entries, "go-race")
        self.assertEqual(count, plan.MAX_RACE_SHARDS)
        self.assertEqual(race, [f"{k}/{count}" for k in range(1, count + 1)])
        fuzz, fuzz_count = shards(entries, "fuzz")
        self.assertEqual(fuzz, [f"{k}/{plan.FUZZ_SHARDS}" for k in range(1, plan.FUZZ_SHARDS + 1)])
        self.assertEqual(fuzz_count, plan.FUZZ_SHARDS)

    def test_a_change_to_one_small_package_takes_one_race_job_and_no_fuzzing(self):
        entries = jobs({CONFIG})
        self.assertEqual(entries, [{"group": "go-race", "shard": "1/1"}])

    def test_the_gateway_package_brings_its_groups_and_its_fuzz_targets(self):
        self.assertIn("internal/gateway", INVENTORY, "the fuzz targets live in the gateway package")
        entries = jobs({plan.GATEWAY})
        _race, count = shards(entries, "go-race")
        self.assertGreater(count, 1)
        self.assertLessEqual(count, plan.MAX_RACE_SHARDS)
        _fuzz, fuzz_count = shards(entries, "fuzz")
        self.assertEqual(fuzz_count, plan.FUZZ_SHARDS)

    def test_no_go_package_no_job(self):
        self.assertEqual(jobs(set()), [])

    def test_never_more_race_jobs_than_units(self):
        """go-test-shards.py refuses an empty shard: with N at most the
        number of units, its longest-first assignment fills every one."""
        heavy = {f"{plan.MODULE}/p{i}" for i in range(2)}
        weights = {"packages": {p: 10_000.0 for p in heavy}, "gateway_groups": {}}
        self.assertEqual(plan.race_shards(heavy, weights), 2)
        # A package with no record weighs the median of the recorded ones.
        self.assertEqual(plan.race_shards({plan.MODULE + "/unknown"}, WEIGHTS), 1)


class CommandLine(unittest.TestCase):
    def run_plan(self, *args, plan_value=None):
        with tempfile.TemporaryDirectory() as temporary:
            out = Path(temporary) / "output"
            extra = list(args)
            if plan_value is not None:
                path = Path(temporary) / "plan.json"
                path.write_text(plan_value if isinstance(plan_value, str) else json.dumps(plan_value))
                extra = ["--plan", str(path)]
            done = subprocess.run([sys.executable, str(SCRIPT), *extra, "--github-output", str(out)],
                                  capture_output=True, text=True, timeout=60)
            return done, out.read_text() if out.exists() else ""

    def test_outputs_the_matrix_and_the_job_count(self):
        done, output = self.run_plan(plan_value={"go_unit": [CONFIG]})
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(output, 'matrix={"include":[{"group":"go-race","shard":"1/1"}]}\njobs=1\n')
        done, output = self.run_plan(plan_value={"go_unit": []})
        self.assertEqual(output, 'matrix={"include":[]}\njobs=0\n')
        done, output = self.run_plan("--all")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn(f"jobs={plan.MAX_RACE_SHARDS + plan.FUZZ_SHARDS}\n", output)

    def test_a_broken_plan_fails_closed(self):
        for value in ("not json", {"go_unit": "some"}, {"other": []}, {"go_unit": ["example.com/x"]}):
            with self.subTest(value=value):
                done, output = self.run_plan(plan_value=value)
                self.assertEqual(done.returncode, 1)
                self.assertEqual(output, "")
                self.assertIn("release plan:", done.stderr)


if __name__ == "__main__":
    unittest.main()
