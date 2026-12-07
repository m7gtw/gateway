#!/bin/sh
# Deploys m7gtw to Fly.io: one app from the published image, one Managed
# Postgres cluster, and the secrets the gateway needs.
#
#   FLY_APP=my-gateway sh deploy/platforms/fly/deploy.sh
#
# Environment:
#   FLY_APP               the app name (required; it becomes https://<name>.fly.dev)
#   FLY_ORG               the organization (default: personal)
#   FLY_REGION            the region (default: iad)
#   FLY_POSTGRES_PLAN     the Managed Postgres plan (default: Dev-256)
#   GATEWAY_DATABASE_URL  set it to use a PostgreSQL you already have; no
#                         cluster is created then
#   OPENAI_API_KEY        optional; without it, add providers in the console
#   M7GTW_SECRETS_DIR     where the tokens are kept (default: ./m7gtw-secrets)
#
# You need flyctl signed in (fly auth login). No secret is passed on a command
# line: they reach Fly through the standard input of `fly secrets import`.
# Run it again after a failure: each step that is already done is kept.
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
app=${FLY_APP:-}
org=${FLY_ORG:-personal}
region=${FLY_REGION:-iad}
plan=${FLY_POSTGRES_PLAN:-Dev-256}
secrets_dir=${M7GTW_SECRETS_DIR:-m7gtw-secrets}

[ -n "$app" ] || { echo "Set FLY_APP to the app name, for example: FLY_APP=my-gateway sh $0" >&2; exit 2; }
command -v fly >/dev/null 2>&1 || { echo "flyctl is not on PATH: install it (https://fly.io/docs/flyctl/install/) and run fly auth login" >&2; exit 2; }
fly auth whoami >/dev/null 2>&1 || { echo "flyctl is not signed in: run fly auth login" >&2; exit 2; }

sh "$here/../generate-secrets.sh" "$secrets_dir"

if fly status --app "$app" >/dev/null 2>&1; then
  echo "The app $app already exists: kept."
else
  fly apps create "$app" --org "$org"
fi

if [ -n "${GATEWAY_DATABASE_URL:-}" ]; then
  echo "Using the PostgreSQL of GATEWAY_DATABASE_URL: no cluster is created."
elif fly secrets list --app "$app" 2>/dev/null | grep -q '^GATEWAY_DATABASE_URL'; then
  echo "The app already has GATEWAY_DATABASE_URL: the database is kept."
else
  fly mpg create --name "$app-db" --org "$org" --region "$region" --plan "$plan"
  # Without a cluster ID, flyctl asks which cluster to attach.
  fly mpg attach --app "$app" --variable-name GATEWAY_DATABASE_URL
fi

# The secrets go through standard input, staged: the deploy below applies them.
{
  cat "$secrets_dir/platform.env"
  echo "OPENAI_API_KEY=${OPENAI_API_KEY:-unset}"
  if [ -n "${GATEWAY_DATABASE_URL:-}" ]; then
    echo "GATEWAY_DATABASE_URL=$GATEWAY_DATABASE_URL"
  fi
} | fly secrets import --stage --app "$app"

fly deploy --config "$here/fly.toml" --app "$app" --primary-region "$region" --ha=false

cat <<EOF

m7gtw is at https://$app.fly.dev
  Console:  https://$app.fly.dev/ui/   (sign in with ADMIN_TOKEN from $secrets_dir/tokens.env)
  API:      https://$app.fly.dev/v1    (Authorization: Bearer <CLIENT_TOKEN from the same file>)
Keep $secrets_dir private: it holds the only copy of the tokens.
To remove everything: fly apps destroy $app --yes, then fly mpg list and fly mpg destroy <cluster ID>.
EOF
