#!/usr/bin/env python3
"""Refuse the product's old name in versioned text.

The product is called m7gtw. Its old name was a common phrase written as a
proper name, so the check is case-sensitive: the capitalised forms below are
the old name, while the generic noun ("an AI gateway", "AI gateways") stays
free to describe the category. Every text file Git lists is read, code
comments and test fixtures included, because any of them can reach a reader.
The name is also found when a line break or several spaces split it.

What may keep the old name is listed here and nowhere else:

  HISTORY     records of what was true when they were written, by path;
  RELEASED    files whose released sections are history: everything from the
              first released version heading down. The unreleased section
              and every heading are checked;
  OTHER       files that write ANOTHER product's name ending in the same
              words, each with the exact number of occurrences. The name must
              follow a capitalised word; one more or one fewer occurrence
              fails, so a new one is a decision made here, in review.

Machine names: no earlier machine name of the product (the short name and
its variants, the hyphenated and underscored generic name, the lab folder and
its resource prefix) may appear in any versioned file, binary files included,
history and records included, in any letter case. The one exception is the
legacy domain constant of the hash chains (LEGACY below): entries sealed
before the rename verify under it.

Every file is read whatever its size; a file that is not UTF-8 text is
searched byte by byte for the machine names, and every path is checked.
"""
import argparse
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PRODUCT = "m7gtw"
OLD = re.compile(r"A[Ii][ \t\u00a0]*\n?[ \t\u00a0>#/*]*G(?:ateway|ATEWAY)\b|Gateway[ \t\u00a0]+Console")

# Path prefixes (a trailing slash means the whole directory).
HISTORY = (
    # Recorded benchmark runs: the label each run was published under.
    "docs/benchmarks/kit/gateways/",
    # This check names what it looks for.
    "scripts/check-product-name.py",
)
RELEASED = ("CHANGELOG.md", "RELEASED.md")
RELEASED_HEADING = re.compile(r"^## \[?v?\d+\.\d+")
# Path -> how many times another product's name ending in these words appears.
OTHER = {
    "internal/config/provider_presets.go": 1,
    "docs/benchmarks/unknown-spend-and-disconnects.md": 4,
    "docs-site/src/content/docs/benchmarks/unknown-spend-and-disconnects.md": 4,
    "docs-site/public/benchmarks/unknown-spend-and-disconnects.md": 4,
}
BEFORE = re.compile(r"[A-Z][A-Za-z0-9]* $")
# Earlier machine names in any letter case, assembled so this file does not
# match itself. The third-party hosts that happen to start with the generic
# name (two provider presets) and the environment variable one of them reads
# are not ours.
MACHINE = re.compile("|".join([
    "ai" + "gt?w",
    r"(?<![a-z])ai[-_]" + r"gw(?![a-z0-9])",
    "ai" + r"-gateway(?!\.(?:vercel\.sh|helicone\.ai))",
    r"\bai" + r"_gateway(?!_api_key\b)",
    "p3" + "-?proxy",
    "3" + "-proxy",
]), re.I)
MACHINE_BYTES = re.compile(MACHINE.pattern.encode(), re.I)
# The single exception: the legacy chain domain, in its constant and the test
# that pins it.
LEGACY = {
    "internal/store/chain_domain.go": re.compile(r'^\s*legacyChainDomain = "' + "ai" + r'gw\."$'),
    "internal/store/chain_domain_test.go": re.compile(r'legacyChainDomain != "' + "ai" + r'gw\." \|\| chainDomain != "m7gtw\."'),
}
SKIP_DIRS = {".git", "node_modules", "dist", "__pycache__"}


def under(rel, prefixes):
    return any(rel == p or (p.endswith("/") and rel.startswith(p)) for p in prefixes)


def scan(root, files):
    """Return the offending lines of the given files under root."""
    found, others = [], {}
    for rel in files:
        path = root / rel
        if not path.is_file():
            continue
        if MACHINE.search(rel):
            found.append(f"{rel}: the path holds an earlier machine name of the product")
        data = path.read_bytes()
        try:
            text = data.decode("utf-8")
        except UnicodeDecodeError:  # binary or not UTF-8: machine names, byte by byte
            if MACHINE_BYTES.search(data):
                found.append(f"{rel}: binary file holds an earlier machine name of the product")
            continue
        if MACHINE.search(text):
            allowed = LEGACY.get(rel)
            for number, line in enumerate(text.splitlines(), 1):
                if MACHINE.search(line) and not (allowed and allowed.search(line)):
                    found.append(f"{rel}:{number}: earlier machine name: {line.strip()[:140]}")
        if not OLD.search(text) or under(rel, HISTORY):
            continue
        lines = text.splitlines()
        released = len(lines)
        if rel in RELEASED:
            released = next((i for i, line in enumerate(lines) if RELEASED_HEADING.match(line)), len(lines))
        for match in OLD.finditer(text):
            index = text.count("\n", 0, match.start())
            line = lines[index]
            if index >= released and not line.startswith("#"):
                continue
            column = match.start() - (text.rfind("\n", 0, match.start()) + 1)
            if rel in OTHER and BEFORE.search(line[:column]):
                others[rel] = others.get(rel, 0) + 1
                continue
            found.append(f"{rel}:{index + 1}: {line.strip()[:140]}")
    for rel, expected in OTHER.items():
        got = others.get(rel, 0)
        if got != expected and (got or (root / rel).is_file()):
            found.append(f"{rel}: {got} occurrence(s) name another product ending in the old name, the allow list says {expected}; "
                         "update OTHER in scripts/check-product-name.py if that is intended")
    return found


