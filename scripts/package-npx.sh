#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
repo=$(pwd)
mode="${1:-host}"
if [ "$mode" != host ] && [ "$mode" != all ]; then
  echo 'usage: scripts/package-npx.sh [host|all]' >&2
  exit 2
fi
if [ ! -d web/node_modules ]; then npm --prefix web ci --ignore-scripts --no-audit --no-fund; fi
if [ "${GATEWAY_SKIP_UI_BUILD:-0}" != 1 ]; then npm --prefix web run build; fi
if [ ! -f web/dist/index.html ]; then echo 'web/dist is missing' >&2; exit 1; fi
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp deploy/npx/package.json "$stage/package.json"
mkdir -p "$stage/bin" "$stage/binaries" "$stage/config" dist/npx
cp deploy/npx/bin/gateway.mjs "$stage/bin/gateway.mjs"
cp deploy/npx/bin/target.mjs "$stage/bin/target.mjs"
go run ./cmd/edition -out "$stage/defaults"
cp "$stage/defaults/config/gateway.yaml" "$stage/config/gateway.yaml"
cp "$stage/defaults/config/edition-defaults.json" "$stage/config/edition-defaults.json"
rm -rf "$stage/defaults"
# Each binary reports the version of the package that carries it.
version=$(node -p 'require("./deploy/npx/package.json").version')
if [ "$mode" = all ]; then
  targets='darwin amd64 darwin arm64 linux amd64 linux arm64 windows amd64'
  set -- $targets
  while [ "$#" -gt 0 ]; do
    goos="$1"; goarch="$2"; shift 2
    extension=''; if [ "$goos" = windows ]; then extension='.exe'; fi
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/binaries/$goos-$goarch$extension" ./cmd/gateway
  done
else
  goos=$(go env GOOS)
  goarch=$(go env GOARCH)
  extension=''; if [ "$goos" = windows ]; then extension='.exe'; fi
  CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/binaries/$goos-$goarch$extension" ./cmd/gateway
fi
(cd "$stage" && npm pack --pack-destination "$repo/dist/npx" --silent)
