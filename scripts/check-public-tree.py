#!/usr/bin/env python3
"""Rules every file of the public repository keeps.

Runs over the public tree: in the public repository's CI on every push, and in
this repository on the tree scripts/export-public.py builds before anything
leaves. A finding names the file, the line and the rule; it fails the run.

Rules for every text file:
  internal-records   a reference to the private records folder, the tracker
                     or the operating guide, which do not exist in public
  private-marker     a private-only block the export should have removed
  portuguese-quote   a quoted sentence in Portuguese (an owner quote) in
                     Markdown or in a code comment; the public files are
                     English (product data, such as a Portuguese prompt in a
                     test or a dataset, is not a comment and is not checked)
  dangling-link      a relative Markdown link to a file the tree does not hold
  task-id            a task ID (T900, T900.001, F-T900-01) on any line:
                     comments, strings, descriptions and data describe the
                     code, never the task that prompted it
  adr-ref            a numbered design record (ADR 0900) or an item label of a
                     review, audit or design cited as the reason ("Review D2:",
                     "(review L6)", "W1/W2", "(G8)", "design C4"): the records
                     are not published
  process-word       an owner attribution ("(owner, 2026-...)", "owner
                     decision"), "integrator", "coordinator", "lane"
  missing-path       a repository path (docs/x.md, scripts/y.py ...) the tree
                     does not hold, outside test files and their fixtures
  public-history     in CHANGELOG.md and RELEASED.md: costs, device or host
                     names of the maintainers' machines
  machine-name       a maintainer's machine named as where something ran
  local-time         a local time stamp or offset ("Last updated", -03:00,
                     a fixed zone three hours behind UTC): the public tree
                     states times in UTC
  empty-section      a Markdown heading with no text before the next heading
                     of its level (what a removed private-only block leaves)

Every file Git lists is read, whatever its extension, unless a NUL byte in
its first 8 KiB marks it binary; text that is not UTF-8 is read as Latin-1
rather than skipped. Every path is checked too:
  task-id, process-name  a task ID or process vocabulary in a file name
  private-path           a path of the private records (the records folder,
                         design records, evidence, tracker, operating guide)

scripts/public-tree-allowed.txt lists reviewed exceptions, "<glob> <rule>"
per line with the reason above it (tooling that must name the private paths
it skips, for instance). The contributor guide's rules have no exceptions.

Rules for AGENTS.md, every area guide (an AGENTS.md below the root) and
every skills/*/SKILL.md (agent guidance is engineering rules only):
  agents-process     owner attributions, task IDs, lanes, the queue, the board,
                     checkpoints, agent products used as process
  agents-portuguese  any Portuguese word
  unlinked-guide     an area guide the root AGENTS.md does not link to: the
                     root guide is where a reader learns that it exists

The patterns are assembled from parts so this file does not match itself.
"""
import argparse
import fnmatch
import posixpath
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

RECORDS = re.compile("|".join([
    r"docs/" + r"internal",
    r"\btasks" + r"\.md\b",
    r"task-" + r"(?:details|history)\.md",
    r"OPERATIONS" + r"\.md",
    r"docs/" + r"delivery\.md",
    r"docs/" + r"evidence\b",
]))
MARKER = re.compile(r"private-only" + r":(?:begin|end)")
# Portuguese function words that English text does not use.
PT_WORDS = (r"não|nao|sim|faça|faca|vamos|quero|aceito|também|tambem|então|entao|isso|essa|esse|"
            r"você|voce|está|são|já|só|pra|para|uma|um|que|de|da|em|na|"
            r"por|mais|tudo|tem|ter|houver|deixe|coisa|gente|agora|ainda|aqui|seguir|linha|padrão")
