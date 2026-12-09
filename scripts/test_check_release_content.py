#!/usr/bin/env python3
"""scripts/check-release-content.py and scripts/publish-release-posts.py.

A scratch repository (git, the two change logs, a flag catalog, two docs
pages, a post and the last release's record) passes; each check fails on the
gap it guards (no docs link, a missing page or heading, a page that did not
change, no post, a new flag without a post, a closed
version without its section, scaffold text, a draft after the release, an
exception that no longer matches) and passes again when it is fixed. The flip
publishes, links the release, writes the release post, keeps a writer's text
and changes nothing the second time. Offline; the real repository is read too.
"""
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import release_content as rc  # noqa: E402


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / file)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


check = load("check_release_content", "check-release-content.py")
publish = load("publish_release_posts", "publish-release-posts.py")

CATALOG = '''package config

var FeatureCatalog = []FeatureDefinition{
\t{"ui", "Console", "Boot: the console"},
\t{"cost", "Costs", "Costs"},
}

func RuntimeMutableFeature(name string) bool {
\treturn KnownFeature(name)
}
'''
NEW_FLAG = CATALOG.replace('\t{"cost", "Costs", "Costs"},\n', '\t{"cost", "Costs", "Costs"},\n\t{"budget_alerts", "Costs", "Alerts"},\n')

PRIVATE = """# Changelog

## [Unreleased]

### Added

- **budget alerts.** With `budget_alerts`, a budget warns at a threshold. See [budgets](https://m7gtw.com/docs/features/budgets/#thresholds) and [the post](https://m7gtw.com/blog/budget-alerts/).
- **a property test for budgets** (contributors). Seeded sequences on PostgreSQL.

### Fixed

- a fix with no page.

## [0.0.1] - 2026-12-05

### Added

- an entry written before the checks, with no link.
"""
PUBLIC = """# Changelog

## [Unreleased]

### Added

- Budget alerts: a budget warns at a threshold ([budgets](https://m7gtw.com/docs/features/budgets/)).

## [0.0.1] - 2026-12-05

### Added

- The first release ([features](https://m7gtw.com/docs/features/costs/)).
"""
BUDGETS = "---\ntitle: Budgets\n---\n\n## Limits\n\nText.\n"
BUDGETS_NOW = BUDGETS + "\n## Thresholds\n\nA budget warns at a threshold.\n"
COSTS = "---\ntitle: Costs\n---\n\n## Costs `per` request\n\nText.\n"


def post(title, draft=True, body="Budgets warn before they run out.\n", category="article", version=None):
    lines = ["---", f'title: "{title}"', 'description: "A budget can warn the team at a threshold before it runs out of money."',
             "date: 2026-12-01", "author: team", f"category: {category}"]
    if version:
        lines.append(f'version: "{version}"')
    lines += ["tags: [budgets]", f"draft: {'true' if draft else 'false'}", "---", "", body]
    return "\n".join(lines)


EN = "site/landing/src/content/blog/en/budget-alerts.md"

BASE = {
    "CHANGELOG.md": "# Changelog\n\n## [Unreleased]\n\n## [0.0.1]" + PRIVATE.split("## [0.0.1]")[1],
    "scripts/public-export/CHANGELOG.md": "# Changelog\n\n## [Unreleased]\n\n## [0.0.1]" + PUBLIC.split("## [0.0.1]")[1],
    "internal/config/config.go": CATALOG,
    "deploy/npx/package.json": '{"version": "0.0.1"}\n',
    "docs-site/src/content/docs/features/budgets.md": BUDGETS,
    "docs-site/src/content/docs/features/costs.md": COSTS,
    "site/landing/src/blog/taxonomy.ts": 'export const TAGS: Record<string, string> = {\n  budgets: "Budgets",\n  deploy: "Deploy",\n  "feature-flags": "Feature flags",\n};\n',
    "site/landing/src/content/authors.json": '{"team": {"name": "The team"}}\n',
    # The pages a release post's scaffold lists (scripts/publish-release-posts.py).
    "docs-site/src/content/docs/start/quickstart.md": "---\ntitle: Quickstart\n---\n\nText.\n",
    "docs-site/src/content/docs/operate/operations.md": "---\ntitle: Operations\n---\n\nText.\n",
}
NOW = {
    "CHANGELOG.md": PRIVATE,
    "scripts/public-export/CHANGELOG.md": PUBLIC,
    "internal/config/config.go": NEW_FLAG,
    "docs-site/src/content/docs/features/budgets.md": BUDGETS_NOW,
    EN: post("Budget alerts before the money runs out"),
}


