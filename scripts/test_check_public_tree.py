#!/usr/bin/env python3
"""scripts/check-public-tree.py keeps the public tree's rules.

Positive cases plant each finding in a scratch tree; negative cases keep what
the public tree legitimately holds: Portuguese product data in code (a
dataset prompt, a test string), the generic word "owner" in an engineering
rule, links to files the tree has, and the reviewed allow list.
"""
import importlib.util
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/check-public-tree.py"
spec = importlib.util.spec_from_file_location("check_public_tree", SCRIPT)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

RECORDS = "docs/" + "internal/notes.md"
BEGIN = "<!-- private-only" + ":begin -->"
END = "<!-- private-only" + ":end -->"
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

    def test_portuguese_in_product_data_is_not_a_quote(self):
        result = run(tree({"d.json": '{"prompt": "Quais são as bases legais para tratar dados?"}\n'}))
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_allow_list(self):
        files = {"a.go": f"// skip {RECORDS}\n", "scripts/public-tree-allowed.txt": "a.go internal-records\na.go missing-path\n"}
        self.assertEqual(run(tree(files)).returncode, 0)
        files["scripts/public-tree-allowed.txt"] = "a.go dangling-link\n"
        self.assertEqual(run(tree(files)).returncode, 1)

    def test_missing_guide_fails(self):
        root = tree({})
        (root / "AGENTS.md").unlink()
        self.assertIn("AGENTS.md: missing", run(root).stderr)


