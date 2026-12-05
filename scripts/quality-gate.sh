#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
mode="${1:-fast}"
case "$mode" in
  fast|full|release) ;;
  # The public repository's gate: the fast gate without the steps whose
  # inputs stay in the private repository (quality-gate-checks.sh).
  public) mode=fast; GATEWAY_GATE_PROFILE=public; export GATEWAY_GATE_PROFILE ;;
  *) echo 'usage: scripts/quality-gate.sh [fast|full|release|public]' >&2; exit 2 ;;
esac
if [ "$#" -gt 0 ]; then shift; fi
if [ "$#" -ne 0 ]; then
  echo 'usage: scripts/quality-gate.sh [fast|full|release|public]' >&2
  exit 2
fi
# Full/release include both complete sequential Go rounds and browser/package
# checks. Their aggregate budget is distinct from each test's own deadline.
# On a 12-core machine everything before the race round of the
# gateway groups already took 56 minutes, so one hour could never finish:
# four hours leave room for the race round.
command_timeout=1800
if [ "$mode" != fast ]; then
  command_timeout=14400
fi
exec python3 "$root/scripts/with-test-services.py" --gate-mode "$mode" --command-timeout-seconds "$command_timeout" -- sh "$root/scripts/quality-gate-checks.sh" "$mode"