def git(root, *args):
    return subprocess.run(["git", "-c", "user.name=test", "-c", "user.email=test@example.com", *args], cwd=root, check=True, capture_output=True, text=True).stdout


class Scratch:
    """A repository whose first commit is release 0.0.1, with NOW on top, uncommitted."""

    def __init__(self, case, changes=None, base=None, baseline=None):
        self.dir = tempfile.TemporaryDirectory()
        case.addCleanup(self.dir.cleanup)
        self.root = Path(self.dir.name)
        git(self.root, "init", "-q")
        self.write({**BASE, **(base or {})})
        git(self.root, "add", "-A")
        git(self.root, "commit", "-qm", "0.0.1")
        commit = git(self.root, "rev-parse", "HEAD").strip()
        record = {"version": "0.0.1", "commit": commit, "flags": ["cost", "ui"], **(baseline or {})}
        self.write({rc.BASELINE: json.dumps(record), **NOW, **(changes or {})})

    def write(self, files):
        for rel, text in files.items():
            path = self.root / rel
            if text is None:
                path.unlink(missing_ok=True)
                continue
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8")

    def read(self, rel):
        return (self.root / rel).read_text(encoding="utf-8")

    def problems(self, **kwargs):
        problems, _ = check.check(self.root, **kwargs)
        return problems


