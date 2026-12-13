#!/bin/sh
# Hermetic source-client integration; the outer gate owns PostgreSQL.
set -eu
cd "$(dirname "$0")/.."
: "${GATEWAY_TEST_DATABASE_URL:?Run through the owned test-services runner}"
: "${GATEWAY_TEST_RUN_ID:?An owned test run is required}"
if [ "$#" -gt 1 ]; then echo "usage: verify-prompt-sdk.sh [absolute-client-directory]" >&2; exit 2; fi
client_path="${1:-$PWD/clients/python}"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
# Exercise the native release build that the package check just compiled. Identical
# compiler options also let Go reuse that work when both checks share a runner.
version=$(node -p 'require("./deploy/npx/package.json").version')
CGO_ENABLED=0 GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go build -trimpath \
  -ldflags "-s -w -X main.version=$version" -o "$stage/gateway" ./cmd/gateway
# The TypeScript and Go clients run against the same gateway.
(cd clients/go && CGO_ENABLED=0 GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go build -o "$stage/prompt-driver" ./internal/driver)
python3 scripts/certify-prompt-sdk.py --binary "$stage/gateway" --client-path "$client_path" --typescript-client "$PWD/clients/typescript" --go-driver "$stage/prompt-driver"
