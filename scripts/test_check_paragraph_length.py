#!/usr/bin/env python3
"""scripts/check-paragraph-length.py refuses a wall of text.

A scratch tree with one published page of short paragraphs passes. The same
page with a long paragraph planted fails and names the page and line; so do
a long list item, a long blockquote and a long aside, and so does a code
fence that never closes or whose closing marker carries text. The same long text in
fenced code, a table row, a page the site does not publish, or behind an
allow-list entry passes; an allow-list entry that matches nothing fails. The
real repository passes. Offline, a fraction of a second.
"""
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
CHECK = ROOT / "scripts/check-paragraph-length.py"
NAV = 'export const navigation = [\n  { label: "Start", slug: "start", items: ["guide"] },\n];\nexport function pages() {}\n'
SHORT = "A short paragraph that says one thing and stops well before the bound."
LONG = " ".join(f"word{i}" for i in range(95))
PAGE = f"# Guide\n\n{SHORT}\n\n- {SHORT}\n"


def run(page, extra=None):
    scratch = Path(tempfile.mkdtemp(prefix="paragraph-length-"))
    try:
        files = {"docs-site/navigation.mjs": NAV, "docs/guide.md": page, **(extra or {})}
        for rel, text in files.items():
            path = scratch / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")
        done = subprocess.run([sys.executable, str(CHECK), "--root", str(scratch)], capture_output=True, text=True)
        return done.returncode, done.stdout + done.stderr
    finally:
        shutil.rmtree(scratch, ignore_errors=True)


class ParagraphLength(unittest.TestCase):
    def test_short_page_passes(self):
        code, out = run(PAGE)
        self.assertEqual(code, 0, out)

    def test_long_prose_fails_with_page_and_line(self):
        tokens = LONG.split()
        wrapped = "\n".join(" ".join(tokens[i:i + 10]) for i in range(0, len(tokens), 10))
        for planted, kind, line in ((LONG, "paragraph", 7), (f"- {LONG}", "list item", 7), (f"1. {LONG}", "list item", 7),
                                    (f"> {LONG}", "paragraph", 7), (f":::caution\n{LONG}\n:::", "paragraph", 8),
                                    (wrapped, "paragraph", 7)):
            with self.subTest(kind=kind, planted=planted[:12]):
                code, out = run(PAGE + "\n" + planted + "\n")
                self.assertEqual(code, 1, out)
                self.assertIn(f"docs/guide.md:{line}:", out)
                self.assertIn(f"{kind} of 95 words", out)

    def test_a_nested_item_is_measured_on_its_own(self):
        half = " ".join(f"half{i}" for i in range(50))
        code, out = run(PAGE + f"\n- {half}\n  - {half}\n")
        self.assertEqual(code, 0, out)

    def test_link_targets_and_markup_do_not_count(self):
        linked = " ".join(f"[w{i}](https://example.com/a/very/long/path/{i})" for i in range(80))
        code, out = run(PAGE + f"\n{linked} → — <span>x</span>\n")
        self.assertEqual(code, 0, out)

    def test_code_tables_and_unpublished_pages_pass(self):
        page = PAGE + f"\n```text\n{LONG}\n```\n\n| a | b |\n|---|---|\n| {LONG} | x |\n"
        code, out = run(page, {"docs/record.md": f"# Record\n\n{LONG}\n"})
        self.assertEqual(code, 0, out)

    def test_a_broken_fence_fails(self):
        for planted in ("```yaml\na: 1\n``` Then prose.\n\nMore prose.", "```sh\necho never closed"):
            with self.subTest(planted=planted[:14]):
                code, out = run(PAGE + "\n" + planted + "\n")
                self.assertEqual(code, 1, out)
                self.assertIn("broken code fence", out)
        valid = ("```yaml\na: 1\n```", "````md\n```yaml\na: 1\n```\n````", "~~~~text\nx\n~~~~", "```sh\nx\n`````",
                 "> ```sh\n> echo quoted\n> ```", "- step\n\n  ```sh\n  echo listed\n  ```")
        for fenced in valid:
            with self.subTest(valid=fenced[:14]):
                code, out = run(PAGE + "\n" + fenced + "\n\nThen prose.\n")
                self.assertEqual(code, 0, out)

    def test_allow_list_is_exact_and_stays_current(self):
        allow = {"scripts/paragraph-length-allowed.txt": "# reviewed\ndocs/guide.md | word0 word1 word2 | legal text quoted verbatim\n"}
        code, out = run(PAGE + f"\n{LONG}\n", allow)
        self.assertEqual(code, 0, out)
        self.assertIn("1 allowed", out)
        code, out = run(PAGE, allow)
        self.assertEqual(code, 1, out)
        self.assertIn("matches no block", out)
        code, out = run(PAGE + f"\n{LONG}\n", {"scripts/paragraph-length-allowed.txt": "docs/guide.md | word0\n"})
        self.assertEqual(code, 1)
        self.assertIn("opening words | reason", out)

    def test_repository_passes(self):
        done = subprocess.run([sys.executable, str(CHECK)], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)


if __name__ == "__main__":
    unittest.main()
