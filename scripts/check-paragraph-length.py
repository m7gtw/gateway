#!/usr/bin/env python3
"""No wall of text on a published docs page.

The documentation is read on phones as much as on desks, and a long run of
prose with no visual structure is where a reader gives up. Every page that
docs-site/navigation.mjs publishes (the user guide; engineering records the
site does not publish never count) is read as Markdown, and each prose block
is measured:

  paragraph   consecutive non-blank lines of prose, blockquotes and the
              text inside an aside (:::note ... :::) included;
  list item   one bullet or numbered item with its continuation lines,
              without its nested items, which are measured on their own.

Fenced code, tables, headings, HTML lines and aside markers are not prose
and are skipped. A code fence that never closes, or a closing marker with
text after it (which CommonMark does not accept as a close), fails too: the
rest of the page would render as one code block. A word is a whitespace-separated token with at least one
letter or digit, once link targets and HTML tags are removed, so a link
counts as its label and an arrow or dash counts as nothing.

A block over BOUND words fails, with its page, line, size and opening
words. Reader pages aim at about 60 words per paragraph, one idea each; the
bound sits at 90, the size the owner measured as too long on 2026-11-28, so
the gate leaves room for an occasional dense sentence and still refuses a
wall. A long block that must stay whole (legal wording quoted verbatim, for
example) goes in scripts/paragraph-length-allowed.txt with its reason; an
entry that no longer matches a long block fails too, so the list only holds
what it needs.
"""
import argparse
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from parameter_sources import guide_pages  # noqa: E402

ROOT = Path(__file__).resolve().parent.parent
ALLOWED = "scripts/paragraph-length-allowed.txt"
BOUND = 90

FENCE = re.compile(r"^\s*(`{3,}|~{3,})(.*)$")
ITEM = re.compile(r"^(\s*)([-*+]|\d+[.)])\s+(.*)$")
QUOTE = re.compile(r"^\s*>\s?")
LINK_TARGET = re.compile(r"\]\([^)]*\)")
TAG = re.compile(r"<[^>]+>")
WORD = re.compile(r"[A-Za-z0-9]")


def words(text):
    text = TAG.sub(" ", LINK_TARGET.sub("]", text))
    return sum(1 for token in text.split() if WORD.search(token))


def blocks(text):
    """Yields (line number, kind, text) for every prose block of a page."""
    lines = text.splitlines()
    start = 0
    if lines and lines[0].strip() == "---":
        for i in range(1, len(lines)):
            if lines[i].strip() == "---":
                start = i + 1
                break
    fence = None
    current, first, kind = [], 0, None

    def flush():
        nonlocal current, kind
        if current:
            yield first, kind, " ".join(current)
        current, kind = [], None

    for number in range(start, len(lines)):
        raw = lines[number]
        unquoted = raw
        while QUOTE.match(unquoted):
            unquoted = QUOTE.sub("", unquoted, count=1)
        match = FENCE.match(unquoted)
        if fence:
            # CommonMark: a fence closes on a run of the same character, at
            # least as long as the opening one, with nothing after it.
            if match and match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence):
                if match.group(2).strip():
                    # Text after the marker keeps the block open: the rest
                    # of the page renders as code.
                    yield number + 1, "broken fence", raw.strip()
                fence = None
            continue
        if match:
            yield from flush()
            fence = match.group(1)
            continue
        line = raw
        while QUOTE.match(line):
            line = QUOTE.sub("", line, count=1)
        stripped = line.strip()
        if not stripped or stripped.startswith(("#", "|", "<", ":::")):
            yield from flush()
            continue
        item = ITEM.match(line)
        if item:
            yield from flush()
            current, first, kind = [item.group(3)], number + 1, "list item"
            continue
        if kind is None:
            first, kind = number + 1, "paragraph"
        current.append(stripped)
    yield from flush()
    if fence:
        yield len(lines), "broken fence", f"{fence} opened and never closed"


def opening(text, count=8):
    return " ".join(text.split()[:count])


def load_allowed(root):
    """[(page, opening words, reason)] from the reviewed allow list."""
    path = root / ALLOWED
    entries = []
    if not path.exists():
        return entries
    for number, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        parts = [part.strip() for part in line.split("|")]
        if len(parts) != 3 or not all(parts):
            raise SystemExit(f"{ALLOWED}:{number}: use 'docs/<page>.md | opening words | reason'")
        entries.append(tuple(parts))
    return entries


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--report", action="store_true", help="list every long block with its size, then the count per page")
    args = parser.parse_args()
    root = args.root.resolve()
    allowed = load_allowed(root)
    used = set()
    long_blocks = []
    for rel, text in sorted(guide_pages(root).items()):
        for line, kind, body in blocks(text):
            if kind == "broken fence":
                long_blocks.append((rel, line, kind, 0, body))
                continue
            size = words(body)
            if size <= BOUND:
                continue
            match = next((e for e in allowed if e[0] == rel and " ".join(body.split()).startswith(e[1])), None)
            if match:
                used.add(match)
                continue
            long_blocks.append((rel, line, kind, size, opening(body)))
    errors = [f"{rel}:{line}: broken code fence, the rest of the page renders as code: {start}" if kind == "broken fence"
              else f"{rel}:{line}: {kind} of {size} words (bound {BOUND}): {start}..." for rel, line, kind, size, start in long_blocks]
    errors += [f"{ALLOWED}: '{e[0]} | {e[1]}' matches no block over {BOUND} words; remove it" for e in allowed if e not in used]
    if args.report:
        pages = {}
        for rel, *_ in long_blocks:
            pages[rel] = pages.get(rel, 0) + 1
        for rel, count in sorted(pages.items(), key=lambda kv: (-kv[1], kv[0])):
            print(f"{count:4d} {rel}")
        print(f"{len(long_blocks)} long blocks on {len(pages)} pages")
    if errors:
        print("\n".join(errors), file=sys.stderr)
        print("Restructure each block: short paragraphs of one idea, lists for steps and options, tables for numbers, asides for warnings.", file=sys.stderr)
        return 1
    print(f"paragraph length OK: no prose block over {BOUND} words on {len(guide_pages(root))} published pages ({len(used)} allowed)")
    return 0


def _self_test():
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
            files = {"docs-site/navigation.mjs": NAV, "docs\x2fguide.md": page, **(extra or {})}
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
                    self.assertIn("docs/" + f"guide.md:{line}:", out)
                    self.assertIn(f"{kind} of 95 words", out)

    suite = unittest.TestSuite([
        ParagraphLength('test_long_prose_fails_with_page_and_line'),
        ParagraphLength('test_short_page_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
