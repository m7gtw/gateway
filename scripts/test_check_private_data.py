#!/usr/bin/env python3
"""scripts/check-private-data.py finds what it must and nothing else.

Every case builds a scratch tree with a synthetic private list, so the test
names no real private value. Positive cases plant each generic shape and a
private literal; negative cases keep the documented examples (AWS's example
accounts, the container home of a test image) and the allow list's lines.
It also proves the check fails closed under CI without the list, never prints
the matched text, and refuses a commit by a personal identity.
"""
import importlib.util
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/check-private-data.py"
spec = importlib.util.spec_from_file_location("check_private_data", SCRIPT)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

# Synthetic values, assembled so this file holds none of the shapes verbatim.
HOME = "/" + "Users/alice/projects/x"
LITERAL = "zz-private-" + "project-42"


class Tree:
    def __init__(self, files):
        self.dir = Path(tempfile.mkdtemp(prefix="private-data-"))
        for rel, text in files.items():
            path = self.dir / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")
        self.values = self.dir.parent / (self.dir.name + "-values.txt")
        self.values.write_text("# synthetic\n" + LITERAL + "\n", encoding="utf-8")

    def run(self, *args, env=None, values=True):
        base = {k: v for k, v in os.environ.items() if k not in ("CI", "GITHUB_ACTIONS", "PRIVATE_DATA_FILE", "PRIVATE_DATA_VALUES")}
        if values:
            base["PRIVATE_DATA_FILE"] = str(self.values)
        base.update(env or {})
        return subprocess.run([sys.executable, str(SCRIPT), "--root", str(self.dir), *args],
                              capture_output=True, text=True, env=base, timeout=60)


class GenericShapes(unittest.TestCase):
    def finds(self, text):
        return [name for _, name, _ in check.scan_text(text, check.GENERIC)]

    def test_each_shape_is_found(self):
        cases = {
            "home-path-macos": f"cd {HOME}/repo",
            "home-path-linux": "/" + "home/alice/.env",
            "machine-temp-dir": "/" + "private/tmp/run",
            "private-claude-link": "https://claude" + ".ai/artifact/abc",
            "lab-ticket": "see HOME" + "-900",
            "private-lab": "the home" + "lab tunnel",
            "personal-mail": "alice" + "@gmail.com",
            "aws-account": "arn:aws:iam::" + "987654321098" + ":role/x",
        }
        for name, text in cases.items():
            with self.subTest(name=name):
                self.assertIn(name, self.finds(text))
        self.assertIn("machine-temp-dir", self.finds("/" + "private/var/folders/x/T/run"))

    def test_documented_examples_pass(self):
        for text in ("arn:aws:iam::123456789012:role/x", "account_id: 111122223333", "/home/node/app",
                     "/home/runner/work", "/Users/Shared/data", "contact@m7gtw.com", "export TMPDIR=$TMPDIR",
                     # A system socket is no temporary directory of this machine.
                     "/" + "private/var/run/mDNSResponder"):
            with self.subTest(text=text):
                self.assertEqual(self.finds(text), [])


