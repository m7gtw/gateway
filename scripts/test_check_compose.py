"""The Compose gate checks the offline document the bundle really ships.

No Docker, no Go: the document's construction only; cmd/composecheck's rules
are tested in internal/composecheck."""
import importlib.util
import json
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import offline_bundle  # noqa: E402

spec = importlib.util.spec_from_file_location("check_compose", ROOT / "scripts/check-compose.py")
check_compose = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check_compose)


class OfflineDocument(unittest.TestCase):
    def test_document_is_the_preparers_for_local_tags(self):
        text = check_compose.offline_document(ROOT)
        database = check_compose.database_tag(ROOT)
        # The preparer refuses a digest reference for either image
        # (prepare-offline-bundle.py), so the bundle never holds one.
        self.assertNotIn("@", database)
        self.assertTrue(offline_bundle.TAG.fullmatch(database))
        self.assertEqual(text, offline_bundle.compose_document(check_compose.OFFLINE_GATEWAY, database))
        services = json.loads(text)["services"]
        self.assertEqual(services["db"]["image"], database)
        self.assertEqual(services["gateway"]["image"], check_compose.OFFLINE_GATEWAY)
        self.assertEqual(services["db"]["pull_policy"], "never")

    def test_database_tag_is_the_pinned_one(self):
        pinned = (ROOT / "deploy/docker/compose.yaml").read_text()
        self.assertIn("image: " + check_compose.database_tag(ROOT) + "@sha256:", pinned)

    def test_builder_refuses_what_the_bundle_cannot_hold(self):
        digest = "postgres:16.15-alpine@sha256:" + "0" * 64
        for gateway, database in ((check_compose.OFFLINE_GATEWAY, digest), (digest, "postgres:16.15-alpine"),
                                  (check_compose.OFFLINE_GATEWAY, "postgres")):
            with self.subTest(gateway=gateway, database=database), self.assertRaisesRegex(ValueError, "local tags"):
                offline_bundle.offline_compose(gateway, database)


if __name__ == "__main__":
    unittest.main()
