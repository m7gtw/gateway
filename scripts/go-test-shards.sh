#!/bin/sh
# Build for the host and keep the Go test process's exit status.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
(cd "$root" && GOFLAGS= GOOS= GOARCH= go build -o "$scratch/go-test-shards" ./scripts/go-test-shards)
M7GTW_TEST_SHARDS_ROOT="$root" "$scratch/go-test-shards" "$@"
