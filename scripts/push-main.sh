#!/bin/sh
# Push main, then deploy m7gtw.com from it: the docs, the landing page
# and the blog follow main without anyone having to remember them.
#
#   scripts/push-main.sh
#   scripts/push-main.sh --publish-only
#
# The integration's one way to push main: after scripts/quality-gate.sh fast
# (or the integration's merge script, which runs it) is green. In order:
#   1. refuses unless this is the main branch with a clean tree, so the site
#      is built from exactly what is pushed;
#   2. git push origin main;
#   3. scripts/deploy-site.sh: builds the site with every offline check and
#      deploys only what changed since the last deploy (nothing, when the
#      push changed nothing the site shows).
# It no longer asks for the clean-Linux record of scripts/ci-local.sh, since
# one full Linux run is enough: the export goes by pull request
# (scripts/public-export/open-pull-request.sh), and the public CI on that
# pull request, which the public repository's rule requires with no bypass
# before its main moves, is the one full Linux run. ci-local stays the tool
# that reproduces a failure of that CI here, job by job; the direct export
# onto the public clone's main still asks for its record.
# What only publishes never waits behind code: a push whose units (the
# first-parent commits of origin/main..HEAD: a branch's merge, a direct
# commit) hold both publish-only ones (site/, docs/, docs-site/,
# README.md, .github/readme/) and code ones is refused, with the units named
# (scripts/push_units.py). --publish-only ships the publish-only units first:
# it rebuilds them on origin/main in order, runs the docs gate on the result
# (scripts/quality-gate.sh changed against origin/main), pushes it, deploys
# the site and merges the pushed main back into main, so the code units
# follow in the next push.
#
# A failed deploy fails this script, loudly, after the push: main is pushed
# and the site is behind it until scripts/deploy-site.sh succeeds. Actions
# minutes stay unused (docs/ci.md#deploying-the-site-from-ci is the
# alternative). The Cloudflare token comes from .env.local through
# scripts/cloudflare-env.sh and is never printed.
set -eu
cd "$(dirname "$0")/.."
publish_only=0
if [ "$#" -eq 1 ] && [ "$1" = --publish-only ]; then
  publish_only=1
elif [ "$#" -ne 0 ]; then
  echo 'usage: scripts/push-main.sh [--publish-only]' >&2
  exit 2
fi
branch=$(git symbolic-ref --quiet --short HEAD || true)
if [ "$branch" != main ]; then
  echo "push-main: on '${branch:-a detached HEAD}', not main; nothing was pushed" >&2
  exit 2
fi
if [ -n "$(git status --porcelain)" ]; then
  echo 'push-main: the tree has uncommitted changes; commit or stash them, the site is built from what is pushed. Nothing was pushed' >&2
  exit 2
fi
deploy() {
  echo "push-main: pushed $(git rev-parse --short "$1"); deploying m7gtw.com"
  if ! sh scripts/deploy-site.sh; then
    echo "push-main: DEPLOY FAILED. main is pushed, but m7gtw.com does not show it yet. Fix the cause above and run scripts/deploy-site.sh until it succeeds." >&2
    exit 1
  fi
}
if [ "$publish_only" = 1 ]; then
  # The units are counted against origin/main as it is now.
  git fetch --quiet origin main
  units=$(python3 scripts/push_units.py publish)
  if [ -z "$units" ]; then
    echo 'push-main: no publish-only unit to ship; nothing was pushed' >&2
    exit 2
  fi
  back_to_main() {
    git cherry-pick --abort >/dev/null 2>&1 || true
    git checkout --quiet main
    git branch --quiet -D publish-only >/dev/null 2>&1 || true
  }
  # Rebuilt on origin/main in order, on a branch of its own: main is not
  # moved until the copy is pushed.
  git checkout --quiet -B publish-only origin/main
  for unit in $units; do
    picked=0
    if [ -n "$(git rev-list --parents -n 1 "$unit" | cut -d' ' -f3)" ]; then
      git cherry-pick -m 1 "$unit" >/dev/null 2>&1 || picked=$?
    else
      git cherry-pick "$unit" >/dev/null 2>&1 || picked=$?
    fi
    if [ "$picked" != 0 ]; then
      if [ -z "$(git status --porcelain)" ]; then
        # Its change is already on origin/main: nothing to commit, no empty commit.
        git cherry-pick --skip >/dev/null 2>&1 || true
        continue
      fi
      back_to_main
      echo "push-main: the publish-only unit $(git rev-parse --short "$unit") does not apply on origin/main by itself (it builds on a code unit): it ships with that code. Nothing was pushed" >&2
      exit 2
    fi
  done
  if [ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ]; then
    back_to_main
    echo 'push-main: every publish-only unit is already on origin/main; nothing was pushed' >&2
    exit 2
  fi
  if [ -n "${PUSH_MAIN_DOCS_GATE:-}" ]; then
    echo "push-main: PUSH_MAIN_DOCS_GATE replaces the docs gate with: $PUSH_MAIN_DOCS_GATE" >&2
  fi
  gated=0
  GATEWAY_GATE_BASE=origin/main ${PUSH_MAIN_DOCS_GATE:-sh scripts/quality-gate.sh changed} || gated=$?
  if [ "$gated" != 0 ]; then
    back_to_main
    echo 'push-main: the docs gate failed on the publish-only units; nothing was pushed' >&2
    exit 1
  fi
  shipped=$(git rev-parse HEAD)
  if ! git push origin publish-only:main; then
    back_to_main
    echo 'push-main: the push of the publish-only units failed; main is where it was and nothing was pushed' >&2
    exit 1
  fi
  back_to_main
  git fetch --quiet origin main
  if ! git merge --quiet --no-edit origin/main; then
    git merge --abort >/dev/null 2>&1 || true
    echo "push-main: the publish-only units are pushed ($(git rev-parse --short "$shipped")), but origin/main does not merge back into main cleanly; merge it by hand before the next push" >&2
    deploy "$shipped"
    exit 1
  fi
  deploy "$shipped"
  echo 'push-main: the publish-only units are pushed and m7gtw.com shows them; scripts/push-main.sh pushes the rest'
  exit 0
fi
python3 scripts/push_units.py check || { echo 'push-main: nothing was pushed' >&2; exit 2; }
if [ "$(python3 scripts/push_units.py kind)" = publish ]; then
  echo 'push-main: only publish-only units: pushed right away'
fi
git push origin main
deploy HEAD
echo 'push-main: done; main is pushed and m7gtw.com shows it'