class CheckReleaseContent(unittest.TestCase):
    def assertOnly(self, problems, *fragments):
        self.assertEqual(len(problems), len(fragments), "\n".join(problems))
        for problem, fragment in zip(problems, fragments):
            self.assertIn(fragment, problem)

    def test_a_complete_change_passes_and_says_what_it_checked(self):
        scratch = Scratch(self)
        problems, notes = check.check(scratch.root)
        self.assertEqual(problems, [])
        self.assertIn("1 new flag(s) since 0.0.1", notes[0])
        self.assertIn("predate these checks", notes[1])

    def test_an_entry_links_an_existing_page_and_heading(self):
        cases = {
            "no docs link": ("https://m7gtw.com/docs/features/budgets/#thresholds", "https://m7gtw.com/blog/x/", "link the docs page"),
            "a missing page": ("features/budgets/#thresholds", "features/budget/#thresholds", "a page that does not exist"),
            "a missing heading": ("#thresholds", "#limits-per-day", "a heading the page does not have"),
            "the docs home": ("https://m7gtw.com/docs/features/budgets/#thresholds", "https://m7gtw.com/docs/", "the docs home"),
        }
        for label, (old, new, fragment) in cases.items():
            with self.subTest(label):
                scratch = Scratch(self, {"CHANGELOG.md": PRIVATE.replace(old, new, 1)})
                self.assertTrue(any(fragment in p for p in scratch.problems()), scratch.problems())

    def test_the_page_changed_with_the_entry(self):
        scratch = Scratch(self, {"CHANGELOG.md": PRIVATE.replace("features/budgets/#thresholds", "features/costs/")})
        self.assertOnly(scratch.problems(), "none of its docs pages changed since release 0.0.1")
        committed = Scratch(self, {"CHANGELOG.md": PRIVATE.replace("features/budgets/#thresholds", "features/costs/"),
                                   "docs-site/src/content/docs/features/costs.md": COSTS + "\nMore.\n"})
        git(committed.root, "add", "-A")
        git(committed.root, "commit", "-qm", "costs")
        self.assertEqual(committed.problems(), [])

    def test_a_contributors_entry_and_a_fix_need_no_page_or_post(self):
        self.assertEqual(Scratch(self).problems(), [])
        unmarked = PRIVATE.replace("** (contributors)", "**")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": unmarked}).problems(), "link the docs page", "a new feature links its post")

    def test_a_new_feature_links_its_post(self):
        no_post = PRIVATE.replace(" and [the post](https://m7gtw.com/blog/budget-alerts/)", "")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": no_post}).problems(), "a new feature links its post", "the new flag `budget_alerts`")
        self.assertOnly(Scratch(self, {EN: None}).problems(), "which has no file")

    def test_a_new_flag_is_named_by_an_entry_with_a_post(self):
        unnamed = PRIVATE.replace("With `budget_alerts`, a", "A")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": unnamed}).problems(), "the new flag `budget_alerts`")
        self.assertEqual(Scratch(self, {"CHANGELOG.md": unnamed, "internal/config/config.go": CATALOG}).problems(), [])

    def test_the_public_change_log_links_its_pages(self):
        no_link = PUBLIC.replace(" ([budgets](https://m7gtw.com/docs/features/budgets/))", "")
        self.assertOnly(Scratch(self, {"scripts/public-export/CHANGELOG.md": no_link}).problems(), "scripts/public-export/CHANGELOG.md:7 [Unreleased]")
        # The newest version is checked for pages that exist, not for pages that changed.
        gone = PUBLIC.replace("features/costs/", "features/gone/")
        self.assertOnly(Scratch(self, {"scripts/public-export/CHANGELOG.md": gone}).problems(), "[0.0.1] links /docs/features/gone/")

    def test_a_tree_with_one_change_log_checks_it_once(self):
        """The public tree holds CHANGELOG.md alone: it is checked once, as
        the development repository's, and there is no public twin to match."""
        entry = "\n### Removed\n\n- **Breaking:** `schema Budget .limit` is now required.\n"
        single = PRIVATE.replace("\n### Fixed\n", entry + "\n### Fixed\n", 1)
        gone = {"scripts/public-export/CHANGELOG.md": None}
        self.assertEqual(Scratch(self, {"CHANGELOG.md": single, **gone}).problems(), [])
        unmarked = single.replace("** (contributors)", "**")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": unmarked, **gone}).problems(),
                        "link the docs page", "a new feature links its post")

    def test_every_private_breaking_entry_is_in_the_public_change_log(self):
        """In the development repository, every Breaking entry of its change
        log is in the public one: matched on the backticked names the
        API-contract test reads, not on the wording."""
        entry = "\n### Removed\n\n- **Breaking:** `schema Budget .limit` is now required.\n"
        private = PRIVATE.replace("\n### Fixed\n", entry + "\n### Fixed\n", 1)
        self.assertNotEqual(private, PRIVATE)
        self.assertOnly(Scratch(self, {"CHANGELOG.md": private}).problems(),
                        "[Unreleased] has no **Breaking** entry naming `schema Budget .limit`")
        public = PUBLIC.replace("\n## [0.0.1]", "\n### Removed\n\n- **Breaking:** a budget needs its limit "
                                "(`schema Budget .limit`).\n\n## [0.0.1]", 1)
        self.assertEqual(Scratch(self, {"CHANGELOG.md": private, "scripts/public-export/CHANGELOG.md": public}).problems(), [])
        # A name in a public entry not marked Breaking does not count.
        unmarked = public.replace("**Breaking:** ", "")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": private, "scripts/public-export/CHANGELOG.md": unmarked}).problems(),
                        "`schema Budget .limit`")

    def test_the_release_gate_needs_the_declared_version_closed_and_its_posts_written(self):
        bumped = {"deploy/npx/package.json": '{"version": "0.0.2"}\n'}
        self.assertOnly(Scratch(self, bumped).problems(release_gate=True), 'no "## [0.0.2] - <date>" section', 'no "## [0.0.2] - <date>" section')
        closed = {**bumped, "CHANGELOG.md": PRIVATE.replace("## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n"),
                  "scripts/public-export/CHANGELOG.md": PUBLIC.replace("## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n")}
        self.assertEqual(Scratch(self, closed).problems(release_gate=True), [])
        scaffold = {**closed, EN: post("Budget alerts before the money runs out", body="Start with the answer: what changed, and why it matters.\n")}
        self.assertOnly(Scratch(self, scaffold).problems(release_gate=True), "still holds the new-post scaffold's text")
        self.assertEqual(Scratch(self, scaffold).problems(), [])

    def test_a_recorded_release_has_published_its_posts(self):
        released = {"CHANGELOG.md": PRIVATE.replace("## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n"),
                    "scripts/public-export/CHANGELOG.md": PUBLIC.replace("## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n"),
                    "deploy/npx/package.json": '{"version": "0.0.2"}\n'}
        scratch = Scratch(self, released)
        git(scratch.root, "add", "-A")
        git(scratch.root, "commit", "-qm", "0.0.2")
        commit = git(scratch.root, "rev-parse", "HEAD").strip()
        scratch.write({rc.BASELINE: json.dumps({"version": "0.0.2", "commit": commit, "flags": ["budget_alerts", "cost", "ui"]})})
        problems = scratch.problems()
        self.assertOnly(problems, f"{EN} is still a draft", "no release post")

        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(publish.main(["v0.0.2"], root=scratch.root), 0)
        self.assertIn("2 file(s) changed", out.getvalue())
        self.assertEqual(scratch.problems(), [])
        en = scratch.read(EN)
        self.assertIn("draft: false", en)
        self.assertIn("date: 2026-12-20", en)
        self.assertTrue(en.rstrip().endswith("Shipped in [m7gtw 0.0.2](https://github.com/m7gtw/gateway/releases/tag/v0.0.2)."))
        release_en = scratch.read("site/landing/src/content/blog/en/m7gtw-0-0-2.md")
        self.assertIn("category: release", release_en)
        self.assertIn('version: "0.0.2"', release_en)
        self.assertIn("- [Budget alerts before the money runs out](https://m7gtw.com/blog/budget-alerts/)", release_en)
        self.assertIn("ships: one new feature, with its post", release_en)

        # Idempotent: the second run writes nothing.
        with contextlib.redirect_stdout(io.StringIO()) as out:
            publish.main(["0.0.2"], root=scratch.root)
        self.assertIn("0 file(s) changed, nothing to do", out.getvalue())

        # A writer's text outside the list stays; a feature added later joins the list.
        path = scratch.root / "site/landing/src/content/blog/en/m7gtw-0-0-2.md"
        path.write_text(path.read_text().replace("## What it ships", "A word from the team.\n\n## What it ships"))
        scratch.write({"site/landing/src/content/blog/en/second.md": post("A second feature of the release"),
                       "CHANGELOG.md": scratch.read("CHANGELOG.md").replace("- **a property test", "- **second** ([s](https://m7gtw.com/docs/features/budgets/), [p](https://m7gtw.com/blog/second/)).\n- **a property test", 1)})
        self.assertOnly(scratch.problems(), "second.md is still a draft", "does not link site/landing/src/content/blog/en/second.md")
        with contextlib.redirect_stdout(io.StringIO()):
            publish.main(["0.0.2"], root=scratch.root)
        text = path.read_text()
        self.assertIn("A word from the team.", text)
        self.assertIn("(https://m7gtw.com/blog/second/)", text)
        self.assertEqual(scratch.problems(), [])

    def test_publishing_refuses_a_candidate_or_a_missing_post(self):
        scratch = Scratch(self, {"CHANGELOG.md": PRIVATE.replace("## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n").replace("blog/budget-alerts/", "blog/missing/")})
        with self.assertRaises(SystemExit) as refused:
            publish.publish(scratch.root, "0.0.2")
        self.assertIn("nothing was written", str(refused.exception))
        self.assertIn("draft: true", scratch.read(EN))
        with self.assertRaises(SystemExit):
            publish.publish(scratch.root, "0.0.2-rc.1")
        with self.assertRaises(SystemExit):
            publish.publish(scratch.root, "0.0.9")

    def test_an_exception_matches_a_problem_or_fails(self):
        unmarked = Scratch(self, {"CHANGELOG.md": PRIVATE.replace("** (contributors)", "**").replace("Seeded", "See [t](https://m7gtw.com/docs/features/budgets/) and [p](https://m7gtw.com/blog/budget-alerts/). Seeded")})
        self.assertEqual(unmarked.problems(), [])
        stale = [("CHANGELOG.md", "property test", "kept for a test")]
        self.assertOnly(unmarked.problems(exceptions=stale), "no longer matches a problem")
        missing = Scratch(self, {"CHANGELOG.md": PRIVATE.replace("** (contributors)", "**")})
        self.assertEqual(missing.problems(exceptions=[("CHANGELOG.md", "property test", "a test")]), [])

    def test_a_release_commit_this_clone_lacks_fails_closed(self):
        scratch = Scratch(self)
        scratch.write({rc.BASELINE: json.dumps({"version": "0.0.1", "commit": "0" * 40, "flags": ["cost", "ui"]})})
        with self.assertRaises(SystemExit) as refused:
            scratch.problems()
        self.assertIn("not in this clone", str(refused.exception))

    def test_a_release_commit_this_clone_lacks_is_found_by_its_tag(self):
        """A clone of the public repository holds the release as its tag,
        not the development repository's commit the baseline records."""
        scratch = Scratch(self)
        first = git(scratch.root, "rev-list", "--max-parents=0", "HEAD").strip()
        git(scratch.root, "tag", "v0.0.1", first)
        scratch.write({rc.BASELINE: json.dumps({"version": "0.0.1", "commit": "0" * 40, "flags": ["cost", "ui"]})})
        self.assertEqual(rc.read_baseline(scratch.root)["commit"], first)
        self.assertEqual(scratch.problems(), [])

    def test_record_baseline_writes_the_final_version_and_refuses_a_candidate(self):
        scratch = Scratch(self)
        git(scratch.root, "add", "-A")
        git(scratch.root, "commit", "-qm", "work")
        with contextlib.redirect_stdout(io.StringIO()):
            check.main(["--record-baseline"], root=scratch.root)
        data = json.loads(scratch.read(rc.BASELINE))
        self.assertEqual((data["version"], data["flags"]), ("0.0.1", ["budget_alerts", "cost", "ui"]))
        scratch.write({"deploy/npx/package.json": '{"version": "0.0.2-rc.1"}\n'})
        with self.assertRaises(SystemExit):
            check.main(["--record-baseline"], root=scratch.root)

    def test_review_findings_stay_fixed(self):
        # A nested or "*" item is an entry of its own and never borrows its parent's links.
        nested = PRIVATE.replace("- **a property test", "  - **nested** and unlinked.\n* **starred** and unlinked.\n- **a property test")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": nested}).problems(), "nested", "starred", "nested", "starred")
        # The contributors marker opens the entry; a bold word later does not exempt it.
        late = PRIVATE.replace("- **a property test for budgets** (contributors).", "- Routes fall back across **providers** (contributors).")
        self.assertOnly(Scratch(self, {"CHANGELOG.md": late}).problems(), "link the docs page", "a new feature links its post")
        # The marker may follow the tracker IDs of a development change log's
        # entry (assembled here, so this file holds none).
        tracked = "T" + "901, " + "T" + "902.003: **a property test** (contributors). Seeded."
        self.assertTrue(rc.Entry("Unreleased", "Added", tracked, 1).contributors)
        # A draft value the reader does not know, or CRLF line endings, is a draft.
        for value in ("True", "yes", "true # until the release"):
            self.assertTrue(rc.Post("p.md", "p", {"draft": value}, "").draft, value)
        self.assertFalse(rc.Post("p.md", "p", {"draft": "false"}, "").draft)
        self.assertEqual(rc.front_matter("---\r\ndraft: true\r\n---\r\nText\r\n")[0], {"draft": "true"})
        # The link of 0.0.10 or of a candidate is not the link of 0.0.1.
        for text, expected in (("[x](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).", True),
                               ("https://github.com/m7gtw/gateway/releases/tag/v0.0.10", False),
                               ("https://github.com/m7gtw/gateway/releases/tag/v0.0.1-rc.1", False),
                               ("https://github.com/m7gtw/gateway/releases/tag/v0.0.1.", True)):
            self.assertEqual(rc.links_release(text, "0.0.1"), expected, text)

    def test_the_repository_passes_fast(self):
        start = time.monotonic()
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(check.main([]), 0)
        self.assertLess(time.monotonic() - start, 5)