class Files(unittest.TestCase):
    def test_literal_and_shape_found_without_printing_them(self):
        tree = Tree({"a.go": f"// project {LITERAL}\n", "b.md": f"path {HOME}\n"})
        result = tree.run()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("a.go:1: private value #1", result.stderr)
        self.assertIn("b.md:1: home-path-macos", result.stderr)
        self.assertNotIn(LITERAL, result.stderr + result.stdout)
        self.assertNotIn("alice", result.stderr + result.stdout)

    def test_clean_tree_passes(self):
        result = Tree({"a.go": "package a\n"}).run()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("1 private values", result.stdout)

    def test_allow_list_whole_file_and_line(self):
        tree = Tree({
            "records.md": f"{LITERAL}\n",
            "c.md": f"{HOME} allowed\n{HOME} not\n",
            "scripts/private-data-allowed.txt": "records.md\nc.md allowed$\n",
        })
        result = tree.run()
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("records.md", result.stderr)
        self.assertIn("c.md:2:", result.stderr)
        self.assertNotIn("c.md:1:", result.stderr)

    def test_fails_closed_under_ci_without_the_list(self):
        tree = Tree({"a.go": "package a\n"})
        for env in ({"CI": "true"}, {"GITHUB_ACTIONS": "true"}):
            with self.subTest(env=env):
                result = tree.run(env=env, values=False)
                self.assertEqual(result.returncode, 2, result.stdout)
                self.assertIn("required", result.stderr)
        self.assertEqual(tree.run("--require-list", values=False).returncode, 2)

    def test_list_from_the_environment(self):
        tree = Tree({"a.go": f"// {LITERAL}\n"})
        result = tree.run(env={"CI": "true", "PRIVATE_DATA_VALUES": LITERAL}, values=False)
        self.assertEqual(result.returncode, 1)
        self.assertIn("a.go:1: private value #1", result.stderr)

    def test_latin1_large_and_binary_files_are_read(self):
        tree = Tree({"a.go": "package a\n"})
        (tree.dir / "notes.txt").write_bytes("caf\xe9 ".encode("latin-1") + HOME.encode() + b"\n")
        (tree.dir / "big.txt").write_text(("x" * 99 + "\n") * (95 << 10) + "bob" + "@gmail.com\n", encoding="utf-8")
        (tree.dir / "m.wasm").write_bytes(b"\0asm\x01\xff" + LITERAL.encode() + b"\0")
        (tree.dir / "noise.png").write_bytes(b"\0PNG" + bytes(range(256)) * 64)
        result = tree.run()
        self.assertEqual(result.returncode, 1)
        self.assertIn("notes.txt:1: home-path-macos", result.stderr)
        self.assertIn(f"big.txt:{(95 << 10) + 1}: personal-mail", result.stderr)
        self.assertIn("m.wasm:1: private value #1", result.stderr)
        self.assertNotIn("noise.png", result.stderr)

    def test_binary_file_names_are_checked(self):
        tree = Tree({"a.go": "package a\n"})
        (tree.dir / f"{LITERAL}.png").write_bytes(b"\0PNG\xff\xfe")
        self.assertIn(f"file name: private value #1", tree.run().stderr)

    def test_the_check_and_its_test_need_no_exception(self):
        """No line of the check or of this test holds a shape it looks for,
        so the allow list exempts neither."""
        for path in (SCRIPT, Path(__file__)):
            with self.subTest(path=path.name):
                self.assertEqual([n for n, _, _ in check.scan_text(path.read_text(encoding="utf-8"), check.GENERIC)], [])

    def test_workstation_without_list_checks_generic_shapes(self):
        tree = Tree({"a.go": f"// {LITERAL}\n", "b.md": f"{HOME}\n"})
        result = tree.run(values=False)
        self.assertEqual(result.returncode, 1)
        self.assertIn("only the generic shapes", result.stdout)
        self.assertNotIn("a.go", result.stderr)


class Commits(unittest.TestCase):
    def repo(self, email, committer=None, name="m7gtw", committer_name=None):
        tree = Tree({"a.txt": "a\n"})
        env = dict(os.environ, GIT_AUTHOR_NAME=name, GIT_AUTHOR_EMAIL=email, GIT_COMMITTER_NAME=committer_name or name,
                   GIT_COMMITTER_EMAIL=committer or email)
        for cmd in (["init", "-q", "-b", "main"], ["add", "-A"], ["-c", "commit.gpgsign=false", "commit", "-q", "-m", "first"]):
            subprocess.run(["git", *cmd], cwd=tree.dir, check=True, env=env, capture_output=True)
        return tree

    def test_neutral_identity_passes(self):
        result = self.repo("noreply@m7gtw.com").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_dependabot_through_github_web_flow_passes(self):
        bot = "49699333+dependabot[bot]@users.noreply.github.com"
        result = self.repo(bot, committer="noreply@github.com", name="dependabot[bot]", committer_name="GitHub").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_bot_address_under_another_name_is_refused(self):
        bot = "49699333+dependabot[bot]@users.noreply.github.com"
        result = self.repo(bot, name="Alice Example").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("Alice", result.stderr)

    def test_web_flow_is_never_an_author(self):
        result = self.repo("noreply@github.com", name="GitHub").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 1)
        self.assertIn("author name and address are not the project's neutral identity", result.stderr)
        self.assertNotIn("committer name", result.stderr.replace("author", ""))

    def test_personal_identity_refused(self):
        result = self.repo("alice@example.org").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 1)
        self.assertIn("author name and address are not the project's neutral identity", result.stderr)
        self.assertNotIn("alice@example.org", result.stderr)

    def test_a_personal_name_with_the_neutral_address_is_refused(self):
        result = self.repo("noreply@m7gtw.com", name="Alice Example").run("--commits", "HEAD")
        self.assertEqual(result.returncode, 1)
        self.assertIn("author name and address are not the project's neutral identity", result.stderr)
        self.assertIn("committer name and address", result.stderr)
        self.assertNotIn("Alice", result.stderr)

    def test_a_private_value_in_the_name_is_named_by_pattern(self):
        result = self.repo("noreply@m7gtw.com", name=LITERAL).run("--commits", "HEAD")
        self.assertIn("author identity: private value #1", result.stderr)
        self.assertNotIn(LITERAL, result.stderr)


if __name__ == "__main__":
    unittest.main()
