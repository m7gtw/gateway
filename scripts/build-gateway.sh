#!/bin/sh
# Build a native executable and its matching public default deployment profiles.
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -gt 1 ]; then echo 'usage: scripts/build-gateway.sh [new-output-directory]' >&2; exit 2; fi
output="${1:-dist/native}"
if [ -e "$output" ]; then echo 'output directory must not exist' >&2; exit 2; fi
if [ ! -d web/node_modules ]; then npm --prefix web ci --no-audit --no-fund; fi
npm --prefix web run build
go run ./cmd/edition -out "$output"
# The executable reports the NPX package's version, so both channels name one release.
version=$(node -p 'require("./deploy/npx/package.json").version')
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$output/gateway" ./cmd/gateway
