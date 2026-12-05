#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
node --check deploy/npx/bin/gateway.mjs
node --check deploy/npx/bin/target.mjs
python3 scripts/verify_npx_package.py --check-launcher
python3 -m json.tool deploy/npx/package.json >/dev/null
if command -v docker >/dev/null 2>&1; then
  sample=$(mktemp)
  trap 'rm -f "$sample"' EXIT
  printf 'GATEWAY_DATABASE_PASSWORD=test-only\n' > "$sample"
  GATEWAY_ENV_FILE="$sample" docker compose --env-file "$sample" -f deploy/docker/compose.yaml config --quiet
  collector_image=$(awk '/^[[:space:]]*image:/ {print $2; exit}' deploy/base/collector/otel-collector.yaml)
  [ -n "$collector_image" ] || { echo 'Base Collector image missing' >&2; exit 1; }
  GATEWAY_ENV_FILE="$sample" docker compose --env-file "$sample" -f deploy/docker/compose.yaml --profile collector config --images | grep -Fxq "$collector_image" || {
    echo 'Compose Collector must match Kubernetes and Helm' >&2
    exit 1
  }
  GATEWAY_ENV_FILE="$sample" GATEWAY_CONFIG_FILE="$PWD/config/gateway.yaml" GATEWAY_TRUST_DIRECTORY=/tmp docker compose -f deploy/docker/compose.external.yaml config --quiet
fi
if [ "${1:-}" != package ]; then exit 0; fi
GATEWAY_SKIP_UI_BUILD=1 scripts/package-npx.sh host >/dev/null
version=$(node -p 'require("./deploy/npx/package.json").version')
python3 scripts/verify_npx_package.py "./dist/npx/m7gtw-$version.tgz"