PT_WORD = re.compile(r"(?<![\w-])(?:" + PT_WORDS + r")(?![\w-])", re.I)
# A word with a Portuguese-only letter (ã, õ, ç) or ending (-ção, -ções).
PT_LETTER = re.compile(r"\w*(?:ção|ções|ã|õ|ç)\w*", re.I)
QUOTED = re.compile(r"\"([^\"\n]{6,})\"|“([^”\n]{6,})”")
LINK = re.compile(r"\[[^\]\n]*\]\((?!https?:|mailto:|#|/|<)([^)\s#]+)(?:#[^)\s]*)?\)")
AGENTS_PROCESS = re.compile("|".join([
    r"\(owner\b", r"\bthe owner\b", r"\bowner(?:'s)? (?:decision|rule|asked|said|approved|run|policy)", r"\bowner:",
    r"(?<![A-Za-z0-9])[Tt]\d{3}(?:[._-]?\d{3})?(?![0-9])", r"\blanes?\b", r"\bqueue board\b", r"\bkanban\b",
    r"\bcheckpoint\b", r"\bintegrator\b", r"\bhandoff\b",
    r"(?i:\breview rounds?\b)", r"(?i:\bindependent review\b)", r"(?i:\bconfront)", r"(?i:\b(?:implementation|internal|control|execution|inventory) slices?\b)", r"(?i:\bone (?:implemented )?slice\b)", r"(?i:\bbranch integration\b)",
    r"(?i:\baccepted (?:child )?evidence\b)", r"(?i:\btask regressions?\b)", r"(?i:\bdesign records?\b)", r"(?i:\bleaf\b)",
    r"(?i:\b[Rr]\d{2,3}\b)", r"(?i:\bfrozen (?:integration|delivery) candidate\b)", r"(?i:\btask details\b)",
    r"\b(?:Claude|Codex|Fable|Opus|Sonnet|Cursor)\b", r"\busage limit\b",
    # inspecting the reference products is how the project is run, not an
    # engineering rule
    r"(?i:\breference[- ](?:images?|containers?)\b)", r"(?i:\binspect(?:ions?)? (?:of )?the (?:pinned )?reference\b)",
]))
COMMENT = re.compile(r"^\s*(?://|#|\*|/\*|<!--)|\s//\s")
# A task ID in any case and next to any separator (T900, t901_fix, T900.001,
# pre_t902, &t903id001), inside a camelCase identifier (TestT904Budget), or a
# finding ID (F-T900-01).
TASK_ID = re.compile(r"(?<![A-Za-z0-9])[Tt]\d{3}(?:[._-]?\d{3})?(?![0-9])|(?<=[a-z])T\d{3}(?:\d{3})?(?=[A-Z_]|\b)|\bF-T\d{3}-")
# Design records and the rows of the reference inventory: ADR numbers and
# paths, the inventory's row IDs (LF-0012), a design's sections (section
# sign and number, S9 of the design, (S99)), and the item labels of a review,
# an audit or a design cited as a reason.
ADR_REF = re.compile("|".join([
    r"\b(?:internal )?ADRs? \d{3,4}\b",
    r"\bdocs/" + r"adr/",
    r"\b(?:LF|OP|ML|DD)-\d{4}\b",
    "§" + r"\s?\d",
    r"\bS\d{1,2}[a-z]?\b,? (?:of the design|items|slice|follow-up)\b",
    r"\(S(?!3[,)])\d{1,2}[a-z]?[),;:]",
    r"\bthe design's\b",
    r"(?<![\w.])S\d{1,2}\.\d\b", r"\bS\d[ab]\b",
    r"(?:^|//|#|\*)\s*(?:[A-Z]\d{1,2}/)?S\d{1,2}[a-z]?[:,]\s",
    # an audit's item label opening a comment or a test title (L11:, C2/D4:)
    r"(?:^|//|#|\*|test\([\"`])\s*[A-GI-UW-Z]\d{1,2}(?:/[A-Z]\d{1,2})*(?: [A-Z]\d{1,2})*:\s",
    # item labels in parentheses ((G8), (L14-L18)); not (S3), (H2), (P99), (V1)
    r"\((?:[A-GI-OQRT-UW-Z]\d{1,2}(?:-[A-Z]?\d{1,2})?(?:, )?)+\)",
    # a review's item cited as the reason: "Review D2:", "(review L6)",
    # "reviews D1-D3", "review v6b item 6", "(docs/x.md, review v6"; a
    # product's "review v2" (a feature version) is not one
    r"(?i:\breviews?)\s+(?:(?i:v)\d+[a-z]?\s+)?(?:(?i:items?)\s+\d|[A-Z]\d{1,2}\b)",
    r"(?i:\breview v\d+[a-z])\b", r",\s*(?i:review) v\d+\b",
    # item labels joined by slashes (W1/W2/D6); versions (V1/V2), HTTP
    # versions (H2/H3) and percentiles (P50/P99) are not
    r"(?<![\w/.-])[A-GI-OQ-UW-Z]\d{1,2}(?:/[A-GI-OQ-UW-Z]\d{1,2})+(?![\w/])",
    # an item label after a sentence or a parenthesis (". C3: the token")
    r"(?:[.;]\s+|\()[A-GI-RT-UW-Z]\d{1,2}(?:/[A-Z]\d{1,2})*:\s",
    r"\bdesign [A-Z]\d{1,2}\b",
    # a section of a research document cited by name ("notes.md C.1")
    r"\b[\w-]+\.md [A-Z]\.\d+\b",
]))
# "(S3)" names Amazon S3 beside storage words; elsewhere it is a design's
# section.
S3_SECTION = re.compile(r"\(S3\)")
S3_STORAGE = re.compile(r"(?i)\b(?:aws|amazon|buckets?|objects?|storage|blobs?|gcs|azure|minio|r2|uploads?|bedrock|archives?|exports?)\b")
# Owner attributions in every form, and the vocabulary of how the project is
# run: review rounds, confrontations with the references, inventory slices,
# integration of branches, lanes.
PROCESS = re.compile("|".join([
    r"\(owner(?:,? \d{4}-\d{2}| decisions?\b|,\s*$|\):|;)",
    r"\bowner decisions?\b",
    r"\bowner,? (?:of )?\d{4}-\d{2}",
    r"\bthe owner'?s (?:decisions?|rules?|runs?|key file|choice|call|request)\b",
    r"\bowner rules?\b",
    r"\bthe owner (?:allowed|moved|decided|asked|approved|said|chose|wants|requested)\b",
    r"\bintegrator\b", r"\bcoordinator\b", r"\blanes?\b",
    r"\breview (?:rounds?|fix(?:es)?|findings?)\b",
    r"\b(?:independent|adversarial) review\b",
    r"\bindependent(?:ly)?[ _-]?review(?:ed|er|ers)?", r"\bindependent (?:\w+ ){1,3}review\b",
    r"\bconfront(?:ed|ing|ation|ations|s)?\b",
    r"\binventory slices?\b", r"\binternal slices?\b",
    r"\bbranch integration\b", r"\baccepted child\b", r"\btask regressions?\b",
    # The last group of a GitHub advisory ID (GHSA-xxxx-xxxx-r942) is not a
    # review round.
    r"\b[Rr]\d{2,3}[ _-]?[Rr]eview", r"(?<!GHSA-[2-9cfghjmpqrvwx]{4}-[2-9cfghjmpqrvwx]{4}-)\b[Rr]\d{2,3}\b",
    r"\(owner policy\b", r"\bowner policy of\b", r"\bthe owner'?s (?:\w+ )?decisions\b",
    r"\b(?:the|our) owner'?s (?:organi[sz]ation|account|machine|disk|computer|subscription|workspace)\b",
    r"\b(?:other|reference|competing) gateways'? (?:code|source)\b",
]), re.I)
# File and directory names: a task ID, a review round or confrontation, an
# inventory slice (s7_open, s12.ts) or a review round number (r69-, _r71_).
PROCESS_NAME = re.compile("|".join([
    r"independent[_-]?review", r"[_-]review(?=[_.-])", r"[a-z]Review\.(?:test|fixture)",
    r"\.review\.", r"confront", r"(?:^|[/_.-])[sr]\d{1,3}(?=[_.-])",
]), re.I)
REPO_PATH = re.compile(r"(?<![\w./-])((?:docs|scripts|internal|deploy|web|cmd|ee|api|clients|skills|site|media|extensions|config|release|docs-site)/[\w./-]*\.(?:md|py|sh|go|json|ya?ml|mjs|ts|tsx|txt|toml|tf|css|html))\b")
TEST_FILE = re.compile(r"(?:_test\.go|(?:^|/)test_[^/]*\.py|\.test\.mjs|\.spec\.mjs)$|(?:^|/)(?:testdata|tests)/")
HISTORY_FILES = {"CHANGELOG.md", "RELEASED.md"}
PRIVATE_HISTORY = re.compile(r"US\$|\bmac ?mini\b|\bM\d Pro\b|\bMacBook\b|\bhome-?lab\b", re.I)
# A machine of the maintainers named as the place something was measured, and
# a local-time stamp (the public tree states times in UTC or not at all).
MACHINE = re.compile(r"\bApple M\d\b|\bM\d (?:Pro|Max|Ultra)\b|\bmac ?mini\b|\bMacBook\b|\breference host\b", re.I)
LOCAL_STAMP = re.compile("|".join([
    r"\d{2}:\d{2}[+-]\d{2}:\d{2} \(UTC[+-]\d+\)", r"\*\*Last updated:\*\*", r"[+-]0[1-9]:00 \(UTC",
    # the maintainers' offset in a time stamp, and a fixed zone three hours
    # behind UTC
    r"[T ]\d{2}:\d{2}(?::\d{2})?(?:\.\d+)?-03:?00\b",
    r"FixedZone\([^)]*-\s*(?:3\s*\*\s*60\s*\*\s*60|3\s*\*\s*3600|10800)\s*\)",
]))
# Paths of the private records, refused as file or directory names.
PRIVATE_PATH = re.compile(r"(?:^|/)docs/(?:" + "internal|adr|evidence|delivery\\.md|task-" + r"(?:details|history)\.md)(?:/|$)|(?:^|/)(?:tasks|OPERATIONS)\.md$")
HEADING = re.compile(r"^(#{1,6})\s")
SLASH_COMMENTS = {".go", ".ts", ".tsx", ".js", ".mjs", ".css", ".rs"}
HASH_COMMENTS = {".py", ".sh", ".yaml", ".yml", ".toml", ".tf", ".txt", ".tpl", ".gitignore", ".dockerignore", ".npmrc"}
DOCSTRING = ('"' * 3, "'" * 3)


