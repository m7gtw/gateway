#!/bin/sh
# A job of the public CI on this machine: the workflow's jobs on a clone of
# one commit, in a clean Linux container, a pass recorded under the commit's
# tree hash. scripts/ci_local.py documents it.
#
#   scripts/ci-local.sh [--rev REV] [--clean] [--rerun] [--job NAME] [--cpus N]
#   scripts/ci-local.sh check [--rev REV]
set -eu
exec python3 "$(dirname "$0")/ci_local.py" "$@"
