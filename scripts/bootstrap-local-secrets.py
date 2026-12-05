#!/usr/bin/env python3
"""Prepare ignored local Secret material for a selected deployment target."""

import argparse
from hashlib import sha256
from pathlib import Path
import os
import secrets

parser = argparse.ArgumentParser()
parser.add_argument("--target", choices=("kubernetes", "docker", "local"), default="kubernetes")
target = parser.parse_args().target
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
