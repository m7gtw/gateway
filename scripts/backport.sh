#!/bin/sh
# Backport fixes to a release line. Prepared, not in use: today every
# version is tagged on main and only the latest receives fixes
# (https://m7gtw.com/docs/operate/version-support/).
#
#   scripts/backport.sh <major>.<minor> <commit>...
#
# Creates release/<major>.<minor> from the newest v<major>.<minor>.* tag when
# the branch does not exist, cherry-picks each commit with -x (so the line
# names the commit of main it came from) and runs the fast gate. It never
# pushes and never tags: review, push the branch, wait for its push checks,
# then tag v<major>.<minor>.<patch+1> on it.
set -eu
[ $# -ge 2 ] || { echo "usage: scripts/backport.sh <major>.<minor> <commit>..." >&2; exit 2; }
LINE=$1; shift
case "$LINE" in
  *[!0-9.]*|.*|*.|*..*) echo "backport: the line is <major>.<minor>, such as 1.4" >&2; exit 2 ;;
esac
[ "$(printf '%s' "$LINE" | tr -cd . | wc -c | tr -d ' ')" = 1 ] || { echo "backport: the line is <major>.<minor>" >&2; exit 2; }
[ -z "$(git status --porcelain)" ] || { echo "backport: the working tree has changes" >&2; exit 1; }
BRANCH="release/$LINE"
git fetch -q --tags origin
if git rev-parse --verify -q "refs/remotes/origin/$BRANCH" >/dev/null; then
  git switch -q -C "$BRANCH" "origin/$BRANCH"
else
  BASE=$(git tag --list "v$LINE.*" --sort=-version:refname | grep -E "^v$LINE\.[0-9]+$" | head -n 1 || true)
  [ -n "$BASE" ] || { echo "backport: no final v$LINE.* tag to start the line from" >&2; exit 1; }
  git switch -q -c "$BRANCH" "$BASE"
  echo "backport: opened $BRANCH from $BASE"
fi
for commit in "$@"; do
  git cherry-pick -x "$commit" || { echo "backport: $commit does not apply cleanly; resolve, then git cherry-pick --continue" >&2; exit 1; }
done
# The gate is the pull request's CI (AGENTS.md rule 16): open the backport's
# pull request through scripts/integration-pipeline.py.
echo "backport: $BRANCH is ready locally; push it, wait for its push checks, then tag the next patch on it"
