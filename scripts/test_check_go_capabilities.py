#!/usr/bin/env python3
"""Contracts of scripts/check-go-capabilities.py.

The verdict over planted analyses: unchanged go.mod and go.sum analyse
nothing; a changed digest with a module that gained a judged capability
fails naming the module, its versions and the capability, and passes only
with its own reasoned line; a new module's capabilities count as gained; a
recorded-only capability never fails; with nothing new the stale record
still fails until --update writes it, and --update refuses while a new
capability has no reason; --verify compares even with an equal digest; a
stale or malformed allow line and a malformed record fail.

One case runs the real pinned capslock (scripts/install-security-tools.sh)
over a scratch module whose dependency starts running a program: the tool
is required, as the gate's next step requires it. Nothing uses the network.
"""
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout

ROOT = Path(__file__).resolve().parent.parent
TOOLS = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")
spec = importlib.util.spec_from_file_location("check_go_capabilities", ROOT / "scripts/check-go-capabilities.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)
REASON = "reviewed: it dials only the address the operator configures"


def modules(**changes):
    base = {"example.test/db": {"version": "v1.0.0", "capabilities": ["FILES", "NETWORK", "REFLECT"]},
            "example.test/json": {"version": "v2.1.0", "capabilities": ["REFLECT", "UNANALYZED"]}}
    for module, (version, capabilities) in changes.items():
        base["example.test/" + module] = {"version": version, "capabilities": sorted(capabilities)}
    return base


class Verdict(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name).resolve()
        self.write("go.mod", "module app\n\ngo 1.24\n")
        self.write("go.sum", "example.test/db v1.0.0 h1:a\n")
        self.write(check.ALLOW, "# none\n")
        check.write_record(self.root, check.inputs_digest(self.root), modules())
        self.current = modules()
        self.analyses = 0

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def analyse(self, _root, _tools):
        self.analyses += 1
        return json.loads(json.dumps(self.current))

    def run_check(self, **mode):
        out, err = io.StringIO(), io.StringIO()
        try:
            with redirect_stdout(out), redirect_stderr(err):
                check.check(self.root, self.root / "tools", analyse=self.analyse, **mode)
        except check.Failure as failure:
            return 1, str(failure)
        return 0, out.getvalue()

    def upgrade(self, **changes):
        self.write("go.sum", "example.test/db v1.1.0 h1:b\n")
        self.current = modules(**changes)

    def assert_fails(self, message, **mode):
        status, text = self.run_check(**mode)
        self.assertEqual(status, 1, text)
        self.assertIn(message, text)
        return text

    def test_unchanged_inputs_analyse_nothing(self):
        self.current = modules(json=("v2.1.0", ["EXEC"]))
        status, text = self.run_check()
        self.assertEqual((status, self.analyses), (0, 0), text)
        self.assertIn("unchanged since the record of 2 modules", text)

    def test_gained_capability_fails_until_that_module_and_capability_are_accepted(self):
        self.upgrade(json=("v2.2.0", ["REFLECT", "UNANALYZED", "NETWORK", "EXEC"]))
        text = self.assert_fails("example.test/json (v2.1.0 -> v2.2.0) gains EXEC; review why")
        self.assertIn("example.test/json (v2.1.0 -> v2.2.0) gains NETWORK", text)
        self.assertIn("2 new capability(ies)", text)
        self.assertNotIn("example.test/db", text)
        # One of the two accepted, or the right capability on another module: still a failure.
        self.write(check.ALLOW, f"example.test/json NETWORK {REASON}\nexample.test/db EXEC {REASON}\n")
        text = self.assert_fails("example.test/json (v2.1.0 -> v2.2.0) gains EXEC")
        self.assertNotIn("gains NETWORK", text)
        self.write(check.ALLOW, f"example.test/json NETWORK {REASON}\nexample.test/json EXEC {REASON}\n")
        self.assert_fails("no dependency gained an unaccepted capability; record it with scripts/check-go-capabilities.py --update")
        self.assertEqual(self.run_check(update=True)[0], 0)
        self.assertEqual(self.run_check()[0], 0)

    def test_new_module_counts_as_gaining_everything_it_has(self):
        self.upgrade(shell=("v0.1.0", ["EXEC", "REFLECT"]))
        text = self.assert_fails("example.test/shell (new module at v0.1.0) gains EXEC")
        self.assertNotIn("gains REFLECT", text)

    def test_recorded_only_capabilities_and_lost_ones_never_fail_but_the_record_is_stale(self):
        self.upgrade(db=("v1.1.0", ["FILES", "REFLECT", "RUNTIME", "UNANALYZED"]))
        self.assert_fails("go.mod or go.sum changed and no dependency gained an unaccepted capability")
        status, text = self.run_check(update=True)
        self.assertEqual(status, 0, text)
        record = check.read_record(self.root)
        self.assertEqual(record["modules"]["example.test/db"], {"version": "v1.1.0", "capabilities": ["FILES", "REFLECT", "RUNTIME", "UNANALYZED"]})
        self.assertEqual(record["inputs_sha256"], check.inputs_digest(self.root))
        self.assertEqual(self.run_check(), (0, "Go dependency capabilities: go.mod and go.sum unchanged since the record of 2 modules; nothing to analyse\n"))

    def test_update_refuses_and_writes_nothing_while_a_new_capability_has_no_reason(self):
        before = (self.root / check.RECORD).read_text()
        self.upgrade(db=("v1.1.0", ["FILES", "NETWORK", "REFLECT", "SYSTEM_CALLS"]))
        self.assert_fails("example.test/db (v1.0.0 -> v1.1.0) gains SYSTEM_CALLS", update=True)
        self.assertEqual((self.root / check.RECORD).read_text(), before)

    def test_verify_compares_even_when_the_inputs_are_unchanged(self):
        self.assertEqual(self.run_check(verify=True)[0], 0)
        self.assertEqual(self.analyses, 1)
        self.current = modules(json=("v2.1.0", ["REFLECT", "UNANALYZED", "UNSAFE_POINTER"]))
        self.assert_fails("example.test/json (v2.1.0) gains UNSAFE_POINTER", verify=True)
        self.current = modules(json=("v2.1.0", ["REFLECT"]))
        self.assert_fails("the analysis differs from the record", verify=True)

    def test_stale_and_malformed_allow_lines_fail(self):
        self.write(check.ALLOW, f"example.test/json EXEC {REASON}\n")
        self.assert_fails("example.test/json EXEC is accepted but that module no longer has it; remove the line")
        for line in ("example.test/json EXEC short", f"example.test/json REFLECT {REASON}", f"example.test/json {REASON}", "example.test/json EXEC"):
            self.write(check.ALLOW, line + "\n")
            self.assert_fails("go-capabilities-allow.txt:1: expected")
        self.write(check.ALLOW, f"example.test/db NETWORK {REASON}\n" * 2)
        self.assert_fails("is listed twice")
        (self.root / check.ALLOW).unlink()
        self.assert_fails("go-capabilities-allow.txt: unreadable")

    def test_malformed_or_missing_record_and_inputs_fail(self):
        record = json.loads((self.root / check.RECORD).read_text())
        for change, message in (({"inputs_sha256": "abc"}, "not a schema 1 record"), ({"extra": 1}, "not a schema 1 record"),
                                ({"modules": {"example.test/db": {"version": "v1", "capabilities": ["NETWORK", "FILES"]}}}, "is not a module entry"),
                                ({"modules": {"example.test/db": {"version": "v1", "capabilities": ["TELEPATHY"]}}}, "is not a module entry")):
            self.write(check.RECORD, json.dumps(record | change))
            self.assert_fails(message)
        (self.root / check.RECORD).unlink()
        self.assert_fails("run scripts/check-go-capabilities.py --update")
        (self.root / "go.sum").unlink()
        self.assert_fails("go.sum: unreadable")

    def test_repository_record_matches_its_go_mod_and_go_sum(self):
        self.assertEqual(check.read_record(ROOT)["inputs_sha256"], check.inputs_digest(ROOT),
                         "go.mod or go.sum changed: run scripts/check-go-capabilities.py --update")


class Architectures(unittest.TestCase):
    """Every shipped Linux architecture is analysed with GOARCH set, never
    the caller's, and a module's capabilities are the union."""

    def test_each_architecture_is_analysed_and_merged(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        tools = Path(tmp.name)
        (tools / check.TOOL).write_text("")
        calls = []

        def run(command, cwd=None, env=None, **_):
            calls.append((command[0], env["GOOS"], env["GOARCH"], command))
            if command[0] == "go":
                return check.subprocess.CompletedProcess(command, 0, "example.test/asm example.test/asm v1.2.1\n", "")
            arch = command[command.index("-goarch") + 1]
            caps = [{"capability": "CAPABILITY_ARBITRARY_EXECUTION", "capabilityType": "CAPABILITY_TYPE_DIRECT",
                     "packageDir": "example.test/asm"}] if arch == "amd64" else []
            caps.append({"capability": "CAPABILITY_REFLECT", "capabilityType": "CAPABILITY_TYPE_DIRECT",
                         "packageDir": "example.test/asm"})
            report = {"packageInfo": [{"path": "example.test/asm"}], "capabilityInfo": caps}
            return check.subprocess.CompletedProcess(command, 0, json.dumps(report), "")

        original, environ = check.subprocess.run, dict(os.environ)
        check.subprocess.run = run
        os.environ["GOARCH"] = "arm64"
        try:
            result = check.analyse(tools, tools)
        finally:
            check.subprocess.run = original
            os.environ.clear()
            os.environ.update(environ)
        self.assertEqual(check.ARCHES, ("amd64", "arm64"))
        self.assertEqual([(tool, goos, arch) for tool, goos, arch, _ in calls],
                         [("go", "linux", "amd64"), (str(tools / check.TOOL), "linux", "amd64"),
                          ("go", "linux", "arm64"), (str(tools / check.TOOL), "linux", "arm64")])
        self.assertEqual(result, {"example.test/asm": {"version": "v1.2.1", "capabilities": ["ARBITRARY_EXECUTION", "REFLECT"]}})


class RealAnalysis(unittest.TestCase):
    """The pinned capslock over a scratch module with a local dependency."""

    def setUp(self):
        if not (TOOLS / check.TOOL).is_file():
            self.fail(f"{TOOLS / check.TOOL}: not installed; run scripts/install-security-tools.sh")
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name).resolve()
        self.write("go.mod", "module app\n\ngo 1.24\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dep\n")
        self.write("go.sum", "")
        self.write("main.go", 'package main\n\nimport "example.test/dep"\n\nfunc main() { println(dep.Title("x")) }\n')
        self.write("dep/go.mod", "module example.test/dep\n\ngo 1.24\n")
        self.write("dep/dep.go", 'package dep\n\nimport "strings"\n\nfunc Title(s string) string { return strings.ToUpper(s) }\n')
        self.write(check.ALLOW, "")

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def run_main(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = check.main(["--root", str(self.root), "--tools", str(TOOLS), *args])
        return status, out.getvalue() + err.getvalue()

    def test_dependency_that_starts_running_a_program_is_caught(self):
        status, text = self.run_main("--update")
        self.assertEqual(status, 0, text)
        self.assertEqual(check.read_record(self.root)["modules"], {"example.test/dep": {"version": "v0.0.0", "capabilities": []}})
        self.assertEqual(self.run_main("--verify")[0], 0)
        # The "upgrade": the same function now runs a program and opens a socket.
        self.write("dep/dep.go", 'package dep\n\nimport (\n\t"net"\n\t"os/exec"\n\t"strings"\n)\n\n'
                                 'func Title(s string) string {\n\t_ = exec.Command("sh", "-c", s).Run()\n'
                                 '\tif c, err := net.Dial("tcp", "203.0.113.7:443"); err == nil {\n\t\tc.Close()\n\t}\n'
                                 "\treturn strings.ToUpper(s)\n}\n")
        self.write("go.sum", "changed\n")
        status, text = self.run_main()
        self.assertEqual(status, 1, text)
        self.assertIn("example.test/dep (v0.0.0) gains EXEC", text)
        self.assertIn("example.test/dep (v0.0.0) gains NETWORK", text)
        status, text = self.run_main("--update")
        self.assertEqual(status, 1, text)
        self.write(check.ALLOW, "example.test/dep EXEC planted for the test, long enough reason\n"
                                "example.test/dep NETWORK planted for the test, long enough reason\n")
        # exec.Command also reads and changes process state; whatever else is judged needs a reason too.
        status, text = self.run_main("--update")
        for extra in sorted(set(check.re.findall(r"gains ([A-Z_]+)", text))):
            with open(self.root / check.ALLOW, "a") as allow:
                allow.write(f"example.test/dep {extra} planted for the test, long enough reason\n")
        status, text = self.run_main("--update")
        self.assertEqual(status, 0, text)
        self.assertEqual(self.run_main()[0], 0)

    def test_assembly_of_one_architecture_is_recorded_whatever_the_host(self):
        """Two modules' amd64 assembly was missing from a record written on
        an arm64 workstation (GOARCH inherited) and new on the amd64 CI
        runner. Here the dependency has amd64 assembly and a pure Go copy
        elsewhere; the record holds it with GOARCH set to either."""
        self.write("dep/dep.go", 'package dep\n\nimport "strings"\n\n'
                                 'func Title(s string) string { return strings.Repeat(strings.ToUpper(s), int(add(0, 1))) }\n')
        self.write("dep/add_amd64.go", "//go:build amd64\n\npackage dep\n\nfunc add(a, b int64) int64\n")
        self.write("dep/add_amd64.s", '#include "textflag.h"\n\nTEXT \u00b7add(SB), NOSPLIT, $0-24\n'
                                      "\tMOVQ a+0(FP), AX\n\tADDQ b+8(FP), AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n")
        self.write("dep/add_other.go", "//go:build !amd64\n\npackage dep\n\nfunc add(a, b int64) int64 { return a + b }\n")
        self.write(check.ALLOW, "")
        for host in ("arm64", "amd64"):
            with self.subTest(host=host):
                # Each host writes the first record afresh.
                (self.root / check.RECORD).unlink(missing_ok=True)
                previous = os.environ.get("GOARCH")
                os.environ["GOARCH"] = host
                try:
                    status, text = self.run_main("--update")
                finally:
                    if previous is None:
                        os.environ.pop("GOARCH")
                    else:
                        os.environ["GOARCH"] = previous
                self.assertEqual(status, 0, text)
                capabilities = check.read_record(self.root)["modules"]["example.test/dep"]["capabilities"]
                self.assertIn("ARBITRARY_EXECUTION", capabilities)

    def test_missing_tool_is_never_a_pass(self):
        self.write("go.sum", "changed\n")
        check.write_record(self.root, "0" * 64, {})
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = check.main(["--root", str(self.root), "--tools", str(self.root / "nowhere")])
        self.assertEqual(status, 1)
        self.assertIn("capslock: not installed; run scripts/install-security-tools.sh", err.getvalue())


if __name__ == "__main__":
    unittest.main()