def listed(root, walk):
    if not walk:
        try:
            done = subprocess.run(["git", "ls-files", "-co", "--exclude-standard"], cwd=root, capture_output=True, text=True)
            if done.returncode == 0:
                return done.stdout.splitlines()
        except FileNotFoundError:
            pass
    out = []
    for folder, dirs, names in os.walk(root):
        dirs[:] = [d for d in dirs if d not in SKIP_DIRS]
        out += [str((Path(folder) / n).relative_to(root)) for n in names]
    return sorted(out)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, help="check every file under this tree instead of what Git lists here")
    args = parser.parse_args()
    root = (args.root or ROOT).resolve()
    files = listed(root, walk=args.root is not None)
    if not files:
        print("product name: no files to check", file=sys.stderr)
        return 1
    found = scan(root, files)
    if found:
        print("\n".join(found), file=sys.stderr)
        print(f"product name: {len(found)} occurrence(s) of the old product name; the product is called {PRODUCT} "
              "(an AI gateway, in lowercase, is still the category)", file=sys.stderr)
        return 1
    print(f"product name OK ({len(files)} files)")
    return 0


def _self_test():
    from pathlib import Path
    import shutil
    import subprocess
    import sys
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    CHECK = ROOT / "scripts/check-product-name.py"

    OLD = "AI Gateway"

    CLEAN = {
        "README.md": "# m7gtw\n\nA self-hosted AI gateway. Other AI gateways exist.\n",
        "web/index.html": "<title>m7gtw Console</title>\n",
        "cmd/gateway/command.go": 'package main\n\nconst usage = "m7gtw, a self-hosted AI gateway"\n// AI_GATEWAY_API_KEY, preset vercel_ai_gateway, host ai-gateway.vercel.sh\n',
        # History keeps what it said.
        "docs\x2fbenchmarks/kit/gateways/x/definition.json": f'{{"display": "{OLD} c601184"}}\n',
        "CHANGELOG.md": f"# Changelog\n\n## [Unreleased]\n\n- The product is called m7gtw.\n\n## [0.0.1] - 2026-01-01\n\n- {OLD} starts.\n",
        # Another product whose name ends in the same words, counted exactly.
        "internal/config/provider_presets.go": f'package config\n\nvar p = preset("example_ai_gateway", "Example {OLD}")\n',
        "docs/benchmarks/unknown-spend-and-disconnects.md": f"| Example {OLD} | 1 |\n| Other (Sample {OLD}) | 2 |\n| Example {OLD} | 3 |\n| Other (Sample {OLD}) | 4 |\n",
    }

    def run(files):
        scratch = Path(tempfile.mkdtemp(prefix="product-name-"))
        try:
            for rel, text in files.items():
                path = scratch / rel
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(text, encoding="utf-8")
            done = subprocess.run([sys.executable, str(CHECK), "--root", str(scratch)], capture_output=True, text=True)
            return done.returncode, done.stdout + done.stderr
        finally:
            shutil.rmtree(scratch, ignore_errors=True)

    class ProductName(unittest.TestCase):

        def test_a_tree_that_says_m7gtw_passes(self):
            code, out = run(CLEAN)
            self.assertEqual(code, 0, out)
            self.assertIn("product name OK", out)

        def test_a_planted_old_name_fails_and_is_located(self):
            planted = {
                "README.md": f"# m7gtw\n\nWelcome to {OLD}.\n",
                "web/index.html": "<title>Gateway Console</title>\n",
                "web/src/components.tsx": "<span>AI GATEWAY</span>\n",
                "cmd/gateway/command.go": f'package main\n\nconst usage = "The {OLD}"\n',
                "deploy/helm/gateway/Chart.yaml": f"description: Declarative {OLD} deployment\n",
                "docs/quickstart.md": f"In {OLD}, apps call an alias.\n",
            }
            for rel, text in planted.items():
                with self.subTest(rel):
                    code, out = run({**CLEAN, rel: text})
                    self.assertEqual(code, 1, out)
                    self.assertIn(f"{rel}:", out)
                    self.assertIn("1 occurrence(s)", out)

    suite = unittest.TestSuite([
        ProductName('test_a_planted_old_name_fails_and_is_located'),
        ProductName('test_a_tree_that_says_m7gtw_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
