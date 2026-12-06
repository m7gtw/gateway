#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
mode="${1:-fast}"
requested=$mode
case "$mode" in
  fast|full|release) ;;
  # The fast gate restricted to what the change can affect: the diff
  # against the merge-base with GATEWAY_GATE_BASE (else origin/main) selects
  # the sections (scripts/gate_select.py). Run it before handing a change off;
  # full and release always run everything.
  changed) ;;
  # The public repository's gate: the fast gate without the steps whose
  # inputs stay in the private repository (quality-gate-checks.sh).
  public) mode=fast; GATEWAY_GATE_PROFILE=public; export GATEWAY_GATE_PROFILE ;;
  *) echo 'usage: scripts/quality-gate.sh [fast|full|release|changed|public]' >&2; exit 2 ;;
esac
if [ "$#" -gt 0 ]; then shift; fi
if [ "$#" -ne 0 ]; then
  echo 'usage: scripts/quality-gate.sh [fast|full|release|changed|public]' >&2
  exit 2
fi
# Full/release include both complete sequential Go rounds and browser/package
# checks. Their aggregate budget is distinct from each test's own deadline.
# On a 12-core machine everything before the race round of the
# gateway groups already took 56 minutes, so one hour could never finish:
# four hours leave room for the race round.
command_timeout=1800
if [ "$mode" != fast ] && [ "$mode" != changed ]; then
  command_timeout=14400
fi
# The public profile runs the fast gate from scratch on a hosted runner, with
# no reused sections: static, unit and PostgreSQL stages together pass 30
# minutes there (static 369 s and unit 946 s before PostgreSQL started, on
# 2026-12-06). Its budget stays under the CI job's 90-minute limit, which
# also covers checkout and tool setup.
# Keyed on the argument, not on GATEWAY_GATE_PROFILE: the public gate exports
# that variable, so every gate its tests start would inherit the budget.
if [ "$requested" = public ]; then
  command_timeout=4800
fi
exec python3 "$root/scripts/with-test-services.py" --gate-mode "$mode" --command-timeout-seconds "$command_timeout" -- sh "$root/scripts/quality-gate-checks.sh" "$mode"