class Twins(unittest.TestCase):
    """A merge that kept an entry twice, once without its links."""

    def test_the_unlinked_twin_is_found_and_fix_drops_it_alone(self):
        scratch = Scratch(self, {"CHANGELOG.md": PRIVATE.replace(
            "and [the post](https://m7gtw.com/blog/budget-alerts/).\n",
            "and [the post](https://m7gtw.com/blog/budget-alerts/).\n- a budget can warn twice. ([docs](https://m7gtw.com/docs/features/budgets/#thresholds), [post](https://m7gtw.com/blog/budget-alerts/))\n"
            "- a budget can warn\n  twice.\n", 1)})
        problems = scratch.problems()
        self.assertTrue(any("the same entry as line 8 without its links" in p and "--fix" in p for p in problems), problems)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.assertEqual(check.main(["--fix"], root=scratch.root), 0)
        self.assertIn("1 unlinked twin(s) dropped", output.getvalue())
        text = scratch.read("CHANGELOG.md")
        self.assertIn("- a budget can warn twice. ([docs]", text)
        self.assertNotIn("- a budget can warn\n", text)
        self.assertNotIn("  twice.\n", text)
        self.assertEqual(scratch.problems(), [])
        # A second run has nothing to do.
        with contextlib.redirect_stdout(io.StringIO()):
            check.main(["--fix"], root=scratch.root)
        self.assertEqual(scratch.read("CHANGELOG.md"), text)

    def test_entries_that_differ_or_are_both_linked_are_not_twins(self):
        for extra in ("- a budget can warn twice, sooner.\n", "- a budget can warn twice. ([docs](https://m7gtw.com/docs/features/budgets/#thresholds), [post](https://m7gtw.com/blog/budget-alerts/))\n"):
            with self.subTest(extra=extra):
                scratch = Scratch(self, {"CHANGELOG.md": PRIVATE.replace(
                    "and [the post](https://m7gtw.com/blog/budget-alerts/).\n",
                    "and [the post](https://m7gtw.com/blog/budget-alerts/).\n- a budget can warn twice. ([docs](https://m7gtw.com/docs/features/budgets/#thresholds), [post](https://m7gtw.com/blog/budget-alerts/))\n" + extra, 1)})
                self.assertFalse(any("without its links" in p for p in scratch.problems()), scratch.problems())

    def test_a_released_section_is_never_touched(self):
        released = PRIVATE.replace("- an entry written before the checks, with no link.\n",
                                   "- old. ([docs](https://m7gtw.com/docs/features/costs/))\n- old.\n")
        scratch = Scratch(self, {"CHANGELOG.md": released})
        with contextlib.redirect_stdout(io.StringIO()):
            check.main(["--fix"], root=scratch.root)
        self.assertEqual(scratch.read("CHANGELOG.md"), released)


