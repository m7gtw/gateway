"""The fuzzing step: its inventory fails closed, and a crasher fails the
step and stays as a regression input. The last test runs the real Go
fuzzer on a planted target in a scratch module; nothing of the repository
is fuzzed here."""

import contextlib
import importlib.util
import io
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("fuzz_targets", Path(__file__).with_name("fuzz-targets.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

TARGET = """package planted

import "testing"

func FuzzPlanted(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 2 {
			panic("planted: three bytes")
		}
	})
}
"""
CLEAN = """package planted

import "testing"

func FuzzClean(f *testing.F) {
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {})
}
"""


def completed(stdout="", status=0):
    return subprocess.CompletedProcess([], status, stdout, "")


class Scratch:
    def __init__(self):
        self.root = Path(tempfile.mkdtemp(prefix="fuzz-targets-"))

    def write(self, relative, text):
        path = self.root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        return path

    def close(self):
        shutil.rmtree(self.root, ignore_errors=True)


def quiet(call):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        status = call()
    return status, out.getvalue(), err.getvalue()


class Inventory(unittest.TestCase):
    def setUp(self):
        self.scratch = Scratch()
        self.addCleanup(self.scratch.close)

    def test_reads_targets_by_package_and_skips_testdata_and_node_modules(self):
        self.scratch.write("a/x_test.go", "package a\nfunc FuzzB(f *testing.F) {}\nfunc FuzzA(f *testing.F) {}\nfunc TestC(t *testing.T) {}\n")
        self.scratch.write("b/c/y_test.go", "package c\nfunc FuzzD(fz *testing.F) {}\n")
        self.scratch.write("a/testdata/z_test.go", "package z\nfunc FuzzHidden(f *testing.F) {}\n")
        self.scratch.write("web/node_modules/q/z_test.go", "package z\nfunc FuzzVendored(f *testing.F) {}\n")
        self.scratch.write("a/notatest.go", "package a\nfunc FuzzNot(f *testing.F) {}\n")
        self.assertEqual(module.source_inventory(self.scratch.root), {"a": ["FuzzA", "FuzzB"], "b/c": ["FuzzD"]})

    def test_empty_inventory_fails_closed(self):
        self.scratch.write("a/x_test.go", "package a\nfunc TestA(t *testing.T) {}\n")
        status, _, err = quiet(lambda: module.main(["--root", str(self.scratch.root)]))
        self.assertEqual(status, 1)
        self.assertIn("no fuzz target", err)

    def test_a_target_go_does_not_list_fails(self):
        self.scratch.write("a/x_test.go", "package a\nfunc FuzzA(f *testing.F) {}\nfunc FuzzB(f *testing.F) {}\n")
        with patch.object(module.subprocess, "run", return_value=completed("FuzzA\nok  a 0.1s\n")):
            with self.assertRaisesRegex(module.FuzzError, r"declare \['FuzzA', 'FuzzB'\], go test lists \['FuzzA'\]"):
                module.checked_inventory(self.scratch.root, "go")

    def test_a_listing_failure_fails(self):
        self.scratch.write("a/x_test.go", "package a\nfunc FuzzA(f *testing.F) {}\n")
        with patch.object(module.subprocess, "run", return_value=completed("build failed", 1)):
            with self.assertRaisesRegex(module.FuzzError, "go test -list failed"):
                module.checked_inventory(self.scratch.root, "go")

    def test_fuzz_time_is_whole_seconds(self):
        self.assertEqual(module.fuzz_time("20s"), "20s")
        for bad in ("0s", "20", "1m", "1.5s", "-3s", "10000s"):
            with self.assertRaises(Exception):
                module.fuzz_time(bad)


class Runs(unittest.TestCase):
    def setUp(self):
        self.scratch = Scratch()
        self.addCleanup(self.scratch.close)
        self.scratch.write("p/x_test.go", "package p\nfunc FuzzA(f *testing.F) {}\nfunc FuzzB(f *testing.F) {}\n")

    def fake_go(self, crash):
        """go test -list, then one run per target; FuzzB writes a crasher."""
        def run(command, **kwargs):
            if "-list" in command:
                return completed("FuzzA\nFuzzB\nok  p 0.1s\n")
            name = next(a for a in command if a.startswith("-fuzz=")).removeprefix("-fuzz=^").removesuffix("$")
            self.assertIn("-fuzztime=7s", command)
            self.assertIn("-parallel=2", command)
            self.assertIn("-fuzzminimizetime=5s", command)
            if crash and name == "FuzzB":
                self.scratch.write("p/testdata/fuzz/FuzzB/0123abcd", "go test fuzz v1\nstring(\"boom\")\n")
                return completed("--- FAIL: FuzzB\n    Failing input written to testdata/fuzz/FuzzB/0123abcd\nFAIL\n", 1)
            return completed("fuzz: elapsed: 7s, execs: 4321 (617/sec), new interesting: 0 (total: 3)\nPASS\n")
        return run

    def test_every_target_runs_and_passes(self):
        with patch.object(module.subprocess, "run", side_effect=self.fake_go(crash=False)):
            status, out, _ = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s", "--parallel", "2"]))
        self.assertEqual(status, 0)
        self.assertIn("fuzzing 2 targets for 7s each", out)
        self.assertIn("ok   p FuzzA: 4321 executions", out)
        self.assertIn("ok   p FuzzB: 4321 executions", out)

    def test_a_crasher_fails_names_its_file_and_the_rest_still_runs(self):
        with patch.object(module.subprocess, "run", side_effect=self.fake_go(crash=True)):
            status, out, err = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s", "--parallel", "2"]))
        self.assertEqual(status, 1)
        self.assertIn("FAIL p FuzzB", out)
        self.assertIn("ok   p FuzzA", out)
        self.assertIn("failing input kept at p/testdata/fuzz/FuzzB/0123abcd", err)
        self.assertIn("--- p/testdata/fuzz/FuzzB/0123abcd\ngo test fuzz v1\nstring(\"boom\")\n---", err)
        self.assertIn("1 of 2 targets failed: FuzzB", err)

    def test_a_new_corpus_file_fails_even_with_a_zero_exit(self):
        def run(command, **kwargs):
            if "-list" in command:
                return completed("FuzzA\nFuzzB\nok  p 0.1s\n")
            self.scratch.write("p/testdata/fuzz/FuzzA/feed", "go test fuzz v1\n")
            return completed("PASS\n")
        with patch.object(module.subprocess, "run", side_effect=run):
            status, _, err = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s"]))
        self.assertEqual(status, 1)
        self.assertIn("p/testdata/fuzz/FuzzA/feed", err)


class RealFuzzer(unittest.TestCase):
    """The real `go test -fuzz` on a scratch module: a planted crash fails
    the step, its input is kept under testdata/fuzz, and an ordinary
    `go test` then replays it and fails until the target is fixed."""

    def test_planted_crash_is_found_kept_and_replayed(self):
        scratch = Scratch()
        self.addCleanup(scratch.close)
        scratch.write("go.mod", "module planted\n\ngo 1.26\n")
        scratch.write("planted/planted_test.go", TARGET)
        scratch.write("planted/clean_test.go", CLEAN)
        env = {**os.environ, "GOTOOLCHAIN": "local", "GOFLAGS": "-mod=mod", "GOPROXY": "off"}
        with patch.dict(os.environ, env, clear=True):
            status, out, err = quiet(lambda: module.main(["--root", str(scratch.root), "--fuzztime", "5s", "--parallel", "1"]))
        self.assertEqual(status, 1, out + err)
        self.assertIn("ok   planted FuzzClean", out)
        self.assertIn("FAIL planted FuzzPlanted", out)
        kept = list((scratch.root / "planted/testdata/fuzz/FuzzPlanted").iterdir())
        self.assertEqual(len(kept), 1, kept)
        self.assertIn(f"failing input kept at planted/testdata/fuzz/FuzzPlanted/{kept[0].name}", err)
        replay = subprocess.run(["go", "test", "-count=1", "-run", "^FuzzPlanted$", "./planted"], cwd=scratch.root, env=env, text=True, capture_output=True)
        self.assertNotEqual(replay.returncode, 0)
        self.assertIn(kept[0].name, replay.stdout + replay.stderr)


if __name__ == "__main__":
    unittest.main()
