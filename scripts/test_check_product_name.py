#!/usr/bin/env python3
"""scripts/check-product-name.py refuses the old product name.

A scratch tree that says m7gtw passes. The same tree with the old name
planted in a user-facing file fails and names the file and line, for each
written form. History, the generic noun and another product's name keep
passing, and each of those allowances is narrow: an unreleased changelog
entry or a heading, one more name than listed in a benchmark page and a file
outside the list all fail. The scratch trees are walked, never asked of Git.
The real repository passes. Offline, a fraction of a second.
"""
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
    "docs/benchmarks/kit/gateways/x/definition.json": f'{{"display": "{OLD} c601184"}}\n',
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

    def test_every_written_form_is_found(self):
        forms = {
            "split across lines": "Welcome to the AI\nGateway today.\n",
            "split in a comment": "// Welcome to the AI\n// Gateway today.\n",
            "two spaces": "Welcome to AI  Gateway.\n",
            "mixed case": "Welcome to Ai Gateway.\n",
            "capitals": "AI GATEWAY\n",
            "console title": "Gateway Console\n",
        }
        for name, text in forms.items():
            with self.subTest(name):
                code, out = run({**CLEAN, "docs/quickstart.md": text})
                self.assertEqual(code, 1, out)
                self.assertIn("docs/quickstart.md:", out)

    def test_the_allowances_are_narrow(self):
        compare = CLEAN["internal/config/provider_presets.go"]
        narrow = {
            # The unreleased section and every heading of the changelog are checked.
            "CHANGELOG.md": [f"# Changelog\n\n## [Unreleased]\n\n- {OLD} now does more.\n\n## [0.0.1] - 2026-01-01\n",
                             f"# Changelog\n\n## [Unreleased]\n\n## [0.0.1] - 2026-01-01\n\n### {OLD} 1.0\n"],
            # The listed file names another product, never ours by the old
            # name, and no more of them than the list says.
            "internal/config/provider_presets.go": [compare + f"// The {OLD} served 10 requests.\n",
                                                    compare + f'var q = preset("other", "Example {OLD}")\n',
                                                    "package config\n"],
            # Another product's name is allowed only in the listed files.
            "internal/config/other_presets.go": [f'var p = preset("x", "Example {OLD}")\n'],
            "README.md": [f"Example {OLD} is a provider.\n"],
        }
        compare = CLEAN["docs/benchmarks/unknown-spend-and-disconnects.md"]
        narrow.update({
            # A benchmark page names another product, never ours by the old name,
            # whatever word comes before; and no more of them than the list says.
            "docs/benchmarks/unknown-spend-and-disconnects.md": [compare + f"The {OLD} served 10 requests.\n",
                                                                 compare + f"{OLD} served 10 requests.\n",
                                                                 compare + f"Why {OLD} is faster.\n",
                                                                 compare.replace(f"| Example {OLD} | 3 |\n", "")],
            # Another product's name is allowed only in the listed files.
            "docs/benchmarks/other.md": [f"| Example {OLD} | 1 |\n"],
            "docs/providers.md": [f"Example {OLD} is a provider.\n"],
            # A generator of benchmark labels is not a recorded run.
            "docs/benchmarks/kit/scripts/gen.py": [f"display = '{OLD} build'\n"],
        })
        for rel, texts in narrow.items():
            for number, text in enumerate(texts):
                with self.subTest(f"{rel} #{number}"):
                    code, out = run({**CLEAN, rel: text})
                    self.assertEqual(code, 1, out)
                    self.assertIn(f"{rel}:", out)

    def test_the_repository_passes(self):
        done = subprocess.run([sys.executable, str(CHECK)], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)


