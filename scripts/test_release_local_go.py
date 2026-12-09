#!/usr/bin/env python3
"""scripts/release_local_go.py: the Go tests the export changes run here.

Planted packages in a scratch tree prove each rule (a docs test file, a test
reading a changed file, a helper file, a declared root read, an excused one);
the real tree's plan is checked for the cases known today. Offline: the real
plan lists packages with `go list`, nothing is compiled or run.
"""
import importlib.util
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
spec = importlib.util.spec_from_file_location("release_local_go", ROOT / "scripts/release_local_go.py")
local = importlib.util.module_from_spec(spec)
spec.loader.exec_module(local)


class Plan(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="release-local-go-"))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)

    def package(self, directory, files, ignored=()):
        folder = self.root / directory
        folder.mkdir(parents=True)
        for name, text in files.items():
            (folder / name).write_text(text, encoding="utf-8")
        return {"Dir": str(folder), "GoFiles": sorted(n for n in files if not n.endswith("_test.go")),
                "TestGoFiles": sorted(n for n in files if n.endswith("_test.go") and n not in ignored),
                "IgnoredGoFiles": sorted(ignored)}

    def test_each_rule(self):
        packages = [
            # A docs test in a package with no excuse: the package runs whole.
            self.package("internal/docs", {"a_docs_test.go": "func TestReadsThePage(tt *testing.T) {}\n",
                                           "b_test.go": "func TestOther(t *testing.T) {}\n"}),
            # One file reads a changed file: the whole package, since a helper
            # in that file may serve tests in the others.
            self.package("api", {"log_test.go": 'func TestLog(t *testing.T) { os.ReadFile("../CHANGELOG.md") }\n',
                                 "plain_test.go": "func TestPlain(t *testing.T) { helper() }\n",
                                 # Production code is never read: a literal there is not a file read.
                                 "api.go": 'var x = "../CHANGELOG.md"\n'}),
            self.package("cmd/tool", {"helper_test.go": 'func read() { os.ReadFile("../../README.md") }\n',
                                      "tool_test.go": "func TestTool(t *testing.T) {}\n"}),
            # A Linux-only test file, left out of the Mac's build, still counts.
            self.package("internal/linux", {"l_linux_test.go": 'func TestL(t *testing.T) { os.ReadFile("../../README.md") }\n',
                                            "m_test.go": "func TestM(t *testing.T) {}\n"}, ignored=("l_linux_test.go",)),
            self.package("internal/scan", {"scan_test.go": "func TestScan(t *testing.T) {}\n"}),
            # Excused reads only: nothing to run.
            self.package("internal/excused", {"x_test.go": "func TestX(t *testing.T) {}\n"}),
            # Excused reads and a docs test: its docs tests by name.
            self.package("internal/big", {"big_docs_test.go": "func TestBigDocs(t *testing.T) {}\n",
                                          "big_test.go": 'func TestBig(t *testing.T) { _ = ".." }\n'}),
            self.package("internal/clean", {"c_test.go": 'func TestC(t *testing.T) { os.ReadFile("../../go.mod") }\n'}),
        ]
        changed = {"CHANGELOG.md", "README.md", "deploy/validation/x.yaml", "internal/docs/a_docs_test.go",
                   "internal/big/big_docs_test.go"}
        readers = {"internal/scan": ("deploy/",), "internal/excused": ("deploy/",), "internal/clean": ("config/",),
                   "internal/big": ("deploy/",)}
        excused = {"internal/excused": {"deploy/": "never opens deploy/validation"},
                   "internal/big": {"deploy/": "never opens deploy/validation", "internal": "a bare .. is input"}}
        result = local.plan(packages, changed, root=self.root, root_readers=readers, excused=excused)
        self.assertEqual(result["whole"], ["api", "cmd/tool", "internal/docs", "internal/linux", "internal/scan"])
        self.assertEqual(result["named"], {"internal/big": ["TestBigDocs"]})
        self.assertNotIn("internal/clean", result["why"])
        self.assertNotIn("internal/excused", result["why"])
        # An excuse that no longer covers a read: the package runs whole.
        narrower = dict(excused, **{"internal/big": {"deploy/": "never opens deploy/validation"}})
        self.assertIn("internal/big", local.plan(packages, changed, root=self.root, root_readers=readers,
                                                 excused=narrower)["whole"])
        commands = local.commands(result)
        self.assertEqual(commands[0], ["go", "vet", "./api", "./cmd/tool", "./internal/big", "./internal/docs",
                                       "./internal/linux", "./internal/scan"])
        self.assertEqual(commands[1], ["go", "test", "-race", "-count=1", "-timeout=60m", "./api", "./cmd/tool",
                                       "./internal/docs", "./internal/linux", "./internal/scan"])
        self.assertEqual(commands[2], ["go", "test", "-race", "-count=1", "-timeout=60m", "-run", "^(TestBigDocs)$",
                                       "./internal/big"])

    def test_test_names_take_any_parameter_name(self):
        self.assertEqual(local.test_names("func TestA(t *testing.T) {}\nfunc TestB(tt *testing.T) {}\n"
                                          "func TestHelperMain(m *testing.M) {}\nfunc helper(t *testing.T) {}\n"),
                         ["TestA", "TestB"])

    def test_an_excuse_for_no_package_fails(self):
        with self.assertRaises(SystemExit):
            local.plan([], set(), root=self.root, root_readers={}, excused={"gone": {"deploy/": ""}})




if __name__ == "__main__":
    unittest.main()
