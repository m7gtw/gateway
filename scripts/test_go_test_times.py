#!/usr/bin/env python3
"""scripts/go-test-times.py: the race shards' record, read from a whole race round's logs. Offline."""
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/go-test-times.py"
spec = importlib.util.spec_from_file_location("go_test_times", SCRIPT)
times = importlib.util.module_from_spec(spec)
spec.loader.exec_module(times)

STAMP = "2026-12-10T12:50:20.9648191Z "


def ok(package, seconds):
    """A go test result line: the package and its time, tab-separated."""
    return "ok  \t" + package + "\t" + seconds + "s"


def log(*lines):
    return "".join(STAMP + line + "\n" for line in lines)


FIRST = log("gate: postgres: Go race round",
            ok("github.com/m7gtw/gateway/internal/config", "40.000"),
            "Go gateway group 1/2: 64 runnable functions",
            ok("github.com/m7gtw/gateway/internal/gateway", "51.705"))
SECOND = log(ok("github.com/m7gtw/gateway/ee/sso", "8.000"),
             "?   \tgithub.com/m7gtw/gateway/internal/empty\t[no test files]",
             "Go gateway group 2/2: 12 runnable functions",
             ok("github.com/m7gtw/gateway/internal/gateway", "295.621"))


class Read(unittest.TestCase):
    def test_a_whole_round_gives_every_group_and_package(self):
        self.assertEqual(times.read([FIRST, SECOND]), {
            "packages": {"github.com/m7gtw/gateway/ee/sso": 3.0, "github.com/m7gtw/gateway/internal/config": 15.0},
            "gateway_groups": {"1": 51.7, "2": 295.6}})

    def test_a_partial_failed_or_inconsistent_round_is_refused(self):
        cases = {
            "a group missing": [FIRST],
            "a group twice": [FIRST, SECOND, log("Go gateway group 2/2: 1 runnable functions",
                                                 ok("github.com/m7gtw/gateway/internal/gateway", "1.0"))],
            "a package twice": [FIRST, SECOND, log(ok("github.com/m7gtw/gateway/ee/sso", "1.0"))],
            "counts differ": [FIRST, SECOND.replace("2/2", "2/3")],
            "a failed test": [FIRST, SECOND + log("--- FAIL: TestX (0.01s)")],
            "a failed package": [FIRST, SECOND + log("FAIL\t" + "github.com/m7gtw/gateway/ee/sso" + "\t" + "1.0" + "s")],
            "a gateway result with no group": [log(ok("github.com/m7gtw/gateway/internal/gateway", "1.0"))],
        }
        for name, logs in cases.items():
            with self.subTest(case=name), self.assertRaises(times.TimesError):
                times.read(logs)


class CommandLine(unittest.TestCase):
    def test_prints_without_write_and_refuses_with_a_cause(self):
        with tempfile.TemporaryDirectory() as temporary:
            first, second = Path(temporary) / "1.log", Path(temporary) / "2.log"
            first.write_text(FIRST)
            second.write_text(SECOND)
            done = subprocess.run([sys.executable, str(SCRIPT), str(first), str(second)],
                                  capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 0, done.stderr)
            record = json.loads(done.stdout)
            self.assertEqual(record["gateway_groups"], {"1": 51.7, "2": 295.6})
            self.assertIn("go-test-times.py", record["source"])
            done = subprocess.run([sys.executable, str(SCRIPT), str(first), "--write"],
                                  capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, 1)
            self.assertIn("missing", done.stderr)

    def test_the_record_is_one_go_test_shards_reads(self):
        spec = importlib.util.spec_from_file_location("go_test_shards", ROOT / "scripts/go-test-shards.py")
        shards = importlib.util.module_from_spec(spec)
        sys.path.insert(0, str(ROOT / "scripts"))
        spec.loader.exec_module(shards)
        weights = shards.load_weights()
        self.assertTrue(weights["packages"] and weights["gateway_groups"])
        self.assertIn("go-test-times.py", json.loads(times.TIMES.read_text())["source"])


if __name__ == "__main__":
    unittest.main()
