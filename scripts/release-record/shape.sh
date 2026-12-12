#!/usr/bin/env bash
# Exit successfully only for a direct integration touching the generated
# release record, baseline and regular English Markdown posts.
set -euo pipefail
base=${1:?base}; head=${2:?head}
[[ "$base" =~ ^[a-f0-9]{40}$ && "$head" =~ ^[a-f0-9]{40}$ ]]
[[ "$(git rev-parse HEAD)" == "$base" && "$(git show -s --format=%P "$head")" == "$base" ]]
version=$(git show "$base:release/next-version")
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
index="site/landing/src/content/blog/en/m7gtw-${version//./-}.md"
paths=$(mktemp); trap 'rm -f "$paths"' EXIT
git diff --no-renames --name-only -z "$base" "$head" > "$paths"
record=0 baseline=0 release=0
while IFS= read -r -d '' path; do
  [[ "$(git ls-tree "$head" -- "$path" | cut -d' ' -f1)" == 100644 ]]
  case "$path" in
    RELEASED.md) record=1;;
    scripts/release-content-baseline.json) baseline=1;;
    "$index") release=1;;
    *) [[ "$path" =~ ^site/landing/src/content/blog/en/[a-z0-9]+(-[a-z0-9]+)*\.md$ ]];;
  esac
done < "$paths"
(( record && baseline && release ))
