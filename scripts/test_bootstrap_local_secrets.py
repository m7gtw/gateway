#!/usr/bin/env python3
"""scripts/bootstrap-local-secrets.py carries the passwords renamed.

A file written before the rename holds GATEWAY_POSTGRES_PASSWORD and
GATEWAY_CLICKHOUSE_PASSWORD. The script copies each value to the new key (a
volume initialised with it keeps working), keeps the old key for a rollback,
and warns when both keys exist with different values. It runs on a copy of
the script in a scratch tree, so the checkout's deploy/ is never touched.
"""
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parent / "bootstrap-local-secrets.py"


class BootstrapRenamedKeys(unittest.TestCase):
    def run_script(self, existing):
        tree = Path(tempfile.mkdtemp(prefix="bootstrap-secrets-"))
        self.addCleanup(shutil.rmtree, tree)
        (tree / "scripts").mkdir()
        shutil.copy(SCRIPT, tree / "scripts" / SCRIPT.name)
        (tree / "deploy/docker").mkdir(parents=True)
        env_file = tree / "deploy/docker/.env.local"
        env_file.write_text("".join(f"{k}={v}\n" for k, v in existing.items()))
        result = subprocess.run([sys.executable, "-I", str(tree / "scripts" / SCRIPT.name), "--target", "docker"],
                                capture_output=True, text=True, timeout=30, check=True)
        values = dict(line.split("=", 1) for line in env_file.read_text().splitlines() if line)
        return values, result.stdout

    def test_old_keys_are_copied_and_kept(self):
        values, out = self.run_script({"GATEWAY_POSTGRES_PASSWORD": "db-old", "GATEWAY_CLICKHOUSE_PASSWORD": "ch-old"})
        self.assertEqual(values["GATEWAY_DATABASE_PASSWORD"], "db-old")
        self.assertEqual(values["GATEWAY_ANALYTICS_STORE_PASSWORD"], "ch-old")
        self.assertEqual(values["GATEWAY_POSTGRES_PASSWORD"], "db-old")
        self.assertEqual(values["GATEWAY_CLICKHOUSE_PASSWORD"], "ch-old")
        self.assertIn("postgres://gateway:db-old@db:5432/", values["GATEWAY_DATABASE_URL"])
        self.assertIn("Copied GATEWAY_POSTGRES_PASSWORD to GATEWAY_DATABASE_PASSWORD", out)
        self.assertNotIn("WARNING", out)

    def test_different_values_warn_and_the_new_key_wins(self):
        values, out = self.run_script({"GATEWAY_POSTGRES_PASSWORD": "db-old", "GATEWAY_DATABASE_PASSWORD": "db-new"})
        self.assertEqual(values["GATEWAY_DATABASE_PASSWORD"], "db-new")
        self.assertIn("WARNING: GATEWAY_POSTGRES_PASSWORD and GATEWAY_DATABASE_PASSWORD both exist with different values", out)

    def test_a_fresh_file_has_only_the_new_keys(self):
        values, out = self.run_script({})
        self.assertTrue(values["GATEWAY_DATABASE_PASSWORD"] and values["GATEWAY_ANALYTICS_STORE_PASSWORD"])
        self.assertNotIn("GATEWAY_POSTGRES_PASSWORD", values)
        self.assertNotIn("GATEWAY_CLICKHOUSE_PASSWORD", values)
        self.assertNotIn("WARNING", out)


if __name__ == "__main__":
    unittest.main()
