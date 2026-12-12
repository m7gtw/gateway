#!/bin/sh
# Preserve the script entry point and its exit codes for callers outside Go.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go build -o "$work/publish-release-chart" ./scripts/publish-release-chart
"$work/publish-release-chart" "$@"
