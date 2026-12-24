#!/usr/bin/env python3
"""Keep versioned files free of other products' names.

The product is vendor-neutral: code identifiers, flags, API fields, the
console, the documentation and the repository's own guides never name other
gateways or reference tools. The names to look for are never versioned, so
this check names nothing itself. They come from the file named by
NEUTRAL_NAMES_FILE or from the NEUTRAL_NAMES_LIST environment variable (a CI
secret holding the same lines).
set, or --require-list): a missing secret is a configuration error, never a
pass. On a workstation without the list it says it was skipped.
Under CI a finding names the file, the line and the entry, not the matched
text, so a public CI log does not spell the names out.

File format, one entry per line:
    name <regex>            a name that must not appear (case-insensitive)
    allow <path> <regex>    a line in <path> matching <regex> may keep it

Paths that name other products on purpose may be listed, one glob per line
with the reason, in scripts/neutral-names-allowed-paths.txt, which holds no
name itself: every file they match may name other products, whatever the
private list says. The file is optional; without it no path is exempt.

Every file is read whatever its size; text that is not UTF-8 is read as
Latin-1 rather than skipped, a binary file is searched in its printable runs,
and every file name is checked.
"""
import argparse
import fnmatch
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
# The default list file, a path of the development repository only.
LIST = None
ALLOWED_PATHS = ROOT / "scripts/neutral-names-allowed-paths.txt"


def allowed_paths():
    """Globs of files that may name other products (versioned, each with its reason)."""
    if not ALLOWED_PATHS.exists():
        return []
    globs = []
    for raw in ALLOWED_PATHS.read_text(encoding="utf-8").splitlines():
        line = raw.split("#", 1)[0].strip()
        if line:
            globs.append(line)
    return globs


def file_text(data):
    """The text to search in a file's bytes. Text that is not UTF-8 is read
    as Latin-1, never skipped. A binary file (a NUL byte in its first 8 KiB)
    is searched in its printable runs of eight characters or more, as
    strings(1) shows them: a path or a name embedded in it is found, and
    compressed bytes make no chance match."""
    if b"\0" in data[:8192]:
        return "\n".join(run.decode("ascii") for run in re.findall(rb"[\x20-\x7e]{8,}", data))
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError:
        return data.decode("latin-1")


def in_ci():
    return bool(os.environ.get("CI") or os.environ.get("GITHUB_ACTIONS"))


def load_list():
    """The private list's text and where it came from, or (None, reason)."""
    named = os.environ.get("NEUTRAL_NAMES_FILE")
    if named:
        if not Path(named).is_file():
            return None, f"NEUTRAL_NAMES_FILE={named} does not exist"
        return Path(named).read_text(encoding="utf-8"), "NEUTRAL_NAMES_FILE"
    if os.environ.get("NEUTRAL_NAMES_LIST"):
        return os.environ["NEUTRAL_NAMES_LIST"], "NEUTRAL_NAMES_LIST"
    if LIST is not None and LIST.exists():
        return LIST.read_text(encoding="utf-8"), str(LIST.relative_to(ROOT))
    return None, "no list (NEUTRAL_NAMES_FILE or NEUTRAL_NAMES_LIST)"


def main(argv=None):
    parser = argparse.ArgumentParser(description="Keep versioned files free of other products' names.")
    parser.add_argument("--require-list", action="store_true", help="fail without the private list (implied under CI)")
    args = parser.parse_args(argv)
    text, source = load_list()
    if text is None:
        if args.require_list or in_ci():
            print(f"neutral names: {source}; under CI the list is required (secret NEUTRAL_NAMES_LIST)", file=sys.stderr)
            return 2
        print(f"SKIP neutral names: {source}")
        return 0
    quiet = in_ci()
    names, allowed = [], []
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        kind, _, rest = line.partition(" ")
        if kind == "name":
            names.append(rest.strip())
        elif kind == "allow":
            path, _, pattern = rest.strip().partition(" ")
            allowed.append((path, re.compile(pattern.strip(), re.I)))
    if not names:
        print("neutral names: the list is empty", file=sys.stderr)
        return 1
    pattern = re.compile("|".join(f"(?:{n})" for n in names), re.I)
    files = subprocess.run(["git", "ls-files", "-co", "--exclude-standard"], cwd=ROOT, capture_output=True, text=True, check=True).stdout.splitlines()
    exempt = allowed_paths()
    files = [f for f in files if not any(fnmatch.fnmatch(f, g) for g in exempt)]
    found = []
    for rel in files:
        path = ROOT / rel
        if not path.is_file():
            continue
        text = file_text(path.read_bytes())
        if pattern.search(rel):
            found.append(f"{rel}: the file name")
        for number, line in enumerate(text.splitlines(), 1):
            if pattern.search(line) and not any(rel == p and rx.search(line) for p, rx in allowed):
                found.append(f"{rel}:{number}" + ("" if quiet else f": {line.strip()[:120]}"))
    if found:
        print("\n".join(found), file=sys.stderr)
        print(f"neutral names: {len(found)} occurrence(s) in versioned files", file=sys.stderr)
        return 1
    print(f"neutral names OK ({len(files)} versioned files, {len(names)} names from {source})")
    return 0


def _self_test():
    import os
    import subprocess
    import sys
    import tempfile
    import unittest
    from pathlib import Path

    ROOT = Path(__file__).resolve().parent.parent

    SCRIPT = ROOT / "scripts/check-neutral-names.py"

    product = "zz" + "product"
    LIST = f"name {product}\nallow kept.md {product}-integration\n"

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
            root = repo({"a.go": f"// like {product.title()} does\n", "kept.md": f"the {product}-integration sink\n",
                         "b.md": "neutral text\n"})
            result = run(root)
            self.assertEqual(result.returncode, 1)
            self.assertIn("a.go:1", result.stderr)
            self.assertNotIn("kept.md", result.stderr)
            clean = repo({"kept.md": f"{product}-integration\n", "b.md": "neutral text\n"})
            self.assertEqual(run(clean).returncode, 0)

        def test_fails_closed_without_list(self):
            root = repo({"a.go": "package a\n"})
            self.assertEqual(run(root, env={"CI": "true"}, listed=False).returncode, 2)
            self.assertEqual(run(root, env={"GITHUB_ACTIONS": "true"}, listed=False).returncode, 2)
            result = run(root, listed=False)
            self.assertEqual(result.returncode, 0)
            self.assertIn("SKIP", result.stdout)

    suite = unittest.TestSuite([
        Mechanics('test_fails_closed_without_list'),
        Mechanics('test_name_found_and_allow_entries'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