ALLOWED = Path("scripts/public-tree-allowed.txt")



def generated(root, path):
    """A path Git ignores is a build output (web/bundle-report.json): a tree
    without that build does not hold it, and naming it is no broken link.
    Outside a Git checkout nothing counts as generated."""
    result = subprocess.run(["git", "-C", str(root), "check-ignore", "-q", "--no-index", path],
                            capture_output=True)
    return result.returncode == 0

def portuguese_quote(line):
    for m in QUOTED.finditer(line):
        text = m.group(1) or m.group(2)
        words = re.findall(r"[^\W\d_]+", text)
        if len(words) < 2:
            continue
        hits = len(PT_WORD.findall(text)) + len(PT_LETTER.findall(text))
        if hits >= 2 and hits * 3 >= len(words):
            return True
    return False


def tree_files(root):
    """Every file of the tree, as Git lists them when the tree is a checkout
    (ignored build outputs are not part of it), every file otherwise."""
    rels = None
    if (root / ".git").exists():
        done = subprocess.run(["git", "ls-files", "-co", "--exclude-standard"], cwd=root, capture_output=True, text=True)
        if done.returncode == 0:
            rels = sorted(done.stdout.splitlines())
    if rels is None:
        rels = sorted(p.relative_to(root).as_posix() for p in root.rglob("*") if p.is_file())
    for rel in rels:
        path = root / rel
        parts = Path(rel).parts
        if path.is_file() and ".git" not in parts and "node_modules" not in parts:
            yield rel


