#!/usr/bin/env python3
"""scripts/check-neutral-names.py finds the names, honours its allow lists and
fails closed.

The mechanics run on a synthetic list ("zzproduct"), so the test names no
product. When the real list is available (NEUTRAL_NAMES_FILE, the git-ignored
file, or the NEUTRAL_NAMES_LIST secret in CI), its entries are checked against
plain English that must not match, such as "One API run per target", and
against product spellings assembled from parts that must; under CI that list
is required.
"""
import importlib.util
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/check-neutral-names.py"
spec = importlib.util.spec_from_file_location("check_neutral_names", SCRIPT)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

LIST = "name zzproduct\nallow kept.md zzproduct-integration\n"


def repo(files):
    root = Path(tempfile.mkdtemp(prefix="neutral-names-"))
    (root / "scripts").mkdir()
    (root / "scripts/check-neutral-names.py").write_text(SCRIPT.read_text(encoding="utf-8"), encoding="utf-8")
    for rel, text in files.items():
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        if isinstance(text, bytes):
            path.write_bytes(text)
        else:
            path.write_text(text, encoding="utf-8")
    subprocess.run(["git", "init", "-q"], cwd=root, check=True)
    subprocess.run(["git", "add", "-A"], cwd=root, check=True)
    return root


def run(root, env=None, listed=True):
    base = {k: v for k, v in os.environ.items() if k not in ("CI", "GITHUB_ACTIONS", "NEUTRAL_NAMES_FILE", "NEUTRAL_NAMES_LIST")}
    if listed:
        base["NEUTRAL_NAMES_LIST"] = LIST
    base.update(env or {})
    return subprocess.run([sys.executable, str(root / "scripts/check-neutral-names.py")], cwd=root,
                          capture_output=True, text=True, env=base, timeout=60)


class Mechanics(unittest.TestCase):
    def test_name_found_and_allow_entries(self):
        root = repo({"a.go": "// like ZzProduct does\n", "kept.md": "the zzproduct-integration sink\n",
                     "b.md": "neutral text\n"})
        result = run(root)
        self.assertEqual(result.returncode, 1)
        self.assertIn("a.go:1", result.stderr)
        self.assertNotIn("kept.md", result.stderr)

    def test_allowed_paths_file(self):
        root = repo({"bench/page.md": "zzproduct\n", "scripts/neutral-names-allowed-paths.txt": "bench/*\n"})
        self.assertEqual(run(root).returncode, 0)

    def test_ci_log_does_not_spell_the_name(self):
        root = repo({"a.go": "// zzproduct\n"})
        result = run(root, env={"CI": "true"})
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("zzproduct", result.stderr.replace("NEUTRAL", ""))

    def test_latin1_large_and_binary_files_and_names_are_read(self):
        root = repo({"notes.txt": "caf\xe9 ZzProduct\n".encode("latin-1"),
                     "big.txt": ("x" * 99 + "\n") * (95 << 10) + "zzproduct\n",
                     "m.wasm": b"\0asm\x01\xff like zzproduct\0", "zzproduct-logo.png": b"\0PNG\xff",
                     "noise.png": b"\0PNG" + bytes(range(256)) * 64})
        result = run(root)
        self.assertEqual(result.returncode, 1)
        for found in ("notes.txt:1", f"big.txt:{(95 << 10) + 1}", "m.wasm:1", "zzproduct-logo.png: the file name"):
            self.assertIn(found, result.stderr)
        self.assertNotIn("noise.png", result.stderr)

    def test_fails_closed_without_list(self):
        root = repo({"a.go": "package a\n"})
        self.assertEqual(run(root, env={"CI": "true"}, listed=False).returncode, 2)
        self.assertEqual(run(root, env={"GITHUB_ACTIONS": "true"}, listed=False).returncode, 2)
        result = run(root, listed=False)
        self.assertEqual(result.returncode, 0)
        self.assertIn("SKIP", result.stdout)


def real_names():
    text, _ = check.load_list()
    if text is None:
        return None
    names = []
    for raw in text.splitlines():
        kind, _, rest = raw.strip().partition(" ")
        if kind == "name":
            names.append(re.compile(rest.strip(), re.I))
    return names


class RealList(unittest.TestCase):
    """Plain English stays free; product spellings are caught."""

    PLAIN = ("A single API run per target.", "One API run per target, at one dataset instant.",
             "Use one API key per team.", "one API for every app", "the new API surface")

    def setUp(self):
        self.names = real_names()
        if self.names is None:
            if check.in_ci():
                self.fail("the private names list is required under CI (secret NEUTRAL_NAMES_LIST)")
            self.skipTest("no private names list on this workstation")

    def test_plain_english_is_not_a_name(self):
        for text in self.PLAIN:
            with self.subTest(text=text):
                self.assertFalse([rx.pattern for rx in self.names if rx.search(text)])

    def test_product_spellings_are_names(self):
        one, new = "One" + " API", "new" + "-api"
        for text in (f"{one} / {new}", f"{one} ({new})", "one" + "-api", "One" + "API", new):
            with self.subTest(text=text):
                self.assertTrue(any(rx.search(text) for rx in self.names))


if __name__ == "__main__":
    unittest.main()
