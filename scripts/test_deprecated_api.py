#!/usr/bin/env python3
"""Tests of scripts/deprecated-api.py with the pinned staticcheck on small
modules: a planted deprecated call fails, its successor passes, a platform
file is analysed by its own build, an exception needs a reason and goes
stale, and a missing tool or list is never a silent pass."""
import importlib.util
import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SPEC = importlib.util.spec_from_file_location("deprecated_api", ROOT / "scripts/deprecated-api.py")
deprecated_api = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(deprecated_api)
TOOLS = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))

DEPRECATED = 'package a\n\nimport "runtime"\n\n// Root is deprecated since Go 1.24.\nfunc Root() string { return runtime.GOROOT() }\n'
SUCCESSOR = 'package a\n\nimport "os"\n\n// Root reads the environment instead.\nfunc Root() string { return os.Getenv("GOROOT") }\n'


class DeprecatedAPI(unittest.TestCase):
    def setUp(self):
        if not (TOOLS / "staticcheck").is_file():
            self.fail(f"missing staticcheck in {TOOLS}: run scripts/install-security-tools.sh; the check never skips")
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name).resolve()
        self.write("go.mod", "module example.test/a\n\ngo 1.26\n")
        self.write("a.go", SUCCESSOR)
        self.write("scripts/deprecated-api-allow.txt", "# exceptions\n")

    def tearDown(self):
        self.temp.cleanup()

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def run_check(self, tools=TOOLS):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            code = deprecated_api.main(["--root", str(self.root), "--tools", str(tools)])
        return code, out.getvalue() + err.getvalue()

    def test_successor_passes(self):
        self.assertEqual(self.run_check(), (0, "deprecated API check passed: 1 builds, 0 accepted exceptions\n"))

    def test_planted_deprecated_call_fails(self):
        self.write("a.go", DEPRECATED)
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("a.go:6: runtime.GOROOT has been deprecated", text)

    def test_deprecated_call_in_a_test_fails(self):
        self.write("a_test.go", 'package a\n\nimport (\n\t"runtime"\n\t"testing"\n)\n\nfunc TestRoot(t *testing.T) { _ = runtime.GOROOT() }\n')
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("a_test.go:8:", text)

    def test_platform_file_is_analysed_by_its_build(self):
        # The host never builds a windows file: the windows build does.
        self.write("b_windows.go", 'package a\n\nimport "runtime"\n\nfunc winRoot() string { return runtime.GOROOT() }\n')
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("b_windows.go:5:", text)
        self.assertIn("build windows/amd64", text)

    def test_race_build_is_left_to_the_full_gate_by_name(self):
        self.write("r.go", '//go:build race\n\npackage a\n\nimport "runtime"\n\nfunc raceRoot() string { return runtime.GOROOT() }\n')
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("r.go:7:", text)
        self.assertIn("build race", text)
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            code = deprecated_api.main(["--fast", "--root", str(self.root), "--tools", str(TOOLS)])
        self.assertEqual(code, 0, err.getvalue())
        self.assertIn("r.go is left to the full gate (race build)", out.getvalue())

    def test_a_file_no_build_reaches_fails(self):
        self.write("c_plan9.go", "//go:build plan9 && arm\n\npackage a\n")
        code, text = self.run_check()
        self.assertEqual(code, 2, text)
        self.assertIn("no build analyses", text)
        self.assertIn("c_plan9.go", text)

    def test_ignored_probe_and_testdata_are_left_out(self):
        self.write("probe.go", "//go:build ignore\n\npackage main\n\nimport \"runtime\"\n\nfunc main() { _ = runtime.GOROOT() }\n")
        self.write("testdata/x.go", DEPRECATED)
        self.assertEqual(self.run_check()[0], 0)

    def test_nested_module_is_checked_too(self):
        self.write("sub/go.mod", "module example.test/sub\n\ngo 1.26\n")
        self.write("sub/s.go", DEPRECATED.replace("package a", "package sub"))
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("sub/s.go:6:", text)

    def test_a_module_git_ignores_is_left_out_and_a_tracked_one_is_not(self):
        import subprocess
        self.write("sub/go.mod", "module example.test/sub\n\ngo 1.26\n")
        self.write("sub/s.go", DEPRECATED.replace("package a", "package sub"))
        self.write(".gitignore", "sub/\n")
        subprocess.run(["git", "init", "-q", str(self.root)], check=True)
        code, text = self.run_check()
        self.assertEqual(code, 0, text)
        (self.root / ".gitignore").write_text("", encoding="utf-8")
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("sub/s.go:6:", text)

    def test_exception_needs_a_reason_and_goes_stale(self):
        self.write("a.go", DEPRECATED)
        self.write("scripts/deprecated-api-allow.txt", "a.go runtime.GOROOT -- no successor here, for the test\n")
        self.assertEqual(self.run_check(), (0, "deprecated API check passed: 1 builds, 1 accepted exceptions\n"))
        self.write("scripts/deprecated-api-allow.txt", "a.go runtime.GOROOT\n")
        self.assertEqual(self.run_check()[0], 2)
        self.write("a.go", SUCCESSOR)
        self.write("scripts/deprecated-api-allow.txt", "a.go runtime.GOROOT -- no successor here, for the test\n")
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("matches no finding", text)

    def test_missing_tool_or_list_is_an_error(self):
        code, text = self.run_check(tools=self.root / "none")
        self.assertEqual(code, 2)
        self.assertIn("missing staticcheck", text)
        (self.root / "scripts/deprecated-api-allow.txt").unlink()
        code, text = self.run_check()
        self.assertEqual(code, 2)
        self.assertIn("is missing", text)

    def test_a_package_that_does_not_compile_fails(self):
        self.write("a.go", "package a\n\nfunc Broken() int { return undefined }\n")
        code, text = self.run_check()
        self.assertEqual(code, 1, text)
        self.assertIn("must compile", text)


if __name__ == "__main__":
    unittest.main()