def decode(data):
    """The text of a file, or None for a binary one (a NUL byte in its
    first 8 KiB). Text that is not UTF-8 is read as Latin-1, so no byte is
    skipped."""
    if b"\0" in data[:8192]:
        return None
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError:
        return data.decode("latin-1")


def text_files(root):
    """Every text file of the tree (see tree_files), whatever its extension
    or size."""
    for rel in tree_files(root):
        text = decode((root / rel).read_bytes())
        if text is not None:
            yield rel, text


def load_allowed(root):
    path = root / ALLOWED
    entries = []
    if path.is_file():
        for raw in path.read_text(encoding="utf-8").splitlines():
            line = raw.strip()
            if line and not line.startswith("#"):
                glob, _, rule = line.partition(" ")
                entries.append((glob, rule.strip()))
    return entries


def check_text(rel, text, root, allowed=()):
    def ok(rule):
        return any(fnmatch.fnmatch(rel, g) and r == rule for g, r in allowed)
    findings = []
    markdown = rel.endswith(".md")
    for number, line in enumerate(text.splitlines(), 1):
        if RECORDS.search(line) and not ok("internal-records"):
            findings.append(f"{rel}:{number}: internal-records")
        if MARKER.search(line) and not ok("private-marker"):
            findings.append(f"{rel}:{number}: private-marker")
        if (markdown or COMMENT.search(line)) and portuguese_quote(line) and not ok("portuguese-quote"):
            findings.append(f"{rel}:{number}: portuguese-quote")
        if rel.endswith(".md"):
            for target in LINK.findall(line):
                resolved = (root / rel).parent / target
                if not resolved.exists():
                    findings.append(f"{rel}:{number}: dangling-link {target}")
    test_file = bool(TEST_FILE.search(rel))
    for number, line in enumerate(text.splitlines(), 1):
        if TASK_ID.search(line) and not ok("task-id"):
            findings.append(f"{rel}:{number}: task-id")
        if ADR_REF.search(line) and not ok("adr-ref"):
            findings.append(f"{rel}:{number}: adr-ref")
        if PROCESS.search(line) and not ok("process-word"):
            findings.append(f"{rel}:{number}: process-word")
        if not test_file and not ok("missing-path"):
            for path in REPO_PATH.findall(line):
                if not ((root / path).exists() or ((root / rel).parent / path).exists() or generated(root, path)):
                    findings.append(f"{rel}:{number}: missing-path {path}")
        if rel in HISTORY_FILES and PRIVATE_HISTORY.search(line):
            findings.append(f"{rel}:{number}: public-history")
        if MACHINE.search(line) and not ok("machine-name"):
            findings.append(f"{rel}:{number}: machine-name")
        if LOCAL_STAMP.search(line) and not ok("local-time"):
            findings.append(f"{rel}:{number}: local-time")
        if S3_SECTION.search(line) and not S3_STORAGE.search(line) and not ok("adr-ref"):
            findings.append(f"{rel}:{number}: adr-ref")
    if markdown and not ok("empty-section"):
        findings += empty_sections(rel, text)
    return findings


