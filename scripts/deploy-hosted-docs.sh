#!/bin/sh
# Kept for older runbooks: the docs and the landing pages are one
# Pages deployment, so publishing the docs alone would remove the landing
# page and the Functions. This runs scripts/deploy-site.sh with the same
# flags (--preview, --offline).
set -eu
exec sh "$(dirname "$0")/deploy-site.sh" "$@"
