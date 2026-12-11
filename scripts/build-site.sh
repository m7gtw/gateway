#!/bin/sh
# Build everything https://m7gtw.com serves into the Cloudflare
# Pages deploy directory site/dist/:
#   1. the hosted docs at /docs (scripts/build-hosted-docs.sh, with its checks);
#   2. the landing, legal and blog pages, in English (site/landing, Astro),
#      installed from their pinned lockfile without install scripts;
#   3. the m7 ai knowledge index from the published docs (site/build/);
#   4. the join of the two, with the site-wide _headers, _routes.json,
#      robots.txt, sitemaps and llms files (site/scripts/assemble.mjs);
#   5. the offline checks of the pages outside /docs (site/scripts/check-site.mjs).
# The Pages Functions (/api/ask, /api/contact) are site/functions/ and are
# bundled by wrangler at deploy time (.github/workflows/deploy-site.yml).
# Pass --offline to install from the local npm cache only.
set -eu
cd "$(dirname "$0")/.."
offline=""
for arg in "$@"; do
  case "$arg" in
    --offline) offline="--offline" ;;
    *) echo 'usage: scripts/build-site.sh [--offline]' >&2; exit 2 ;;
  esac
done
# shellcheck disable=SC2086 # $offline is one optional flag
sh scripts/build-hosted-docs.sh $offline
# shellcheck disable=SC2086
npm --prefix site/landing ci --ignore-scripts --no-audit --no-fund $offline
rm -rf site/landing/dist
npm --prefix site/landing run build
node site/scripts/build-knowledge.mjs
node site/scripts/assemble.mjs
node site/scripts/check-site.mjs
echo "deploy directory: $(pwd)/site/dist"
