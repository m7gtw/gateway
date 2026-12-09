#!/bin/sh
# Entry of every runner container (scripts/sandbox.py):
#
#   runner.sh [--probe] -- COMMAND...
#
# The home is a tmpfs: the pinned tools of the image are linked where the
# gate looks for them (~/.cache/m7gtw-tooling). With --probe (every
# test-phase container) the container first proves its own isolation
# (probe.py --quick: no Docker socket, no credential path, no route out, no
# capability, read-only root) and runs nothing if one property fails.
set -eu
mkdir -p "$HOME/.cache"
ln -sfn /opt/m7gtw-tooling "$HOME/.cache/m7gtw-tooling"
probe=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --probe) probe=1; shift ;;
    --) shift; break ;;
    *) echo "runner.sh: unexpected $1" >&2; exit 2 ;;
  esac
done
if [ "$probe" = 1 ]; then
  python3 -I /harness/probe.py --quick
fi
exec "$@"