class GeneratedPaths(unittest.TestCase):
    """A build output Git ignores may be named without being present; any
    other absent path is still a broken reference."""

    def git_tree(self, files):
        root = tree(files)
        subprocess.run(["git", "init", "-q", str(root)], check=True)
        subprocess.run(["git", "-C", str(root), "add", "-A"], check=True)
        return root

    def test_ignored_build_output_passes(self):
        root = self.git_tree({".gitignore": "web/report.json\n",
                              "README.md": "The build writes web/report.json.\n"})
        result = run(root)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_absent_path_that_is_not_ignored_fails(self):
        root = self.git_tree({".gitignore": "web/report.json\n",
                              "README.md": "See web/other.json.\n"})
        result = run(root)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("missing-path web/other.json", result.stderr + result.stdout)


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

    def test_every_task_id_form_fires(self):
        t = "T"
        for line in (f"x := {t}900", f"// {t.lower()}901_fix", f't.Setenv("{t}902_STARTUP_DB", "x")', f"func Test{t}903Budget(",
                     f"id := {t.lower()}904Upstream", f"key: &{t.lower()}905id001", f"x = 'pre_{t.lower()}906_block'",
                     f'"{t}907.001"', f"{t}908001_LOAD=1", f"name := \"{t.lower()}909-acme\"", "see F-" + f"{t}900-01"):
            with self.subTest(line=line):
                self.assertIn("task-id", self.rules({"a.go": line + "\n"}))

    def test_task_id_lookalikes_pass(self):
        for line in ('c.DefaultDraft(jsonschema.Draft2020)', 'x := "20261125T120000Z"', 'm := "t3.medium"',
                     'tls.VersionTLS12', 'gpu := "T4"', "// GHSA-2xp8-p559-r942 is accepted"):
            with self.subTest(line=line):
                self.assertEqual(self.rules({"a.go": line + "\n"}), set())

    def test_file_names_fire(self):
        t = "t"
        for name in (f"internal/a/{t}900_fix_test.go", f"web/tests/playground-{t}901.test.mjs", "internal/a/quota_review_test.go",
                     "internal/a/catalog_independent_review_test.go", "web/tests/hubIndependentReview.test.mjs",
                     "web/tests/a.review.test.mjs", "internal/a/span_confr" + "ont_test.go", "internal/a/s90_open_test.go",
                     "web/src/s91.ts", "web/tests/browser/r90-ui.spec.mjs", "internal/a/quota_r91_test.go"):
            with self.subTest(name=name):
                rules = self.rules({name: "package a\n"})
                self.assertTrue({"task-id", "process-name"} & rules, rules)
        allowed = {"internal/a/catalog_review.go": "package a\n", "scripts/public-tree-allowed.txt": "internal/a/catalog_review.go process-name\n",
                   "ee/evals/review_test.go": "package evals\n", "web/src/Review.tsx": "export {}\n"}
        self.assertEqual(self.rules(allowed), set())

    def test_owner_and_process_forms_fire(self):
        own = "own" + "er"
        for line in (f"// off by default ({own}; 2026-11-28): x", f"// The {own}'s decision: x", f"// ({own} rule, 2026-11-22: IDs)",
                     f"// in the {own}'s run", f"// from the {own}'s key file", f"// the {own} moved it", f"// ({own} policy of 2026-11-01)",
                     f"// S3b, the {own}'s three decisions", "// Review round: x", "// Second review round: x", "// Review fixes: x",
                     "// (independent review D1-D3)", 'test("independent quota review x")', "// the references were confr" + "onted",
                     "// a confr" + "ontation found", "// internal slices", "// branch integr" + "ation", "// accepted child evidence",
                     "// all general task regressions", 'test("independent r91 curl")', "// fixed in r942, see GHSA-2xp8-p559-x942",
                     f"// the {own}'s organi" + "zation returned no records yet", f"// on the {own}'s machine",
                     "// the older spellings other gate" + "ways' code shows"):
            with self.subTest(line=line):
                self.assertTrue({"process-word", "adr-ref"} & self.rules({"a.go": line + "\n"}), line)

    def test_design_and_item_references_fire(self):
        for line in ("// (LF-0293, DD-0029)", "// OP-0211: x", "// see docs/" + "adr/0001-x.md", "// the approved design's \u00a73.1",
                     "// Experiments as traces (S9 of the design)", "// Route experiments (S12): x", "// helper calls (S3b)",
                     "// the first S6.1 delivery", "// L11: a failed check", "// C2/D4: a refusal", "// session card (L14-L18)",
                     'test("L6 L5: headers")',
                     # review and audit item labels cited as the reason
                     "// Review v6b item 6: a key whose first block", "// Review v6b items 1-3: what", "// Review D2: the mask",
                     "// Review v6 D1 and D2: a provider", "// guess it (reviews D1-D3).", "// (docs/security.md, review v6",
                     "// rather than both cut (review L5).", "// span and the request, review H2): once", "// never picked: review M6, M7).",
                     "// W1/W2/D6 for evaluation runs", "// W4/W1 (live evaluation): x", "// restarted. C3: the token source",
                     "// span attributes and events (G8): a trace", "// reasoning are content, design C4) into x",
                     "// The judge run of this result: filled (S3).", "// What it sends (implementations" + ".md C.1)"):
            with self.subTest(line=line):
                self.assertIn("adr-ref", self.rules({"a.go": line + "\n"}), line)

    def test_product_words_pass(self):
        for line in ("CREATE INDEX x ON t(owner,updated_at DESC);", "func f() (owner, stored string, ok bool)",
                     "// One owner's rules are capped", "// object storage (S3, GCS, Azure)", "// Bedrock (S3, with the role)",
                     "// Amazon S3: path-style object", "// S5 Nano has no variant", "// V1: the first metadata version",
                     '"the second review of an item"', "// First review: no approved snapshot", "// a reviewer's own list",
                     "return \"an optional owner policy\"", "// Human review v2: a queue takes traces", "// with review v2 off for the team",
                     "// Released V1/V2/V3 projections", "// catalogs (V10/V11 are frozen bytes)", "// HTTP/2 and H2/H3 (H2) listeners",
                     "// latency (P99) of the call", "// archive to object storage (S3)", "// the owner's own view of the library",
                     "// a disabled owner's credential is never used", "// the key owner's organization id"):
            with self.subTest(line=line):
                self.assertEqual(self.rules({"a.go": line + "\n"}), set(), line)

    def test_machine_names_and_local_stamps_fire(self):
        self.assertIn("machine-name", self.rules({"a.md": "On an Apple M4 Pro CPU it took 3 s.\n"}))
        self.assertIn("local-time", self.rules({"a.md": "**Last updated:** 2026-12-04T20:54:02-03:00 (UTC-3)\n"}))
        for line in ('Read = "2026-11-29T00:00:00' + '-03:00"', 'at := "2026-11-25T08:00' + '-03:00"',
                     'var z = time.FixedZone("BRT", ' + '-3*60*60)', 'loc := time.FixedZone("x", -3 * ' + '3600)',
                     'time.FixedZone("offset", ' + '-10800)'):
            with self.subTest(line=line):
                self.assertIn("local-time", self.rules({"a.go": line + "\n"}))
        for line in ("// brt is a wall-clock time in Brasilia (UTC-3).\n", 'at := "2026-11-25T08:00:00+05:30"\n',
                     'z := time.FixedZone("west", -5*3600)\n', 'd := "2026-11-29T03:00:00Z"\n'):
            with self.subTest(line=line):
                self.assertEqual(self.rules({"a.go": line}), set())

    def test_every_text_file_is_read(self):
        """Whatever its extension, and in Latin-1 when it is not UTF-8;
        a binary file (a NUL byte) is not read as text."""
        tid = "T" + "900.001"
        for name in ("a.jsonl", "b.xml", "c.sse", "d.lock", "e.hcl", "Makefile.inc", "f"):
            with self.subTest(name=name):
                self.assertIn("task-id", self.rules({name: f"x {tid}\n"}))
        root = tree({})
        (root / "g.txt").write_bytes("caf\xe9 ".encode("latin-1") + tid.encode() + b"\n")
        self.assertIn("g.txt:1: task-id", run(root).stderr)
        root = tree({})
        (root / "h.bin").write_bytes(b"\0\1" + tid.encode())
        self.assertEqual(run(root).returncode, 0)
        root = tree({"big.txt": ("x" * 99 + "\n") * (95 << 10) + f"{tid}\n"})
        self.assertIn(f"big.txt:{(95 << 10) + 1}: task-id", run(root).stderr)

    def test_private_paths_are_refused(self):
        records = "docs/" + "internal"
        for name in (f"{records}/notes.txt", "docs/" + "adr/0900-x.md", "docs/" + "evidence/run.json", "tas" + "ks.md",
                     "docs/task-" + "details.md", "OPERA" + "TIONS.md"):
            with self.subTest(name=name):
                self.assertIn("private-path", self.rules({name: "x\n"}))
        self.assertEqual(self.rules({"docs/offline-bundle.md": "# Offline\n\nSteps.\n", "web/src/tasks.ts": "x\n"}), set())

    def test_empty_sections_fire(self):
        self.assertIn("empty-section", self.rules({"a.md": "# A\n\n## B\n\n## C\n\nText.\n"}))
        self.assertIn("empty-section", self.rules({"a.md": "# A\n\nText.\n\n## B\n"}))
        self.assertEqual(self.rules({"a.md": "# A\n\n## B\n\n### B1\n\nText.\n\n```\n# not a heading\n```\n"}), set())

    def test_clean_and_allowed_pass(self):
        files = {"a.go": "// see AGENTS.md; a key's owner team\nvar t = \"Tenant\"\n",
                 "a_test.go": "// fixture internal/" + "a.go\n",
                 "d.json": '{"task": "T' + '009.001"}\n',
                 "scripts/public-tree-allowed.txt": "d.json task-id\n", "web/package-lock.json": '{"integrity": "sha512-ab' + 'cT754+x"}\n'}
        files["scripts/public-tree-allowed.txt"] += "*package-lock.json task-id\n"
        self.assertEqual(self.rules(files), set())


