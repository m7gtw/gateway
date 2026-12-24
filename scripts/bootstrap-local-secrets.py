#!/usr/bin/env python3
"""Prepare ignored local Secret material for a selected deployment target."""

import argparse
from hashlib import sha256
from pathlib import Path
import os
import secrets


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("--target", choices=("kubernetes", "docker", "local"), default="kubernetes")
    target = parser.parse_args(argv).target
    root = Path(__file__).resolve().parent.parent / "deploy" / target
    root.mkdir(exist_ok=True)
    secret_file = root / ".env.local"
    values = {}
    if secret_file.exists():
        for line in secret_file.read_text().splitlines():
            if line and not line.startswith("#"):
                key, value = line.split("=", 1)
                values[key] = value

    def private_token(name: str, prefix: str) -> str:
        path = root / name
        if path.exists():
            return path.read_text().strip().split("=", 1)[1]
        token = prefix + secrets.token_hex(32)
        path.write_text("TOKEN=" + token + "\n")
        path.chmod(0o600)
        return token

    admin = private_token("admin-token.env.local", "gw_admin_")
    values["GATEWAY_UI_ADMIN_SHA256"] = sha256(admin.encode()).hexdigest()
    viewer = private_token("viewer-token.env.local", "gw_viewer_")
    values["GATEWAY_UI_VIEWER_SHA256"] = sha256(viewer.encode()).hexdigest()
    values.setdefault("GATEWAY_UI_SESSION_KEY", secrets.token_hex(32))
    values.setdefault("GATEWAY_PROVIDER_ENCRYPTION_KEY", secrets.token_hex(32))

    if not values.get("GATEWAY_CLIENT_KEY_SHA256"):
        client = private_token("client-token.env.local", "gw_")
        values["GATEWAY_CLIENT_KEY_SHA256"] = sha256(client.encode()).hexdigest()

    def renamed_key(old: str, new: str) -> None:
        """Carry a password written before this change under its old key to the new one.

        The value is copied, so a volume initialised with it keeps working. The
        old key stays in the file until the operator removes it: a rollback to
        a build before the rename (helm rollback, a Kustomize rollback) restores a server that
        still reads it, and would not start without it.
        """
        retired = values.get(old)
        if not retired:
            return
        current = values.get(new)
        if not current:
            values[new] = retired
            print(f"Copied {old} to {new} (same value). Remove {old} once a rollback to a build that reads it is no longer possible.")
        elif current != retired:
            print(f"WARNING: {old} and {new} both exist with different values; {new} is used. "
                  f"A server initialised with {old} will refuse the new password: make them equal, or remove {old} if it is stale.")

    # The bundled database's password.
    renamed_key("GATEWAY_POSTGRES_PASSWORD", "GATEWAY_DATABASE_PASSWORD")
    values.setdefault("GATEWAY_DATABASE_PASSWORD", secrets.token_hex(24))
    # Used only by the optional analytics store (Compose profile analytics-store,
    # Helm analyticsStore.bundled.enabled); GATEWAY_CLICKHOUSE_PASSWORD before this change.
    renamed_key("GATEWAY_CLICKHOUSE_PASSWORD", "GATEWAY_ANALYTICS_STORE_PASSWORD")
    values.setdefault("GATEWAY_ANALYTICS_STORE_PASSWORD", secrets.token_hex(24))
    values.setdefault(
        "GATEWAY_DATABASE_URL",
        "postgres://gateway:" + values["GATEWAY_DATABASE_PASSWORD"]
        + "@" + {"kubernetes": "gateway-postgres", "docker": "db", "local": "127.0.0.1"}[target]
        + ":5432/gateway?sslmode=disable",
    )
    values.setdefault("OPENAI_API_KEY", os.environ.get("OPENAI_API_KEY", "sk-local-placeholder"))

    secret_file.write_text("".join(f"{key}={value}\n" for key, value in sorted(values.items())))
    secret_file.chmod(0o600)
    print(f"Local Secret prepared at deploy/{target}/.env.local (mode 0600).")
    print(f"Admin token is in deploy/{target}/admin-token.env.local (mode 0600).")
    print(f"Viewer token is in deploy/{target}/viewer-token.env.local (mode 0600).")
    if (root / "client-token.env.local").exists():
        print(f"Client token is in deploy/{target}/client-token.env.local (mode 0600).")
    if values["OPENAI_API_KEY"] == "sk-local-placeholder":
        print("Set OPENAI_API_KEY in the ignored Secret before calling OpenAI.")


def _self_test():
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

    suite = unittest.TestSuite([
        BootstrapRenamedKeys('test_different_values_warn_and_the_new_key_wins'),
        BootstrapRenamedKeys('test_old_keys_are_copied_and_kept'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    main()
