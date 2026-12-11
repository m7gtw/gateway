#!/bin/sh
# Build the documentation site for https://m7gtw.com/docs into the
# Cloudflare Pages deploy directory docs-site/dist-hosted/:
#   1. npm ci from the pinned lockfile, without install scripts;
#   2. the hosted build of the site (DOCS_SITE_TARGET=hosted), under /docs/;
#   3. the Pages root: _headers, _redirects, robots.txt, llms.txt, 404.html;
#   4. the offline checks of the result (links, SEO, CSP, budgets).
# The docs-only upload was retired: the site workflow deploys docs and landing together. The gateway
# build that docs_site.dir serves is still `npm --prefix docs-site run build`
# (docs-site/dist/); the two never share an output directory.
# Pass --offline to install from the local npm cache only.
set -eu
cd "$(dirname "$0")/.."
offline=""
for arg in "$@"; do
  case "$arg" in
    --offline) offline="--offline" ;;
    *) echo 'usage: scripts/build-hosted-docs.sh [--offline]' >&2; exit 2 ;;
  esac
done
# shellcheck disable=SC2086 # $offline is one optional flag
npm --prefix docs-site ci --ignore-scripts --no-audit --no-fund $offline
rm -rf docs-site/dist-hosted
DOCS_SITE_TARGET=hosted npm --prefix docs-site run build
node docs-site/scripts/hosted-finish.mjs
node docs-site/scripts/check-hosted.mjs
echo "deploy directory: $(pwd)/docs-site/dist-hosted"
