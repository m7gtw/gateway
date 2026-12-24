#!/bin/sh
# Run with the isolated runner's --postgres and pre-fetched dependencies.
set -eu
if [ "${1:-}" != --bounded ]; then
    exec timeout --kill-after=5s 235s sh "$0" --bounded
fi
cd "$(dirname "$0")/../.."
umask 077
TMP=$(mktemp -d)
stage=setup
upstream_pid=
gateway_pid=
database=
db_name=
cleanup() {
    status=$?
    trap - 0 HUP INT TERM
    for pid in "$gateway_pid" "$upstream_pid"; do
        if [ -n "$pid" ]; then
            kill -KILL "$pid" 2>/dev/null || :
            wait "$pid" 2>/dev/null || :
        fi
    done
    if [ -n "$db_name" ] && ! "$TMP/database" drop "$db_name" >"$TMP/drop.log" 2>&1; then
        cat "$TMP/drop.log" >&2
        stage="database cleanup (previous stage: $stage)"
        status=1
    fi
    if [ "$status" -ne 0 ]; then
        if [ -s "$TMP/step.log" ]; then
            tail -n 40 "$TMP/step.log" | sed -E 's/[[:xdigit:]]{64}/[redacted]/g' >&2
        fi
        if [ -s "$TMP/gateway.log" ]; then tail -n 40 "$TMP/gateway.log" >&2; fi
        printf 'E2E failed (%s)\n' "$stage" >&2
    else
        printf 'E2E passed (8 journeys)\n'
    fi
    rm -rf "$TMP"
    exit "$status"
}
trap cleanup 0
trap 'exit 1' HUP INT TERM
# The isolated runner (--postgres) writes its services to a file; GitHub
# Actions exports the URL directly.
if [ -z "${GATEWAY_TEST_DATABASE_URL:-}" ] && [ -n "${GATEWAY_TEST_SERVICES_FILE:-}" ] && [ -f "$GATEWAY_TEST_SERVICES_FILE" ]; then
    GATEWAY_TEST_DATABASE_URL=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["env"]["GATEWAY_TEST_DATABASE_URL"])' "$GATEWAY_TEST_SERVICES_FILE")
    export GATEWAY_TEST_DATABASE_URL
fi
: "${GATEWAY_TEST_DATABASE_URL:?start PostgreSQL with the isolated runner --postgres}"

stage="console build"
(cd web && npm run build) >"$TMP/step.log" 2>&1
stage="gateway build"
go build -o "$TMP/gateway" ./cmd/gateway >"$TMP/step.log" 2>&1

stage="fresh PostgreSQL database"
# The isolated runner already has Go and pgx, but has no PostgreSQL CLI.
cat >"$TMP/database.go" <<'GO'
package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to test PostgreSQL")
	}
	defer conn.Close(ctx)
	name := pgx.Identifier{os.Args[2]}.Sanitize()
	if os.Args[1] == "drop" {
		_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		return err
	}
	target, err := url.Parse(dsn)
	if err != nil {
		return fmt.Errorf("parse test PostgreSQL URL")
	}
	if _, err = conn.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE template0"); err != nil {
		return err
	}
	target.Path = "/" + os.Args[2]
	fmt.Println(target)
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
GO
go build -o "$TMP/database" "$TMP/database.go" >"$TMP/step.log" 2>&1
db_name="e2e_$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
database=$("$TMP/database" create "$db_name" 2>"$TMP/step.log")

stage="gateway configuration"
python3 - "$TMP" >"$TMP/step.log" 2>&1 <<'PY'
import hashlib
from pathlib import Path
import re
import secrets
import sys

tmp = Path(sys.argv[1])
config = Path("deploy/helm/gateway/files/gateway.yaml").read_text()
config, count = re.subn(
    r"(?ms)^keys:\n.*?(?=^team_requirements:)",
    "keys: []\nproviders: []\nmodels: []\nteam_policies: []\n",
    config,
)
assert count == 1, "shipped example layout changed"
for pattern, replacement in (
    (r'^listen:.*$', 'listen: "127.0.0.1:18081"'),
    (r'^    cost: false.*$', '    cost: true'),
    (r'^    body_cost: false.*$', '    body_cost: true'),
    (r'^price_book: \[\].*$', """price_book:
  - provider_id: e2e-upstream
    model_id: fake-chat
    input_per_million: "1"
    output_per_million: "2"
    effective_from: "2020-01-01T00:00:00Z"
    source_url: "https://example.invalid/e2e-pricing" """.rstrip()),
):
    config, count = re.subn(pattern, replacement, config, flags=re.M)
    assert count == 1, f"shipped config field changed: {pattern}"
(tmp / "gateway.yaml").write_text(config)
token = secrets.token_hex(32)
(tmp / "admin-token").write_text(token)
(tmp / "admin-digest").write_text(hashlib.sha256(token.encode()).hexdigest())
(tmp / "session-key").write_text(secrets.token_hex(32))
(tmp / "provider-key").write_text(secrets.token_hex(32))
PY

stage="gateway readiness"
: >"$TMP/step.log"
python3 scripts/ci/fake-upstream.py >>"$TMP/step.log" 2>&1 &
upstream_pid=$!
GATEWAY_CONFIG="$TMP/gateway.yaml" GATEWAY_DATABASE_URL="$database" \
    GATEWAY_UI_ADMIN_SHA256="$(cat "$TMP/admin-digest")" \
    GATEWAY_UI_SESSION_KEY="$(cat "$TMP/session-key")" \
    GATEWAY_PROVIDER_ENCRYPTION_KEY="$(cat "$TMP/provider-key")" \
    "$TMP/gateway" >"$TMP/gateway.log" 2>&1 &
gateway_pid=$!
url=http://127.0.0.1:18081
attempt=0
until curl -fsS --max-time 1 "$url/health/ready" >/dev/null 2>&1 &&
      curl -fsS --max-time 1 http://127.0.0.1:18080/v1/models >/dev/null 2>&1; do
    kill -0 "$gateway_pid" "$upstream_pid" 2>/dev/null || exit 1
    attempt=$((attempt + 1))
    [ "$attempt" -lt 40 ] || exit 1
    sleep 1
done
kill -0 "$gateway_pid" "$upstream_pid" 2>/dev/null

stage="Playwright journeys"
(
    cd web
    GATEWAY_E2E_URL="$url" GATEWAY_E2E_ADMIN_TOKEN="$(cat "$TMP/admin-token")" \
        npx --no-install playwright test -c playwright.e2e.config.mjs
) >"$TMP/step.log" 2>&1
