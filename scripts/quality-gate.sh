#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
mode="${1:-fast}"
requested=$mode
# Nothing of m7gtw runs on the development machine itself (AGENTS.md
# rule 15). On this machine every mode
# runs in the isolated runner and full, release and the public modes in CI
# only, so this block comes first and does nothing else: it reads the main
# checkout recorded once outside every repository
# (~/.config/m7gtw-sandbox/harness, the one reader HARNESS_READER of
# scripts/sandbox.py) and hands the mode to that checkout's launcher, never
# this tree's copy. Isolation is never macOS, and is a GitHub-hosted runner
# (GITHUB_ACTIONS) or the runner container (CI_SANDBOX with its harness
# mounted at /harness); uname and the harness are named by absolute path
# (the stub tests rewrite their copy of this file instead).
gate_isolated() {
  [ "$(/usr/bin/uname -s)" != Darwin ] && {
    [ "${GITHUB_ACTIONS:-}" = true ] \
      || { [ "${CI_SANDBOX:-}" = 1 ] && [ -f "/harness/runner.sh" ]; }
  }
}
if ! gate_isolated; then
  case "$mode" in
    pre|fix|changed|fast|local|release-local)
      if [ "$#" -gt 0 ]; then shift; fi
      main=$(python3 -I -S -c 'import os, stat, sys
p = os.path.join(os.environ.get("HOME", "/nonexistent"), ".config/m7gtw-sandbox/harness")
try:
    s = os.lstat(p)
    if not stat.S_ISREG(s.st_mode) or s.st_size > 65536:
        sys.exit(1)
    with open(p, encoding="utf-8", errors="replace") as f:
        t = f.read(65536)
except OSError:
    sys.exit(1)
r = [x.strip() for x in t.splitlines() if x.strip() and not x.strip().startswith("#")]
if not r or not all(x.startswith("/") for x in r):
    sys.exit(1)
print("\n".join(r))' | head -n 1) || main=
      case "$main" in
        /*) ;;
        *) echo "quality-gate.sh: no main checkout recorded in ~/.config/m7gtw-sandbox/harness; record it once from the main checkout (python3 scripts/sandbox.py record-main)" >&2
           exit 2 ;;
      esac
      exec python3 -I -S "$main/scripts/sandbox.py" gate --tree "$root" --mode "$mode" "$@" ;;
    full|release|public|public-release)
      echo "quality-gate.sh $mode runs in CI only, never on this machine (AGENTS.md rule 15): the public CI's release jobs and full.yml run it; here run scripts/quality-gate.sh release-local or changed, which run in the isolated runner" >&2
      exit 2 ;;
  esac
fi
# GATEWAY_GATE_STAGES makes a gate run part of itself. It belongs to a CI job
# (one stage each) and to pre below; inherited by accident on a workstation
# it would run one stage and print "passed", so it is refused there.
if [ -n "${GATEWAY_GATE_STAGES:-}" ] && [ -z "${CI:-}" ] && [ "$mode" != fix ] \
    && ! { [ "${GATEWAY_GATE_STAGES}" = local ] && [ -n "${CI_SANDBOX:-}" ]; }; then
  echo "quality-gate.sh: GATEWAY_GATE_STAGES=$GATEWAY_GATE_STAGES is set in this shell: the gate would run only part of itself. Unset it (it is for CI jobs; scripts/quality-gate.sh pre is the partial run for a workstation)" >&2
  exit 2
fi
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
  # The release gate of the public repository's tree: what its CI runs on
  # every push to main, one job per group or shard (GATEWAY_GATE_GROUP,
  # GATEWAY_GATE_SHARD), the evidence a release is tagged on
  # (scripts/release-evidence.py).
  public-release) mode=release; GATEWAY_GATE_PROFILE=public; export GATEWAY_GATE_PROFILE ;;
  # Not a gate: every fix the machine can apply (formatters, generated
  # files, baselines that only shrink), run before a gate so
  # only what a person must decide is left (scripts/gate_fix.py).
  fix) shift; exec python3 "$root/scripts/gate_fix.py" "$@" ;;
  # Before a change is reported done: every fix the machine can apply, then the
  # static checks its diff selects that need no console build (the selection
  # map, the whole-tree and documentation checks, release content, formats,
  # manifests). About a minute; what it prints is what is left for a person.
  # It is not the hand-off gate: changed still runs before the hand-off.
  pre)
    python3 "$root/scripts/gate_fix.py" || echo 'quality-gate.sh pre: a fixer could not finish (above); the checks still run' >&2
    mode=changed; requested=pre; GATEWAY_GATE_STAGES=quick; export GATEWAY_GATE_STAGES ;;
  # The local gate: the changed gate's affected unit tests and
  # private-only checks, which the launcher above starts in the isolated
  # runner (--postgres adds the PostgreSQL stage, for a store, migration or
  # persistence change). Inside the runner it is the launcher's command
  # (scripts/ci-local/gate.sh), never this script's.
  local)
    echo 'quality-gate.sh local starts the isolated runner from this machine; inside it the gate runs as changed with GATEWAY_GATE_STAGES=local' >&2
    exit 2 ;;
  # The part of the release gate the public CI does not run: every
  # section but those marked public_ci in quality-gate-checks.sh, which the
  # public repository's CI runs on the exported commit on every push to
  # main. Run it by group, in parallel worktrees (skills/release).
  release-local) mode=release; GATEWAY_GATE_PROFILE=release-local; export GATEWAY_GATE_PROFILE ;;
  *) echo 'usage: scripts/quality-gate.sh [fast|full|release|changed|public|public-release|release-local|fix|pre|local [--postgres]]' >&2; exit 2 ;;
esac
if [ "$#" -gt 0 ]; then shift; fi
if [ "$#" -ne 0 ]; then
  echo 'usage: scripts/quality-gate.sh [fast|full|release|changed|public|public-release|release-local|fix|pre|local [--postgres]]' >&2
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
# fast and changed: 1800 s is the least the budget can be, not what it is. The
# runner prints, before anything runs, what the run should take from the
# times of earlier runs (the PostgreSQL step counts 25 minutes until a run
# has timed it), and sets the budget to twice that plus ten minutes, more on
# a loaded machine, two hours at most (a
# changed run that reaches the PostgreSQL stage under load never fitted
# 1800 s and said so only when the budget ended). GATEWAY_GATE_BUDGET_SECONDS
# sets it by hand.
set --
if [ "$requested" = fast ] || [ "$requested" = changed ]; then
  set -- --budget-from-records
fi
exec python3 "$root/scripts/with-test-services.py" --gate-mode "$mode" --command-timeout-seconds "$command_timeout" "$@" -- sh "$root/scripts/quality-gate-checks.sh" "$mode"