class MachineNames(unittest.TestCase):
    """Earlier machine names are refused everywhere, binaries included,
    apart from the legacy chain domain constant and its test."""

    SHORT, LONG, UNDER, LAB, PREFIX = "ai" + "gw", "ai" + "-gateway", "ai" + "_gateway", "3" + "-proxy", "p3" + "proxy"

    def test_each_form_is_refused_anywhere(self):
        for rel, text in {
            "web/src/listPrefs.ts": f'const key = "{self.SHORT}.list.v1";\n',
            "deploy/npx/package.json": f'{{"bin": {{"{self.LONG}": "x"}}}}\n',
            "clients/python/pyproject.toml": f'packages = ["{self.UNDER}_prompts"]\n',
            "docs/notes.md": f"| moved from {self.LAB}/ |\n",
            "deploy/x.tf": f"bucket {self.PREFIX}-cache\n",
            "CHANGELOG.md": f"# Changelog\n\n## [0.0.1] - 2026-01-01\n\n- image {self.LONG}:1\n",
        }.items():
            with self.subTest(rel):
                code, out = run({**CLEAN, rel: text})
                self.assertEqual(code, 1, out)
                self.assertIn(f"{rel}:", out)
                self.assertIn("earlier machine name", out)

    def test_every_letter_case_and_variant_is_refused(self):
        short_t = "ai" + "gtw"
        for text in (f"{self.SHORT.upper()}_TOKEN=x", f"{short_t}.list", "AI" + "_GW_URL=x", "ai" + "-gw", "P3" + "Proxy",
                     "3" + "-Proxy", "AI" + "-GATEWAY", "AI" + "_GATEWAY_URL"):
            with self.subTest(text):
                code, out = run({**CLEAN, "web/src/x.ts": text + "\n"})
                self.assertEqual(code, 1, out)
                self.assertIn("earlier machine name", out)
        code, out = run({**CLEAN, "web/src/x.ts": "OPENAI" + "_GW_URL=x\nconst m = 'm7gtw'\n"})
        self.assertEqual(code, 0, out)

    def test_large_and_latin1_files_are_read(self):
        big = ("x" * 99 + "\n") * (95 << 10) + f"{self.SHORT}\n"
        code, out = run({**CLEAN, "internal/x/testdata/big.txt": big})
        self.assertEqual(code, 1, out)
        scratch = Path(tempfile.mkdtemp(prefix="product-name-latin1-"))
        try:
            for rel, text in CLEAN.items():
                (scratch / rel).parent.mkdir(parents=True, exist_ok=True)
                (scratch / rel).write_text(text, encoding="utf-8")
            (scratch / "notes.txt").write_bytes("caf\xe9 ".encode("latin-1") + self.PREFIX.upper().encode() + b"\n")
            done = subprocess.run([sys.executable, str(CHECK), "--root", str(scratch)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 1, done.stdout)
            self.assertIn("notes.txt", done.stderr)
        finally:
            shutil.rmtree(scratch, ignore_errors=True)

    def test_paths_and_binaries_are_checked(self):
        code, out = run({**CLEAN, f"deploy/{self.LONG}-x/why": "ok\n"})
        self.assertEqual(code, 1, out)
        code, out = run({**CLEAN, f"deploy/{self.SHORT}/m.wasm": "\0asm"})
        self.assertIn("the path holds", out)
        scratch = Path(tempfile.mkdtemp(prefix="product-name-bin-"))
        try:
            for rel, text in CLEAN.items():
                (scratch / rel).parent.mkdir(parents=True, exist_ok=True)
                (scratch / rel).write_text(text, encoding="utf-8")
            (scratch / "internal/x/testdata").mkdir(parents=True)
            (scratch / "internal/x/testdata/m.wasm").write_bytes(b"\0asm\xff" + self.SHORT.encode() + b"\xfe")
            done = subprocess.run([sys.executable, str(CHECK), "--root", str(scratch)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 1, done.stdout)
            self.assertIn("binary file holds", done.stderr)
        finally:
            shutil.rmtree(scratch, ignore_errors=True)

    def test_only_the_legacy_chain_constant_is_allowed(self):
        legacy = f'package store\n\nconst (\n\tchainDomain = "m7gtw."\n\tlegacyChainDomain = "{self.SHORT}."\n)\n'
        code, out = run({**CLEAN, "internal/store/chain_domain.go": legacy})
        self.assertEqual(code, 0, out)
        for rel, text in {
            "internal/store/chain_domain.go": legacy + f"// the {self.SHORT} chain\n",
            "internal/store/audit_chain.go": legacy,
        }.items():
            with self.subTest(rel):
                code, out = run({**CLEAN, rel: text})
                self.assertEqual(code, 1, out)

    def test_third_party_hosts_and_variables_pass(self):
        text = f'p("vercel_ai_gateway", "https://{self.LONG}.vercel.sh/v1", "AI_GATEWAY_API_KEY")\nh("https://{self.LONG}.helicone.ai")\n'
        code, out = run({**CLEAN, "internal/config/provider_presets_generated.go": text})
        self.assertEqual(code, 0, out)


if __name__ == "__main__":
    unittest.main()
