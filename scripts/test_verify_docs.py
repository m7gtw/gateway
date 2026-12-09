"""Regression cases for local documentation links, without changing repository docs."""
import tempfile
import unittest
import importlib.util
from pathlib import Path

spec = importlib.util.spec_from_file_location("verify_docs", Path(__file__).with_name("verify-docs.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
check_links = module.check_links


class DocumentationLinks(unittest.TestCase):
    def test_missing_local_target_and_code_examples(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "valid doc.md").write_text("# Existing", encoding="utf-8")
            page = root / "index.md"
            page.write_text(
                '[valid](<valid doc.md#section>)\n'
                '[valid encoded](valid%20doc.md)\n'
                '[web](https://example.com/missing.md)\n'
                '[anchor](#same-page)\n'
                '```md\n[example](not-a-real-example.md)\n```\n'
                '[broken](missing.md)\n', encoding="utf-8",
            )
            errors = check_links(page)
            self.assertEqual(len(errors), 1)
            self.assertIn("missing.md", errors[0])
            # Inverse control: creating the missing target makes the gate pass.
            (root / "missing.md").write_text("# Now exists", encoding="utf-8")
            self.assertEqual(check_links(page), [])

    def test_unversioned_target_from_one_batched_git_query(self):
        # main asks git once for every page's targets (one query per link
        # took 52 of 53 seconds); the set it passes decides.
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "record.md").write_text("# Record", encoding="utf-8")
            (root / "public.md").write_text("# Public", encoding="utf-8")
            page = root / "index.md"
            page.write_text("[public](public.md)\n[record](record.md)\n[gone](gone.md)\n", encoding="utf-8")
            errors = check_links(page, {(root / "record.md").resolve()})
            self.assertEqual(errors, ["line 2: link to an unversioned internal record: record.md",
                                      "line 3: local link target does not exist: gone.md"])
            self.assertEqual(check_links(page, set()), ["line 3: local link target does not exist: gone.md"])
            calls = []
            original = module.ignored
            module.ignored = lambda paths: calls.append(list(paths)) or set()
            try:
                module.check_links(page, set())
            finally:
                module.ignored = original
            self.assertEqual(calls, [])


class DocumentationTitle(unittest.TestCase):
    def test_title_required_and_no_update_stamp(self):
        with tempfile.TemporaryDirectory() as folder:
            page = Path(folder) / "page.md"
            page.write_text("# Title\n\nBody.\n", encoding="utf-8")
            self.assertIsNone(module.check_title(page))
            page.write_text("---\ntitle: x\n---\n\n# Title\n\nBody.\n", encoding="utf-8")
            self.assertIsNone(module.check_title(page))
            page.write_text("Body first.\n\n# Title\n", encoding="utf-8")
            self.assertEqual(module.check_title(page), "missing H1 title at the top")
            page.write_text("---\ntitle: x\n\n# Title\n", encoding="utf-8")
            self.assertEqual(module.check_title(page), "YAML frontmatter is not closed")


if __name__ == "__main__":
    unittest.main()
