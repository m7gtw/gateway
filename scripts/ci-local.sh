#!/bin/sh
# The public CI on this machine, before a push: the public tree built by the
# export, the workflow's jobs in a clean Linux container, a pass recorded
# under the exported tree's hash. scripts/ci_local.py documents it.
#
#   scripts/ci-local.sh [--rev REV] [--clean] [--rerun] [--job NAME] [--cpus N]
#   scripts/ci-local.sh check [--rev REV]
set -eu
exec python3 "$(dirname "$0")/ci_local.py" "$@"