def empty_sections(rel, text):
    """Headings followed by a heading of the same or a higher level (or the
    end) with no text between them, outside code fences."""
    findings, fence, open_heading = [], False, None
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith("```"):
            fence = not fence
            open_heading = None
            continue
        if fence:
            continue
        m = HEADING.match(line)
        if m:
            level = len(m.group(1))
            if open_heading and level <= open_heading[0]:
                findings.append(f"{rel}:{open_heading[1]}: empty-section")
            open_heading = (level, number)
        elif line.strip():
            open_heading = None
    if open_heading:
        findings.append(f"{rel}:{open_heading[1]}: empty-section")
    return findings


def check_name(rel, allowed=()):
    """A file or directory name never carries a task ID or process vocabulary."""
    def ok(rule):
        return any(fnmatch.fnmatch(rel, g) and r == rule for g, r in allowed)
    findings = []
    if TASK_ID.search(rel) and not ok("task-id"):
        findings.append(f"{rel}: task-id (file name)")
    if PROCESS_NAME.search(rel) and not ok("process-name"):
        findings.append(f"{rel}: process-name (file name)")
    if PRIVATE_PATH.search(rel):
        findings.append(f"{rel}: private-path (file name)")
    return findings


def check_agents(text, rel="AGENTS.md"):
    findings = []
    for number, line in enumerate(text.splitlines(), 1):
        for m in AGENTS_PROCESS.finditer(line):
            findings.append(f"{rel}:{number}: agents-process {m.group(0)!r}")
            break
        if PT_LETTER.search(line) or re.search(r"(?<![\w-])(?:não|faça|vamos|quero|aceito|você|então)(?![\w-])", line, re.I):
            findings.append(f"{rel}:{number}: agents-portuguese")
    return findings


def area_guides(base):
    """Every AGENTS.md below base (relative paths), not base/AGENTS.md
    itself."""
    return [rel for rel in tree_files(base) if rel.endswith("/AGENTS.md")]


