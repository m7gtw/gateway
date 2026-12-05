#!/usr/bin/env python3
"""scripts/check-sleep-budget-growth.py on planted repositories."""

import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("growth", Path(__file__).with_name("check-sleep-budget-growth.py"))
growth = importlib.util.module_from_spec(spec)
spec.loader.exec_module(growth)


class SleepBudgetGrowth(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory()
        self.root = Path(self.scratch.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "test@example.invalid")
        self.git("config", "user.name", "test")
        self.commit({"a_test.go": 2, "b_test.go": 1}, "base")
        self.base = self.git("rev-parse", "HEAD")
        self.git("update-ref", "refs/remotes/origin/main", self.base)
        self.git("checkout", "-q", "-b", "change")

    def tearDown(self):
        self.scratch.cleanup()

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, budget, message):
        path = self.root / growth.BUDGET
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(budget))
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", message)

    def check(self, **environ):
        return growth.check(self.root, environ)

    def test_a_raised_or_added_entry_fails_without_a_trailer(self):
        for budget in ({"a_test.go": 3, "b_test.go": 1}, {"a_test.go": 2, "b_test.go": 1, "c_test.go": 1}):
            with self.subTest(budget=budget):
                self.commit(budget, "more sleeps")
                failures, _ = self.check()
                self.assertEqual(len(failures), 1, failures)
                self.assertIn("raised since " + self.base[:12], failures[0])
                self.git("reset", "-q", "--hard", self.base)

    def test_a_trailer_explains_growth_and_is_printed(self):
        self.commit({"a_test.go": 3, "b_test.go": 1}, "more sleeps\n\nSleep-Budget-Growth: a real clock is under test")
        failures, notes = self.check()
        self.assertEqual(failures, [])
        self.assertIn("a real clock is under test", notes[0])
        self.assertIn("a_test.go 2 -> 3", notes[0])

    def test_an_uncommitted_raise_fails(self):
        (self.root / growth.BUDGET).write_text(json.dumps({"a_test.go": 5, "b_test.go": 1}))
        failures, _ = self.check()
        self.assertEqual(len(failures), 1, failures)

    def test_shrinking_and_removing_pass(self):
        self.commit({"a_test.go": 1}, "fewer sleeps")
        self.assertEqual(self.check(), ([], [f"sleep budget not grown since {self.base[:12]}"]))

    def test_an_explicit_base_is_used(self):
        self.commit({"a_test.go": 3, "b_test.go": 1}, "more sleeps")
        raised = self.git("rev-parse", "HEAD")
        self.assertEqual(self.check(GATEWAY_PARITY_BASE_REF=raised + "^")[0][0][:22], "time.Sleep budget rais")
        self.commit({"a_test.go": 3, "b_test.go": 1}, "unrelated")
        self.assertEqual(self.check(GATEWAY_PARITY_BASE_REF=raised)[0], [])

    def test_a_missing_base_fails_only_under_ci(self):
        self.git("update-ref", "-d", "refs/remotes/origin/main")
        self.assertEqual(self.check()[0], [])
        self.assertEqual(len(self.check(GITHUB_ACTIONS="true")[0]), 1)
        self.assertEqual(len(self.check(GATEWAY_PARITY_BASE_REF="no-such-ref")[0]), 0)
        self.assertEqual(len(self.check(GITHUB_ACTIONS="true", GATEWAY_PARITY_BASE_REF="no-such-ref")[0]), 1)

    def test_a_budget_new_since_the_base_is_noted(self):
        self.git("rm", "-q", growth.BUDGET)
        self.git("commit", "-q", "-m", "no budget")
        bare = self.git("rev-parse", "HEAD")
        self.commit({"a_test.go": 9}, "budget again")
        failures, notes = self.check(GATEWAY_PARITY_BASE_REF=bare)
        self.assertEqual(failures, [])
        self.assertIn("absent at the base", notes[0])


if __name__ == "__main__":
    unittest.main()
