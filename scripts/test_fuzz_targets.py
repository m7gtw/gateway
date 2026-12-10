"""The fuzzing step: its inventory fails closed, and a crasher fails the
step and stays as a regression input. The last test runs the real Go
fuzzer on a planted target in a scratch module; nothing of the repository
is fuzzed here."""

import contextlib
import json
import importlib.util
import io
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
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


@contextlib.contextmanager
def fake_go(run):
    """One fake `go` for every call: the listing and the package build
    (run_in_group) and each target's run."""
    with patch.object(module.subprocess, "run", side_effect=run), patch.object(module, "run_in_group", side_effect=run):
        yield


def alive(pid):
    """Whether the process runs: a zombie waiting for its new parent to
    reap it has stopped."""
    stat = Path(f"/proc/{pid}/stat")
    if stat.parent.parent.is_dir():
        try:
            return stat.read_text().rsplit(")", 1)[1].split()[0] != "Z"
        except (FileNotFoundError, ProcessLookupError):
            # The process ended between opening and reading its stat file
            # (Linux answers ESRCH then): it is not running.
            return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    return True


def stop(pid):
    with contextlib.suppress(ProcessLookupError):
        os.kill(pid, signal.SIGKILL)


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
        with patch.object(module, "run_in_group", return_value=completed("FuzzA\nok  a 0.1s\n")):
            with self.assertRaisesRegex(module.FuzzError, r"declare \['FuzzA', 'FuzzB'\], go test lists \['FuzzA'\]"):
                module.checked_inventory(self.scratch.root, "go")

    def test_a_listing_failure_fails(self):
        self.scratch.write("a/x_test.go", "package a\nfunc FuzzA(f *testing.F) {}\n")
        with patch.object(module, "run_in_group", return_value=completed("build failed", 1)):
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
        """go test -list, the package's fuzz build, then one run per target;
        FuzzB writes a crasher."""
        def run(command, **kwargs):
            if "-list" in command:
                return completed("FuzzA\nFuzzB\nok  p 0.1s\n")
            if "-c" in command:
                return completed()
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
        with fake_go(self.fake_go(crash=False)):
            status, out, _ = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s", "--parallel", "2"]))
        self.assertEqual(status, 0)
        self.assertIn("fuzzing 2 targets for 7s each", out)
        self.assertIn("ok   p FuzzA: 4321 executions", out)
        self.assertIn("ok   p FuzzB: 4321 executions", out)

    def test_a_plan_and_a_shard_narrow_the_targets_and_never_to_nothing(self):
        plans = {}
        for name, go_unit in (("all", "all"), ("p", ["github.com/m7gtw/gateway/p"]), ("other", ["github.com/m7gtw/gateway/q"])):
            plans[name] = self.scratch.root / f"plan-{name}.json"
            plans[name].write_text(json.dumps({"go_unit": go_unit}))
        base = ["--root", str(self.scratch.root), "--fuzztime", "7s", "--parallel", "2"]
        for extra, ran in ((["--plan", str(plans["all"])], ["FuzzA", "FuzzB"]),
                           (["--plan", str(plans["p"]), "--shard", "1/2"], ["FuzzA"]),
                           (["--shard", "2/2"], ["FuzzB"])):
            with self.subTest(extra=extra), fake_go(self.fake_go(crash=False)):
                status, out, _ = quiet(lambda: module.main(base + extra))
            self.assertEqual(status, 0)
            self.assertEqual([n for n in ("FuzzA", "FuzzB") if f"p {n}: 4321 executions" in out], ran)
        # A plan without a fuzzed package, or a shard past the targets, runs
        # nothing: an error, never a pass.
        for extra in (["--plan", str(plans["other"])], ["--shard", "3/3"]):
            with self.subTest(extra=extra), fake_go(self.fake_go(crash=False)):
                status, _, err = quiet(lambda: module.main(base + extra))
            self.assertEqual(status, 1)
            self.assertIn("no target to run", err)

    def test_a_crasher_fails_names_its_file_and_the_rest_still_runs(self):
        with fake_go(self.fake_go(crash=True)):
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
            if "-c" in command:
                return completed()
            self.scratch.write("p/testdata/fuzz/FuzzA/feed", "go test fuzz v1\n")
            return completed("PASS\n")
        with fake_go(run):
            status, _, err = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s"]))
        self.assertEqual(status, 1)
        self.assertIn("p/testdata/fuzz/FuzzA/feed", err)

    def test_each_package_is_built_once_before_its_targets_under_its_own_bound(self):
        """The release gate's first push run stopped the first target after
        its 200 s with 0 executions: on a clean checkout its `go test -fuzz`
        was still compiling the instrumented package and its dependencies.
        The compile now runs first, once per package, bounded on its own."""
        self.scratch.write("q/y_test.go", "package q\nfunc FuzzC(f *testing.F) {}\n")
        calls = []
        def run(command, **kwargs):
            if "-list" in command:
                return completed("FuzzC\nok  q 0.1s\n" if command[-1] == "./q" else "FuzzA\nFuzzB\nok  p 0.1s\n")
            calls.append((command, kwargs.get("timeout")))
            if "-c" in command:
                return completed()
            return completed("fuzz: elapsed: 7s, execs: 99 (14/sec), new interesting: 0 (total: 1)\nPASS\n")
        with fake_go(run):
            status, out, _ = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s", "--build-timeout", "900"]))
        self.assertEqual(status, 0, out)
        steps = [("build " + c[-1]) if "-c" in c else next(a for a in c if a.startswith("-fuzz=")) for c, _ in calls]
        self.assertEqual(steps, ["build ./p", "-fuzz=^FuzzA$", "-fuzz=^FuzzB$", "build ./q", "-fuzz=^FuzzC$"])
        build, build_timeout = calls[0]
        self.assertEqual(build[:4], ["go", "test", "-c", "-fuzz=^Fuzz"])
        self.assertEqual(build_timeout, 900)
        self.assertTrue(all(timeout == 7 + 120 + 60 for c, timeout in calls if "-c" not in c))
        self.assertIn("built p fuzz binary in", out)

    def test_a_failed_or_stopped_build_fails_its_targets_and_the_rest_still_runs(self):
        self.scratch.write("q/y_test.go", "package q\nfunc FuzzC(f *testing.F) {}\n")
        for failure in ("status", "timeout"):
            with self.subTest(failure=failure):
                fuzzed = []
                def run(command, **kwargs):
                    if "-list" in command:
                        return completed("FuzzC\nok  q 0.1s\n" if command[-1] == "./q" else "FuzzA\nFuzzB\nok  p 0.1s\n")
                    if "-c" in command and command[-1] == "./p":
                        if failure == "timeout":
                            raise subprocess.TimeoutExpired(command, kwargs["timeout"], output=b"partial")
                        return completed("p/x_test.go:2: undefined: broken", 1)
                    if "-c" in command:
                        return completed()
                    fuzzed.append(next(a for a in command if a.startswith("-fuzz=")))
                    return completed("fuzz: elapsed: 7s, execs: 99 (14/sec)\nPASS\n")
                with fake_go(run):
                    status, out, err = quiet(lambda: module.main(["--root", str(self.scratch.root), "--fuzztime", "7s", "--build-timeout", "30"]))
                self.assertEqual(status, 1)
                self.assertEqual(fuzzed, ["-fuzz=^FuzzC$"])
                self.assertIn("FAIL  p fuzz binary", out)
                self.assertIn("FAIL p FuzzA: not run, the package's fuzz build failed", out)
                self.assertIn("2 of 3 targets failed: FuzzA, FuzzB", err)
                self.assertIn("the fuzz build was stopped after 30 s" if failure == "timeout" else "undefined: broken", err)

    def test_a_stopped_build_leaves_no_process_behind(self):
        """At the bound the whole build stops, not only `go`: a `go` that
        has started a compiler is stopped with it, and the step returns at
        once. Before, the compiler ran on, orphaned, after the step had said
        the build was stopped."""
        go = self.scratch.write("fake-go", "#!/bin/sh\nsleep 300 &\necho $! > compiler.pid\nwait\n")
        go.chmod(0o755)
        started = time.monotonic()
        built, _, output = module.build_package(self.scratch.root, str(go), "p", 1)
        compiler = int((self.scratch.root / "compiler.pid").read_text())
        self.addCleanup(stop, compiler)
        self.assertFalse(built)
        self.assertIn("the fuzz build was stopped after 1 s", output)
        # The pipes close as the killed compiler releases its files, a moment
        # before the kernel marks it exited: wait for that, bounded.
        deadline = time.monotonic() + 10
        while alive(compiler) and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertFalse(alive(compiler), "the compiler the build started still runs")
        self.assertLess(time.monotonic() - started, 60)

    def test_a_stopped_step_stops_what_it_started(self):
        """A cancelled or timed-out job sends SIGTERM and Ctrl-C sends
        SIGINT: the step ends, and so does the build or fuzzer it started
        in a process group of its own. Before, SIGTERM ended Python without
        unwinding and SIGINT never reached the group (a new session): the
        compiler or the fuzzer ran on, orphaned."""
        go = self.scratch.write("fake-go", """#!/bin/sh
case "$*" in
*-list*) printf 'FuzzA\\nFuzzB\\n'; exit 0 ;;
*" -c "*) [ "$HANG" = build ] || exit 0 ;;
esac
sleep 300 &
echo $! > "$PIDFILE"
wait
""")
        go.chmod(0o755)
        # SIGINT raises KeyboardInterrupt only when the runner did not start
        # this test with SIGINT ignored, which the child would inherit.
        launch = ("import runpy, signal, sys; signal.signal(signal.SIGINT, signal.default_int_handler); "
                  "sys.argv = sys.argv[1:]; runpy.run_path(sys.argv[0], run_name='__main__')")
        script = str(Path(__file__).with_name("fuzz-targets.py"))
        for stage in ("build", "fuzz"):
            for signum in (signal.SIGTERM, signal.SIGINT):
                with self.subTest(stage=stage, signal=signum.name):
                    pidfile = self.scratch.root / f"{stage}-{signum.name}.pid"
                    env = {**os.environ, "HANG": stage, "PIDFILE": str(pidfile)}
                    step = subprocess.Popen([sys.executable, "-c", launch, script, "--root", str(self.scratch.root),
                                             "--go", str(go), "--fuzztime", "7s"],
                                            env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                    self.addCleanup(stop, step.pid)
                    written = lambda: pidfile.exists() and pidfile.read_text().endswith("\n")
                    deadline = time.monotonic() + 30
                    while not written() and step.poll() is None and time.monotonic() < deadline:
                        time.sleep(0.05)
                    self.assertTrue(written(), f"the {stage} step never started its child")
                    child = int(pidfile.read_text())
                    self.addCleanup(stop, child)
                    os.kill(step.pid, signum)
                    status = step.wait(timeout=30)
                    self.assertNotEqual(status, 0)
                    if signum == signal.SIGTERM:
                        self.assertEqual(status, 128 + signal.SIGTERM)
                    deadline = time.monotonic() + 10
                    while alive(child) and time.monotonic() < deadline:
                        time.sleep(0.05)
                    self.assertFalse(alive(child), f"the {stage} child still runs after {signum.name}")

    def test_build_bound_is_whole_seconds(self):
        self.assertEqual(module.build_seconds("1200"), 1200)
        for bad in ("0", "-1", "1.5", "20s", "100000"):
            with self.assertRaises(Exception):
                module.build_seconds(bad)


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