class Guide(unittest.TestCase):
    def findings(self, text):
        return check.check_agents(text)

    def test_engineering_rules_pass(self):
        self.assertEqual(self.findings(GUIDE + "Failure helpers need a contextual failure owner.\n"), [])
        self.assertEqual(self.findings("Test pointer/map/slice mutation.\n"), [])

    def test_stamp_is_stripped_like_the_export(self):
        self.assertNotIn("Last updated", check.strip_private("# G\n\n**Last updated:** 2026-12-04T20:54:02-03:00 (UTC-3)\n\nRules.\n"))

    def test_process_and_portuguese_fail(self):
        own, t = "own" + "er", "T"
        for line in (f"Rule ({own}, 2001-01-01).", "Open one lane at a time.", f"See {t}900.", "Update the checkpoint.",
                     "Delegate to " + "Cur" + "sor.", f"the {own} decided", "Não deixe dead code.", "See t" + "204_fix.",
                     "Run an independent review.", "Internal implementation slices are exempt.", "Reuse accepted child evidence.",
                     "Branch integration comes last.", "Add a design record.", "Record it in the task details.", "Evidence r" + "90.",
                     "For reference-image inspections, use the script.", "Inspect the pinned reference container first."):
            with self.subTest(line=line):
                self.assertTrue(self.findings(line + "\n"), line)

    def test_private_block_is_stripped_before_linting(self):
        path = tree({}) / "AGENTS.md"
        path.write_text(f"# Guide\n{BEGIN}\nRead the lanes first.\n{END}\nRules.\n", encoding="utf-8")
        result = subprocess.run([sys.executable, str(SCRIPT), "--agents-only", str(path)], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)


