#!/usr/bin/env python3
"""Contracts of scripts/semgrep-gate.py, offline.

A scratch Git repository stands in for this one (with its own manifest,
lock and exceptions file), a scratch rules repository for the pinned rules
checkout, and a fake docker for the engine: it reports one finding per line
holding FINDING in the tree it was given, and keeps the pulled image as a
file. The real scripts/semgrep-scan.py judges both trees. Checked: both
trees pass; an uncommitted change, an untracked file and a deletion reach
both trees and an ignored file does not; an exception kept in a private-only
block for an exported file fails the public tree only; a missing rules
checkout, image or docker fails; the snapshot leaves HEAD, the index and the
files alone; and a second install fetches and pulls nothing.
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("semgrep_gate", HERE / "semgrep-gate.py")
gate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate)

BEGIN, END = "# private-only" + ":begin", "# private-only" + ":end"
IMAGE = "example/semgrep:1@sha256:" + "0" * 64
ENV = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.org", "GIT_COMMITTER_NAME": "t",
       "GIT_COMMITTER_EMAIL": "t@example.org"}

FAKE_DOCKER = textwrap.dedent('''\
    #!/usr/bin/env python3
    import json, os, sys
    from pathlib import Path
    state = Path(os.environ["FAKE_DOCKER_STATE"])
    args = sys.argv[1:]
    with open(state / "calls.log", "a") as log:
        log.write(" ".join(args[:2]) + "\\n")
    if args[:2] == ["image", "inspect"]:
        sys.exit(0 if (state / "image").exists() else 1)
    if args[0] == "pull":
        (state / "image").write_text(args[-1])
        sys.exit(0)
    mounts = {}
    for flag, value in zip(args, args[1:]):
        if flag == "-v":
            host, container = value.removesuffix(":ro").rsplit(":", 1)
            mounts[container] = Path(host)
    src, results, scanned = mounts["/src"], [], []
    for path in sorted(src.rglob("*.go")):
        rel = path.relative_to(src).as_posix()
        scanned.append(rel)
        for number, line in enumerate(path.read_text().splitlines(), 1):
            if "FINDING" in line:
                results.append({"check_id": "rules.demo.rule", "path": rel, "start": {"line": number}})
    report = {"version": "fake", "results": results, "errors": [], "paths": {"scanned": scanned}}
    (mounts["/out"] / "semgrep.json").write_text(json.dumps(report))
''')


def run_git(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True,
                          env=dict(os.environ, **ENV)).stdout.strip()


def exceptions(private_accepts_a=False):
    a = f"      {BEGIN}\n      - src/a.go: 1\n      {END}\n" if private_accepts_a else "      - src/a.go: 1\n"
    return (f"rules:\n  - id: demo.rule\n    paths:\n{a}      - src/b.go: 1\n      {BEGIN}\n      - private/p.go: 1\n      {END}\n"
            f"    statement: test findings, read and accepted by this test\n")


class Gate(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.base = Path(tempfile.mkdtemp(prefix="semgrep-gate-"))
        rules = cls.base / "rules"
        (rules / "go").mkdir(parents=True)
        (rules / "go/r.yaml").write_text("rules:\n- id: r\n  metadata:\n    category: security\n")
        run_git(rules, "init", "-q")
        run_git(rules, "add", "-A")
        run_git(rules, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "rules")
        cls.rules, cls.pin = rules, run_git(rules, "rev-parse", "HEAD")
        docker = cls.base / "docker"
        docker.write_text(FAKE_DOCKER.replace("/usr/bin/env python3", sys.executable))
        docker.chmod(0o755)
        cls.docker = str(docker)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.base, ignore_errors=True)

    def setUp(self):
        self.repo = Path(tempfile.mkdtemp(prefix="repo-", dir=self.base))
        self.state = Path(tempfile.mkdtemp(prefix="state-", dir=self.base))
        (self.state / "image").write_text(IMAGE)
        lock = {"images": {"semgrep": IMAGE},
                "semgrep_rules": {"repository": "example/rules", "commit": self.pin, "languages": ["go"]}}
        files = {
            "scripts/public-export/manifest.txt": "include src/**\ninclude .semgrep-exceptions.yaml\n"
                                                  "include .semgrepignore\ninclude scripts/ci-tools.lock.json\n",
            "scripts/ci-tools.lock.json": json.dumps(lock),
            ".semgrepignore": "# nothing\n",
            ".semgrep-exceptions.yaml": exceptions(),
            ".gitignore": "ignored/\ntest-results/\n",
            "src/a.go": "package a // FINDING\n",
            "src/b.go": "package a // FINDING\n",
            "private/p.go": "package p // FINDING\n",
        }
        for rel, text in files.items():
            (self.repo / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / rel).write_text(text)
        run_git(self.repo, "init", "-q")
        run_git(self.repo, "add", "-A")
        run_git(self.repo, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base")
        self.old = gate.ROOT, gate.export.ROOT, os.environ.get("SEMGREP_RULES"), os.environ.get("FAKE_DOCKER_STATE")
        gate.ROOT = gate.export.ROOT = self.repo
        os.environ["SEMGREP_RULES"] = str(self.rules)
        os.environ["FAKE_DOCKER_STATE"] = str(self.state)

    def tearDown(self):
        gate.ROOT, gate.export.ROOT = self.old[0], self.old[1]
        for name, value in (("SEMGREP_RULES", self.old[2]), ("FAKE_DOCKER_STATE", self.old[3])):
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = value

    def gate(self, *args, docker=None):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = gate.main([*args, "--docker", docker or self.docker, "--output", str(self.repo / "test-results/g")])
        return code, out.getvalue() + err.getvalue()

    def report(self, tree):
        return json.loads((self.repo / "test-results/g" / tree / "semgrep.json").read_text())

    def test_both_trees_pass_and_the_snapshot_is_the_working_tree(self):
        (self.repo / "src/new.go").write_text("package a\n")              # untracked, not ignored
        (self.repo / "ignored").mkdir()
        (self.repo / "ignored/x.go").write_text("package x // FINDING\n")  # ignored by Git
        status, head = run_git(self.repo, "status", "--porcelain"), run_git(self.repo, "rev-parse", "HEAD")
        code, text = self.gate()
        self.assertEqual(code, 0, text)
        self.assertIn("both trees passed", text)
        self.assertEqual(self.report("private")["paths"]["scanned"], ["private/p.go", "src/a.go", "src/b.go", "src/new.go"])
        self.assertEqual(self.report("public")["paths"]["scanned"], ["src/a.go", "src/b.go", "src/new.go"])
        self.assertEqual((run_git(self.repo, "status", "--porcelain"), run_git(self.repo, "rev-parse", "HEAD")),
                         (status, head))

    def test_an_uncommitted_finding_fails_both_trees(self):
        with open(self.repo / "src/a.go", "a") as f:
            f.write("// FINDING again\n")
        code, text = self.gate()
        self.assertEqual(code, 1, text)
        self.assertIn("the scan of the private and public tree failed", text)

    def test_a_deleted_file_is_gone_from_both_trees(self):
        # Its accepted finding disappears with it: the entry is stale in both.
        (self.repo / "src/b.go").unlink()
        code, text = self.gate()
        self.assertEqual(code, 1, text)
        self.assertIn("the scan of the private and public tree failed", text)
        self.assertIn("`demo.rule` in `src/b.go`: accepts 1, found 0", text)

    def test_a_private_only_exception_for_an_exported_file_fails_the_public_tree(self):
        (self.repo / ".semgrep-exceptions.yaml").write_text(exceptions(private_accepts_a=True))
        code, text = self.gate()
        self.assertEqual(code, 1, text)
        self.assertIn("the scan of the public tree failed", text)
        self.assertIn("| `demo.rule` | `src/a.go` | 1 | 0 / 1 |", text)

    def test_missing_inputs_fail_closed(self):
        os.environ["SEMGREP_RULES"] = str(self.base / "absent")
        code, text = self.gate()
        self.assertEqual(code, 1)
        self.assertIn("missing", text)
        self.assertIn("semgrep-gate.py install", text)
        os.environ["SEMGREP_RULES"] = str(self.rules)
        (self.state / "image").unlink()
        code, text = self.gate()
        self.assertEqual(code, 1)
        self.assertIn("is not present", text)
        code, text = self.gate(docker=str(self.base / "no-docker"))
        self.assertEqual(code, 1)
        self.assertIn("not found", text)

    def test_install_once_then_nothing(self):
        target = self.base / "cache" / "semgrep-rules"
        os.environ["SEMGREP_RULES"] = str(target)
        (self.state / "image").unlink()
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            gate.install(self.docker, url=self.rules.as_uri())
            gate.install(self.docker, url=str(self.base / "unreachable"))
        self.assertEqual(run_git(target, "rev-parse", "HEAD"), self.pin)
        lines = out.getvalue().splitlines()
        self.assertIn("fetched at", lines[0])
        self.assertIn("pulled", lines[1])
        self.assertIn("already at", lines[2])
        self.assertIn("already present", lines[3])
        self.assertEqual((self.state / "calls.log").read_text().count("pull"), 1)


if __name__ == "__main__":
    unittest.main()