class FrontMatter(unittest.TestCase):
    """What the landing's content schema refuses, found before its build."""

    def test_a_post_within_the_schema_passes(self):
        self.assertEqual(Scratch(self).problems(), [])

    def test_what_the_schema_refuses_fails_here(self):
        good = post("Budget alerts before the money runs out")
        docs = "docs:\n  - title: Budgets\n    href: {}\ndraft:"
        cases = {
            "a tag outside the enum": (good.replace("tags: [budgets]", "tags: [budgets, alerts]"), "tag(s) alerts not in"),
            "a block list tag": (good.replace("tags: [budgets]", "tags:\n  - budgets\n  - flags"), "tag(s) flags not in"),
            "no tag": (good.replace("tags: [budgets]", "tags: []"), "one to 4"),
            "a repeated tag": (good.replace("tags: [budgets]", "tags: [budgets, budgets]"), "none repeated"),
            "five tags": (good.replace("tags: [budgets]", "tags: [budgets, feature-flags, budgets, budgets, budgets]"), "one to 4"),
            "an unknown author": (good.replace("author: team", "author: someone"), "author 'someone' is not in"),
            "a docs page that does not exist": (good.replace("draft:", docs.format("/docs/features/budget/"), 1), "a page that does not exist"),
            "a heading the page lacks": (good.replace("draft:", docs.format("/docs/features/budgets/#nope"), 1), "a heading the page does not have"),
            "not a docs path": (good.replace("draft:", docs.format("https://example.com/"), 1), "is not a /docs/ path"),
        }
        for label, (text, fragment) in cases.items():
            with self.subTest(label):
                problems = Scratch(self, {EN: text}).problems()
                self.assertTrue(any(fragment in p for p in problems), problems)
        ok = post("Budget alerts before the money runs out").replace("draft:", docs.format("/docs/features/budgets/#thresholds"), 1)
        self.assertEqual(Scratch(self, {EN: ok}).problems(), [])

    def test_without_the_closed_lists_it_fails_closed(self):
        scratch = Scratch(self, {"site/landing/src/blog/taxonomy.ts": None})
        self.assertTrue(any("cannot read the blog's closed lists" in p for p in scratch.problems()), scratch.problems())


if __name__ == "__main__":
    unittest.main()