class AreaGuides(unittest.TestCase):
    """An AGENTS.md below the root is an area guide: engineering only, and
    listed in the root guide, in the public tree and in --agents-only."""
    AREA = "# Area\n\nRules for this area.\n"

    def agents_only(self, root):
        return subprocess.run([sys.executable, str(SCRIPT), "--agents-only", str(root / "AGENTS.md")],
                              capture_output=True, text=True, timeout=60)

    def test_public_tree_requires_a_link(self):
        unlinked = run(tree({"internal/x/AGENTS.md": self.AREA}))
        self.assertEqual(unlinked.returncode, 1, unlinked.stdout)
        self.assertIn("internal/x/AGENTS.md: unlinked-guide", unlinked.stderr)
        linked = run(tree({"AGENTS.md": GUIDE + "\nSee [x](internal/x/AGENTS.md).\n", "internal/x/AGENTS.md": self.AREA}))
        self.assertEqual(linked.returncode, 0, linked.stderr)

    def test_public_tree_lints_area_guides(self):
        result = run(tree({"AGENTS.md": GUIDE + "\nSee [x](./internal/x/AGENTS.md).\n",
                           "internal/x/AGENTS.md": self.AREA + "Open one lane at a time.\n"}))
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("internal/x/AGENTS.md:4: agents-process", result.stderr)

    def test_agents_only_brings_area_guides(self):
        root = tree({"AGENTS.md": GUIDE + f"\nSee [x](internal/x/AGENTS.md).\n{BEGIN}\n- [docs](docs/AGENTS.md)\n{END}\n",
                     "internal/x/AGENTS.md": self.AREA, "docs/AGENTS.md": self.AREA})
        result = self.agents_only(root)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("(3 files)", result.stdout)
        (root / "web").mkdir()
        (root / "web/AGENTS.md").write_text(self.AREA + f"Update the {'check' + 'point'}.\n", encoding="utf-8")
        result = self.agents_only(root)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("web/AGENTS.md: unlinked-guide", result.stderr)
        self.assertIn("web/AGENTS.md:4: agents-process", result.stderr)


if __name__ == "__main__":
    unittest.main()
