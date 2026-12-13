#!/usr/bin/env bash
# Exit successfully only for a direct integration touching the generated
# release record and feature baseline.
set -euo pipefail
base=${1:?base}; head=${2:?head}
[[ "$base" =~ ^[a-f0-9]{40}$ && "$head" =~ ^[a-f0-9]{40}$ ]]
[[ "$(git rev-parse HEAD)" == "$base" && "$(git show -s --format=%P "$head")" == "$base" ]]
version=$(git show "$base:release/next-version")
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
paths=$(mktemp); trap 'rm -f "$paths"' EXIT
git diff --no-renames --name-only -z "$base" "$head" > "$paths"
printf '%s\0' RELEASED.md scripts/release-content-baseline.json | cmp - "$paths"
for revision in "$base" "$head"; do
  for path in RELEASED.md scripts/release-content-baseline.json; do
    [[ "$(git ls-tree "$revision" -- "$path" | cut -d' ' -f1)" == 100644 ]]
  done
done
