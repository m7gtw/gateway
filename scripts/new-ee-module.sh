#!/bin/sh
# Run the scaffolder with its own status, including status 2 for invalid input.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
(cd "$root" && GOFLAGS= GOOS= GOARCH= go build -o "$scratch/new-ee-module" ./scripts/new-ee-module)
"$scratch/new-ee-module" "$@"
