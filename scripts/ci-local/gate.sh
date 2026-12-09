#!/bin/sh
# A gate mode in the isolated runner (scripts/sandbox.py gate --mode MODE,
# which scripts/quality-gate.sh starts for every mode that may run on the
# development machine: AGENTS.md rule 15). The tree is the change's working
# tree at /src.
#
#   local          the changed gate restricted to GATEWAY_GATE_STAGES=local
#                  (quality-gate-checks.sh): the affected unit tests and the
#                  private-only checks the diff selects; the PostgreSQL stage
#                  only with --postgres (the launcher then started the
#                  services). The public export is pre's.
#   pre, fix       the fixers (and, for pre, the quick checks and the public
#                  export's); the launcher copies the files they changed back
#                  into the working tree
#   changed, fast  the gate of that name, with the test services
#   release-local  the release gate's local half, by GATEWAY_GATE_GROUP
#
# Semgrep, which runs in a container of its own, is the launcher's after
# this, when the gate says so.
set -eu
cd /src
export OPENAPI_PYTHON="$HOME/.cache/m7gtw-tooling/openapi/bin/python"
case "${SANDBOX_GATE_MODE:-local}" in
  local) GATEWAY_GATE_STAGES=local exec sh scripts/quality-gate.sh changed ;;
  # (release-local: the launcher ran go mod verify first, on the harness-only
  # proof image.)
  pre | fix | changed | fast | release-local) exec sh scripts/quality-gate.sh "$SANDBOX_GATE_MODE" ;;
  *) echo "gate.sh: unknown mode ${SANDBOX_GATE_MODE}" >&2; exit 2 ;;
esac