def unlinked_guides(guide_text, guides):
    """The area guides the root AGENTS.md does not link to."""
    linked = {posixpath.normpath(target) for target in LINK.findall(guide_text)}
    return [f"{rel}: unlinked-guide (not linked from AGENTS.md)" for rel in guides if rel not in linked]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="the public tree (default: this checkout)")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    findings, scanned = [], 0
    allowed = load_allowed(root)
    for rel in tree_files(root):
        findings += check_name(rel, allowed)
    for rel, text in text_files(root):
        scanned += 1
        findings += check_text(rel, text, root, allowed)
    agents = root / "AGENTS.md"
    if not agents.is_file():
        findings.append("AGENTS.md: missing (the public contributor guide)")
    else:
        text = agents.read_text(encoding="utf-8")
        findings += check_agents(text)
        # Area guides: engineering only, and each one listed in the root
        # guide, which is where a reader learns that it exists.
        guides = area_guides(root)
        findings += unlinked_guides(text, guides)
        for rel in guides:
            findings += check_agents((root / rel).read_text(encoding="utf-8"), rel)
    # Public skills are agent guidance too: engineering only.
    for skill in sorted(root.glob("skills/*/SKILL.md")):
        rel = skill.relative_to(root).as_posix()
        findings += check_agents(skill.read_text(encoding="utf-8"), rel)
    if findings:
        print("\n".join(findings), file=sys.stderr)
        print(f"public tree: {len(findings)} finding(s)", file=sys.stderr)
        return 1
    print(f"public tree OK ({scanned} files)")
    return 0


def _self_test():
    import subprocess
    import sys
    import tempfile
    import unittest
    from pathlib import Path

    ROOT = Path(__file__).resolve().parent.parent

    SCRIPT = ROOT / "scripts/check-public-tree.py"

    RECORDS = "docs/" + "internal/notes.md"

    BEGIN = "<!-- private-only" + ":begin -->"

    GUIDE = "# Guide\n\n1. **Rule.** Mutable shared state has an owner and a bound.\n"

    def tree(files):
        root = Path(tempfile.mkdtemp(prefix="public-tree-"))
        files.setdefault("AGENTS.md", GUIDE)
        for rel, text in files.items():
            path = root / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")
        return root

    def run(root, *args):
        return subprocess.run([sys.executable, str(SCRIPT), "--root", str(root), *args],
                              capture_output=True, text=True, timeout=60)

    class Rules(unittest.TestCase):

        def test_clean_tree_passes(self):
            root = tree({"README.md": "See [the guide](AGENTS.md#guide) and [docs](https://m7gtw.com/docs/).\n",
                         "a.go": 'var q = "O que é uma API? Implemente uma função"\n'})
            result = run(root)
            self.assertEqual(result.returncode, 0, result.stderr)

        def test_each_rule_fires(self):
            cases = {
                "internal-records": {"a.go": f"// see {RECORDS}\n"},
                "private-marker": {"a.yml": f"# {BEGIN[5:-4]}\n"},
                "portuguese-quote": {"a.go": '// owner: "Não deixe isso para depois, faça agora"\n'},
                "dangling-link": {"README.md": "[gone](docs/missing.md)\n"},
            }
            for rule, files in cases.items():
                with self.subTest(rule=rule):
                    result = run(tree(files))
                    self.assertEqual(result.returncode, 1, result.stdout)
                    self.assertIn(rule, result.stderr)

        def test_missing_guide_fails(self):
            root = tree({})
            (root / "AGENTS.md").unlink()
            self.assertIn("AGENTS.md: missing", run(root).stderr)

    class TaskIDsAndProcess(unittest.TestCase):

        def rules(self, files):
            return {l.split(": ")[-1].split(" ")[0] for l in run(tree(files)).stderr.splitlines() if ": " in l}

        def test_each_rule_fires(self):
            tid, adr = "T" + "900.001", "ADR" + " 0900"
            cases = {
                "task-id": {"a.go": f'package a\n\nvar d = "bounded ({tid})"\n', "b.yaml": f"x: 1 # {tid}\n",
                            "c.json": f'{{"description": "{tid}: x"}}\n'},
                "adr-ref": {"a.go": f"// see {adr}\n"},
                "process-word": {"a.go": "// decided (own" + "er, 2026-11-28)\n", "b.go": "// the integr" + "ator merges\n",
                                 "c.go": "// each la" + "ne runs\n"},
                "missing-path": {"a.go": "// see docs/" + "gone.md\n"},
                "public-history": {"CHANGELOG.md": "# Changelog\n\n- measured on a Mac" + " mini, US$" + "0.40\n"},
            }
            for rule, files in cases.items():
                with self.subTest(rule=rule):
                    self.assertIn(rule, self.rules(files))

    suite = unittest.TestSuite([
        Rules('test_clean_tree_passes'),
        Rules('test_each_rule_fires'),
        Rules('test_missing_guide_fails'),
        TaskIDsAndProcess('test_each_rule_fires'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
