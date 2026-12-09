#!/bin/sh
set -eu
repo=$(pwd -P)
root=$(git rev-parse --show-toplevel 2>/dev/null || true)
if [ "$repo" != "$root" ]; then
  echo 'This project is inside a parent Git repository. Do not change its hooksPath; use scripts/quality-gate.sh directly.' >&2
  exit 1
fi
git config --local core.hooksPath .githooks
echo 'Project hooks enabled.'
