#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mode="${1:-fast}"
if [ "${GATEWAY_GATE_RUNNER:-}" != "$mode" ]; then
  echo "Use scripts/quality-gate.sh; checks require the owned runner." >&2
  exit 2
fi
if [ "$mode" != fast ] && [ "$mode" != full ] && [ "$mode" != release ] && [ "$mode" != changed ]; then
  echo 'usage: scripts/quality-gate.sh [fast|full|release|changed]' >&2
  exit 2
fi
# changed is the fast gate restricted to the sections the change can
# affect (scripts/gate_select.py decides them from the diff); every other mode
# runs every section. Below, it is the fast gate with a selection.
selecting=0
gate_requested=$mode
if [ "$mode" = changed ]; then
  mode=fast
  selecting=1
fi
# GATEWAY_GATE_GROUP splits the release gate into parallel parts for CI
# (.github/workflows/full.yml). Each step below belongs to a
# group, and the groups' union is exactly the whole gate; unset or "all" runs
# everything in the original order. scripts/test_gate_groups.py checks that
# the workflow runs every group.
group="${GATEWAY_GATE_GROUP:-all}"
case "$group" in
  all | checks | package | security | dynamic-scan | browser | go | go-race) ;;
  *) echo 'GATEWAY_GATE_GROUP must be all, checks, package, security, dynamic-scan, browser, go or go-race' >&2; exit 2 ;;
esac
if [ "$group" != all ] && [ "$mode" != release ]; then
  echo 'GATEWAY_GATE_GROUP splits only the release gate' >&2
  exit 2
fi
# GATEWAY_GATE_SHARD=K/N splits one group further into N parallel CI jobs:
# the browser suite through Playwright's --shard and the Go rounds
# through go-test-shards.py --shard, whose own tests prove its shards cover
# the plan exactly once. Only those three groups of the release gate take it,
# and the go and postgres stages of the fast gate, one stage per job
# (GATEWAY_GATE_STAGES, below): the public CI splits the Go round with
# go-test-shards.py --shard and the PostgreSQL step with
# gateway-postgres-tests.py --shard, whose tests prove the same.
shard="${GATEWAY_GATE_SHARD:-}"
if [ -n "$shard" ]; then
  if [ "$mode" = release ]; then
    case "$group" in
      browser | go | go-race) ;;
      *) echo 'GATEWAY_GATE_SHARD splits only the browser, go and go-race groups of the release gate' >&2; exit 2 ;;
    esac
  elif [ "$mode" != fast ] || [ "$selecting" = 1 ]; then
    echo 'GATEWAY_GATE_SHARD splits only the release gate and the fast gate' >&2
    exit 2
  else
    case "${GATEWAY_GATE_STAGES:-}" in
      go | postgres) ;;
      *) echo 'GATEWAY_GATE_SHARD splits the fast gate only with GATEWAY_GATE_STAGES=go or GATEWAY_GATE_STAGES=postgres' >&2; exit 2 ;;
    esac
  fi
  if ! printf '%s\n' "$shard" | grep -Eq '^[1-9][0-9]?/[1-9][0-9]?$' \
      || [ "${shard%/*}" -gt "${shard#*/}" ]; then
    echo 'GATEWAY_GATE_SHARD must be K/N with 1 <= K <= N, such as 2/4' >&2
    exit 2
  fi
fi
# GATEWAY_GATE_PROFILE=public is the gate of the public repository: a profile
# of fast (scripts/quality-gate.sh public, on every pull request and push) and
# of release (scripts/quality-gate.sh public-release, the release groups the
# public CI runs on every push to main, one job per group or shard), never of
# full or changed.
profile="${GATEWAY_GATE_PROFILE:-private}"
case "$profile" in
  private | public) ;;
  *) echo 'GATEWAY_GATE_PROFILE must be private or public' >&2; exit 2 ;;
esac
if [ "$profile" = public ] && { [ "$mode" = full ] || [ "$selecting" = 1 ]; }; then
  echo 'the public profile is a profile of the fast and release gates' >&2
  exit 2
fi
# public_ci marks a section the public repository's CI runs for a release:
# its release groups (scripts/quality-gate.sh public-release) run on every
# push to main, and a release is tagged only on a commit where every one of
# them passed (scripts/release-evidence.py, in the tag's version job). Only
# a section whose inputs the public tree holds unchanged may carry it
# (scripts/test_gate_groups.py). It sits right before section in the
# condition, so the mark always belongs to the section that follows.
gate_public_ci=
public_ci() {
  gate_public_ci=1
}
# GATEWAY_GATE_STAGES runs only the named stages of the fast gate (static,
# unit, go, postgres, browser-export; unset or "all" runs every one), so CI can
# give each stage a job of its own and a failed stage reruns alone
# (gh run rerun --failed). The sections every stage builds on (the console's
# dependencies and build) run in every job. scripts/test_public_gate.py
# proves the stages' union is the whole gate and that the public workflow
# runs every stage that has a step.
stages="${GATEWAY_GATE_STAGES:-all}"
gate_past_build=0
# "quick" is the author's check before delivery (scripts/quality-gate.sh pre):
# of the sections the change selects, the static ones that need no console
# build, which answer in about a minute, and the public export's checks
# when an exported path changed (on 2026-12-07 they failed late seven
# times, at the end of a batch's gate; they need no build either).
# "local" is the changed gate in the isolated runner (scripts/quality-gate.sh
# local): every selected section but the PostgreSQL stage (run only
# with GATEWAY_GATE_POSTGRES=1, which the launcher's --postgres sets with the
# services), the public export (pre's, on the host, where the private lists
# are) and Semgrep (a container of its own, which the launcher runs after
# the gate when the change selects it).
if [ "$stages" = quick ] || [ "$stages" = local ]; then
  if [ "$selecting" != 1 ]; then
    echo "GATEWAY_GATE_STAGES=$stages is a part of the changed gate (scripts/quality-gate.sh pre or local)" >&2
    exit 2
  fi
  if [ "$stages" = local ] && [ -z "${CI_SANDBOX:-}" ]; then
    echo 'GATEWAY_GATE_STAGES=local runs in the isolated runner only (scripts/quality-gate.sh local)' >&2
    exit 2
  fi
elif [ "$stages" != all ]; then
  if [ "$mode" != fast ] || [ "$selecting" = 1 ]; then
    echo 'GATEWAY_GATE_STAGES splits only the fast gate' >&2
    exit 2
  fi
  for gate_stage in $stages; do
    case "$gate_stage" in
      static | unit | go | postgres | browser-export) ;;
      *) echo 'GATEWAY_GATE_STAGES names static, unit, go, postgres and browser-export, space-separated' >&2; exit 2 ;;
    esac
  done
fi
stage_wanted() {
  [ "$stages" = all ] && return 0
  if [ "$stages" = quick ]; then
    case "$1" in 'console build') gate_past_build=1 ;; 'public export') return 0 ;; esac
    [ "$stage_name" = static ] && [ "$gate_past_build" = 0 ] && return 0
    return 1
  fi
  if [ "$stages" = local ]; then
    case "$1" in 'public export' | 'Semgrep over both trees') return 1 ;; esac
    if [ "$stage_name" = postgres ] && [ "${GATEWAY_GATE_POSTGRES:-}" != 1 ]; then
      return 1
    fi
    return 0
  fi
  case "$1" in 'console dependencies' | 'console build') return 0 ;; esac
  case " $stages " in *" $stage_name "*) return 0 ;; esac
  return 1
}
in_group() {
  [ "$group" = all ] && return 0
  for name in "$@"; do [ "$name" = "$group" ] && return 0; done
  return 1
}
# Stages and sections. The gate runs in five stages, cheapest first,
# and stops at the first failure (set -e), apart from the static stage, which
# runs all its sections and lists every failure at its end: static checks, the unit tests of
# the tooling, the console and the clients, the Go round, the PostgreSQL and
# analytics-store tests, then the browser suite, the export and the
# packaging. Each section names the areas whose change can break what it
# guards (scripts/gate_select.py lists them); fast, full and release select
# every area, changed only the ones the diff touches. Every section prints its
# time and every stage a summary, so a slow step is visible in any log.
selected_areas=all
gate_plan=
gate_state=
gate_report=
gate_skipped=
stage_name=
stage_start=0
section_name=
section_start=0
gate_clock() {
  gate_now=$(date +%s 2>/dev/null) || gate_now=
  case "$gate_now" in '' | *[!0-9]*) gate_now=0 ;; esac
}
affects() {
  [ "$selected_areas" = all ] && return 0
  for gate_area in "$@"; do
    case " $selected_areas " in *" $gate_area "*) return 0 ;; esac
  done
  return 1
}
# Evidence reuse (scripts/gate_records.py): a section that passed on
# identical inputs (content hashes of its areas' files, the shared inputs and
# the gate itself, tool versions, mode) is not run again; the gate prints
# whose evidence it reuses. GATEWAY_GATE_RERUN=1 runs everything.
gate_reused() {
  [ -n "$gate_state" ] && [ -f "$gate_state/reusable" ] || return 0
  awk -F '\t' -v name="$1" '$1 == name { print $2; exit }' "$gate_state/reusable"
}
# The producers: sections whose output later sections read (the console's
# build, which every Go package that embeds it and the browser specs need;
# the documentation site, whose build the landing's link check reads). They
# are never reused outright, but with a pass on identical inputs they are
# deferred: they run right before the first later section that runs,
# and not at all when every later section is reused. So a gate on a tree
# whose inputs equal a passing run's (the batch gate on a merge that
# brought nothing new) reuses every section and ends in seconds. Their
# commands live in functions, which a deferred run calls later; each command
# returns its failure explicitly, because a deferred producer runs inside
# section(), where set -e is ignored.
gate_console_build() {
  npm --prefix web run build || return
  # The public CI only: every file's time from its content, the build's
  # included, so Go's test-result cache, restored from the run that seeded
  # it, matches a package whose inputs did not change (it compares times,
  # and a fresh checkout has new ones). About a second;
  # scripts/normalize-mtimes.py.
  if [ "${GATEWAY_GATE_CONTENT_MTIMES:-}" = 1 ]; then
    python3 scripts/normalize-mtimes.py || return
  fi
}
gate_producer() {
  case "$1" in
    'console build') echo gate_console_build ;;
  esac
}
gate_deferrable() {
  [ -n "$gate_state" ] && [ -f "$gate_state/deferrable" ] || return 0
  awk -F '\t' -v name="$1" '$1 == name { print $2; exit }' "$gate_state/deferrable"
}
gate_deferred=
gate_run_deferred() {
  [ -n "$gate_deferred" ] || return 0
  gate_deferred_now=$gate_deferred
  gate_deferred=
  # One name per line, in the order the script reached them.
  printf '%s\n' "$gate_deferred_now" | sed '/^$/d' > "$gate_state/deferred-now"
  while IFS= read -r gate_name; do
    gate_clock
    section_name=$gate_name
    section_start=$gate_now
    echo "gate: $stage_name: $gate_name (deferred until now: a later section runs)"
    gate_producer_status=0
    $(gate_producer "$gate_name") < /dev/null || gate_producer_status=$?
    if [ "$gate_producer_status" != 0 ]; then
      gate_clock
      echo "gate: FAILED in stage $stage_name, section $gate_name (deferred), after $((gate_now - section_start))s" >&2
      python3 scripts/gate_fix.py --hint "$gate_name" >&2 || true
      printf '%s\t%s\n' "$gate_name" "$((gate_now - section_start))" >> "$gate_state/failed"
      section_name=
      exit "$gate_producer_status"
    fi
    close_section
  done < "$gate_state/deferred-now"
}
close_section() {
  if [ -n "$section_name" ]; then
    gate_clock
    echo "gate: $section_name passed in $((gate_now - section_start))s"
    if [ -n "$gate_state" ]; then
      printf '%s\t%s\n' "$section_name" "$((gate_now - section_start))" >> "$gate_state/passed"
    fi
    gate_report="$gate_report
  $((gate_now - section_start))s	$stage_name: $section_name"
    section_name=
  fi
}
# section NAME AREA...: true (and timed) when one of the areas is selected.
section() {
  close_section
  gate_section=$1
  shift
  gate_public_ci=
  if affects "$@"; then
    if ! stage_wanted "$gate_section"; then
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (another stage's job: GATEWAY_GATE_STAGES=$stages)"
      return 1
    fi
    gate_evidence=$(gate_reused "$gate_section")
    if [ -n "$gate_evidence" ]; then
      echo "gate: $stage_name: $gate_section reused, inputs unchanged since $gate_evidence"
      printf '%s\t%s\n' "$gate_section" "$gate_evidence" >> "$gate_state/reused"
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (reused: $gate_evidence)"
      return 1
    fi
    gate_evidence=$(gate_deferrable "$gate_section")
    if [ -n "$gate_evidence" ] && [ -n "$(gate_producer "$gate_section")" ]; then
      echo "gate: $stage_name: $gate_section deferred, inputs unchanged since $gate_evidence; it runs only before a later section that runs"
      printf '%s\t%s\n' "$gate_section" "$gate_evidence" >> "$gate_state/reused"
      gate_deferred="$gate_deferred
$gate_section"
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (deferred, then reused: $gate_evidence)"
      return 1
    fi
    # A section runs: what it may read from a deferred producer is built first.
    gate_run_deferred
    gate_clock
    section_name=$gate_section
    section_start=$gate_now
    echo "gate: $stage_name: $section_name"
    return 0
  fi
  gate_skipped="$gate_skipped
  $stage_name: $gate_section (selected by: $*)"
  if [ -n "$gate_state" ]; then
    printf '%s\t%s\n' "$gate_section" "$*" >> "$gate_state/unaffected"
  fi
  return 1
}
# The static stage lists every failure in one run: its sections are
# cheap and independent, and a batch used to need one round of about two
# minutes per failure. Each body runs in a subshell that stops at its own
# first failure (set -e inside; `set +e` around it, because set -e is ignored
# in a subshell that is part of a condition or an && / || list); the failure
# is printed with its fix and recorded, and the stage goes on. The stage
# fails at its end, naming every failed section. The console's dependencies
# and build stay outside: what follows them reads their output, so their
# failure still ends the gate at once. Every later stage stops at its first
# failure (the PostgreSQL and browser stages cost minutes, and later stages
# build on earlier ones).
gate_static_failed=
gate_try() {
  set +e
}
gate_tried() {
  gate_try_status=$1
  set -e
  [ "$gate_try_status" = 0 ] && return 0
  gate_clock
  echo "gate: FAILED in stage $stage_name, section $section_name, after $((gate_now - section_start))s (exit $gate_try_status); the static stage runs its other sections and fails at its end" >&2
  python3 scripts/gate_fix.py --hint "$section_name" >&2 || true
  if [ -n "$gate_state" ]; then
    printf '%s\t%s\n' "$section_name" "$((gate_now - section_start))" >> "$gate_state/failed"
  fi
  gate_report="$gate_report
  $((gate_now - section_start))s	$stage_name: $section_name FAILED"
  gate_static_failed="$gate_static_failed
  $section_name"
  # Not passed: close_section has nothing left to record.
  section_name=
}
gate_static_verdict() {
  [ -n "$gate_static_failed" ] || return 0
  gate_static_count=$(printf '%s\n' "$gate_static_failed" | grep -c .)
  echo "gate: FAILED in stage static: $gate_static_count section(s) failed; every other selected section of the stage ran:$gate_static_failed" >&2
}
# The PostgreSQL section in the background (stage postgres, below): wait for
# it, then close it as the main shell closes a section: its time from its
# own start to its own end, passed or failed (with the fix hint), the
# "passed, cleanup owed" case as before. Returns its status.
gate_bg_pid=
gate_join_postgres() {
  [ -n "$gate_bg_pid" ] || return 0
  echo "gate: waiting for $gate_bg_section (in the background since the postgres stage)"
  wait "$gate_bg_pid" || true
  gate_bg_pid=
  gate_bg_status=1
  gate_bg_end=0
  if [ -f "$gate_bg_dir/postgres.status" ]; then
    read -r gate_bg_status gate_bg_end < "$gate_bg_dir/postgres.status" || true
  fi
  case "$gate_bg_status" in '' | *[!0-9]*) gate_bg_status=1 ;; esac
  case "$gate_bg_end" in '' | *[!0-9]*) gate_bg_end=$gate_bg_start ;; esac
  gate_bg_seconds=$((gate_bg_end - gate_bg_start))
  [ "$gate_bg_seconds" -ge 0 ] || gate_bg_seconds=0
  if [ "$gate_bg_status" = 0 ] || { [ "$gate_bg_status" = 75 ] && [ -f "$GATEWAY_TEST_CLEANUP_OWED_FILE" ]; }; then
    echo "gate: $gate_bg_section passed in ${gate_bg_seconds}s"
    if [ -n "$gate_state" ]; then
      printf '%s\t%s\n' "$gate_bg_section" "$gate_bg_seconds" >> "$gate_state/passed"
    fi
    gate_report="$gate_report
  ${gate_bg_seconds}s	postgres: $gate_bg_section"
    [ "$gate_bg_status" = 0 ] && return 0
    rm -f "$GATEWAY_TEST_CLEANUP_OWED_FILE"
    # The tests passed; the teardown of their services failed after its
    # retries. The pass is recorded as a pass, so a rerun reuses it, and the
    # gate fails for the cleanup alone, which the next run finishes first.
    echo 'gate: FAILED on the cleanup of the test services only. The PostgreSQL tests passed and are recorded; run the gate again: it finishes the cleanup and reuses the pass' >&2
    return 1
  fi
  echo "gate: FAILED in stage postgres, section $gate_bg_section, after ${gate_bg_seconds}s" >&2
  python3 scripts/gate_fix.py --hint "$gate_bg_section" >&2 || true
  if [ -n "$gate_state" ]; then
    printf '%s\t%s\n' "$gate_bg_section" "$gate_bg_seconds" >> "$gate_state/failed"
  fi
  return "$gate_bg_status"
}
stage() {
  close_section
  gate_clock
  if [ "$stage_name" = static ] && [ -n "$gate_static_failed" ]; then
    gate_static_verdict
    gate_static_failed=
    stage_name=
    exit 1
  fi
  if [ "$stage_name" = postgres ] && [ -n "$gate_bg_pid" ]; then
    echo "gate stage postgres: its PostgreSQL section goes on in the background"
  elif [ -n "$stage_name" ]; then
    echo "gate stage $stage_name passed in $((gate_now - stage_start))s"
    gate_report="$gate_report
  $((gate_now - stage_start))s	stage $stage_name"
  fi
  stage_name=$1
  stage_start=$gate_now
  [ -n "$stage_name" ] && echo "gate stage $stage_name"
  return 0
}
gate_exit() {
  gate_status=$1
  if [ "$gate_status" != 0 ] && [ -n "$section_name" ]; then
    gate_clock
    echo "gate: FAILED in stage $stage_name, section $section_name, after $((gate_now - section_start))s" >&2
    # A fix the machine can apply is offered with the failure.
    python3 scripts/gate_fix.py --hint "$section_name" >&2 || true
    if [ -n "$gate_state" ]; then
      printf '%s\t%s\n' "$section_name" "$((gate_now - section_start))" >> "$gate_state/failed"
    fi
    section_name=
  fi
  # A static section had failed before the one that stopped the gate.
  gate_static_verdict
  # A failure while the PostgreSQL section runs in the background: its
  # result is still wanted (one round instead of two), so the gate waits.
  if [ -n "$gate_bg_pid" ]; then
    gate_join_postgres || { [ "$gate_status" != 0 ] || gate_status=1; }
  fi
  echo "gate areas: $selected_areas"
  # The status view:
  # every stage and section, passed, failed, reused from a run, not affected
  # or not run, with its time; the release's record is the same rows.
  if [ -n "$gate_state" ] && [ -f "$gate_state/run.json" ]; then
    python3 scripts/gate_records.py commit --state "$gate_state" --status "$gate_status" || true
  else
    if [ -n "$gate_report" ]; then
      echo "gate summary:$gate_report"
    fi
    if [ -n "$gate_skipped" ]; then
      echo "gate: not affected by the change or reused, skipped:$gate_skipped"
    fi
  fi
  if [ -n "$gate_state" ]; then
    rm -rf "$gate_state"
  fi
}
trap 'gate_exit $?' EXIT
if [ "$mode" = release ] && [ -z "${GATEWAY_TEST_DATABASE_URL:-}" ]; then
  echo 'release gate requires GATEWAY_TEST_DATABASE_URL for PostgreSQL integration tests' >&2
  exit 2
fi
# The locked OpenAPI environment has a conventional home beside the other
# pinned tools, so a workstation provisioned once (scripts/openapi-validation-requirements.lock)
# runs the semantic validation in every mode without exporting a variable.
# While it ran only where OPENAPI_PYTHON was exported, the contract stayed
# invalid for eleven days with the fast gate green.
if [ -z "${OPENAPI_PYTHON:-}" ] && [ -n "${HOME:-}" ] && [ -x "$HOME/.cache/m7gtw-tooling/openapi/bin/python" ]; then
  OPENAPI_PYTHON="$HOME/.cache/m7gtw-tooling/openapi/bin/python"
fi
if [ "$mode" = release ] && in_group checks && [ -z "${OPENAPI_PYTHON:-}" ]; then
  echo 'release gate requires OPENAPI_PYTHON with locked semantic-validation tools from scripts/openapi-validation-requirements.lock' >&2
  exit 2
fi
if [ "$mode" = release ] && { [ -z "${GATEWAY_TEST_REDIS_URL:-}" ] || [ -z "${GATEWAY_TEST_MEMCACHED_ADDRESS:-}" ]; }; then
  echo 'release gate requires disposable Redis and Memcached integration endpoints' >&2
  exit 2
fi
# The security analyses run with GOTOOLCHAIN=local, so they see the standard
# library of the Go on PATH: an older one than go.mod's toolchain would report
# its fixed vulnerabilities instead of saying which Go is missing.
GOTOOLCHAIN=local python3 -I -c 'import re, subprocess, sys
want = re.search(r"^toolchain go([0-9.]+)$", open("go.mod").read(), re.M)
have = subprocess.run(["go", "env", "GOVERSION"], capture_output=True, text=True, check=True).stdout.strip().removeprefix("go")
key = lambda v: [int(x) for x in re.findall(r"[0-9]+", v)]
if want and key(have) < key(want[1]):
    sys.exit("Go " + have + " is older than the go.mod toolchain " + want[1] + "; put Go " + want[1] + " or newer first on PATH")'
# The selection: what the diff against the base (GATEWAY_GATE_BASE, else
# origin/main) can affect. The plan file names the Go packages of the Go round
# and of the PostgreSQL step; it is written under the checkout's gate lock.
if [ "$selecting" = 1 ]; then
  gate_plan="$PWD/.quality-gate-plan.json"
  selected_areas=$(python3 scripts/gate_select.py --plan "$gate_plan" --areas)
  [ -n "$selected_areas" ] || selected_areas=all
fi
# A CI shard runs part of a section: it neither records nor reuses.
if [ -z "$shard" ]; then
  gate_state=$(mktemp -d "${TMPDIR:-/tmp}/m7gtw-gate.XXXXXX")
  python3 scripts/gate_records.py prepare --state "$gate_state" --mode "$gate_requested" ${gate_plan:+--plan "$gate_plan"}
fi

# A cleanup an earlier run owed: its tests passed and are recorded, only the
# removal of the services it had started could not finish (Docker did not
# answer in time on a loaded machine). It is finished here, before anything
# else, so a rerun redoes the cleanup and nothing more. Nothing owed: instant,
# and no Docker is asked for.
if ! python3 scripts/with-test-services.py --retry-pending-cleanups; then
  echo 'gate: a cleanup owed by an earlier run still fails; run the recovery command printed above, then the gate again' >&2
  exit 1
fi

stage static
# Whole-tree invariants run on every change: they read every tracked file and
# take seconds. The selection map itself is one of them: every tracked path,
# area and Go package maps to a section, so selection never drops a path.
if in_group checks && section 'selection map' always; then
gate_try; (set -e
python3 scripts/gate_select.py --check
); gate_tried $?
fi
if in_group checks && section 'whole-tree invariants' always; then
gate_try; (set -e
# What may leave this repository: personal data, other products' names
# and the public tree's rules. Each check fails closed under CI without its
# private list (secrets PRIVATE_DATA_VALUES and NEUTRAL_NAMES_LIST).
# The private lists are secrets: in the public repository a job of its own
# holds them (ci.yml, private-lists) and runs these checks there.
python3 scripts/check-public-tree.py
# The product is called m7gtw: no versioned text carries the old name,
# apart from the history its allow list names; the test plants one and fails.
python3 scripts/check-product-name.py
# Infrastructure parameters are named by function, not engine: static,
# well under a second, and its test proves a reintroduced engine name fails.
python3 scripts/check-engine-names.py
# No build output (executable or oversized file) is versioned.
python3 scripts/check-tracked-artifacts.py
python3 scripts/check-pinned-deps.py
python3 scripts/check-security-inputs.py
); gate_tried $?
fi
# The GitHub Actions security lint: the pinned zizmor over every workflow
# (.github/ and the public repository's own in scripts/public-export/),
# offline, with only the reviewed .zizmor-exceptions.yaml accepted. A change
# to a workflow or to the exceptions can break it; about a quarter of a
# second. The tool is the pinned one or the step fails naming
# scripts/install-security-tools.sh; it never skips.
if in_group security && section 'workflow lint' workflows security tooling; then
gate_try; (set -e
python3 scripts/test_check_workflows.py
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only zizmor
python3 scripts/check-workflows.py
); gate_tried $?
fi
# Known malicious packages, which no vulnerability scan reports: every Go
# module and npm package the repository locks, matched offline by the pinned
# osv-scanner against the pinned malicious-packages snapshot
# (scripts/check-malicious-packages.py). A change to a lockfile, a manifest
# or the pin can break it; about two seconds, and two more for its tests,
# which plant a malicious package of each kind. The release also requires a
# recent snapshot. The tool and the snapshot are the pinned ones or the step
# fails naming scripts/install-security-tools.sh; it never skips.
if in_group security && section 'malicious packages' security tooling console docs-site site clients go deploy; then
gate_try; (set -e
python3 scripts/test_check_malicious_packages.py
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only osvscanner
if [ "$mode" = release ]; then
  python3 scripts/check-malicious-packages.py --release
else
  python3 scripts/check-malicious-packages.py
fi
); gate_tried $?
fi
# Capabilities of Go dependencies (scripts/check-go-capabilities.py): what
# each dependency module's own code can do (network, files, running programs,
# system calls, unsafe pointers), from the pinned capslock, against the
# record in scripts/go-capabilities.lock.json. Only a change of go.mod or
# go.sum triggers the analysis: with their digest equal to the record's the
# check reads two files (a few milliseconds); with another digest it analyses
# offline (about 10 s) and fails on a capability a module gained without an
# accepted reason, or on a record left stale. Full and release analyse
# always and require the record to equal the result (about 6 s).
if in_group security && section 'dependency capabilities' go security tooling; then
gate_try; (set -e
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only capslock
if [ "$mode" = full ] || [ "$mode" = release ]; then
  # go list loads package web, whose embed needs web/dist; a clean checkout
  # (the public CI's release jobs) has none until the console build section,
  # which runs later in the gate.
  [ -f web/dist/index.html ] || npm --prefix web run build
  python3 scripts/check-go-capabilities.py --verify
else
  python3 scripts/check-go-capabilities.py
fi
); gate_tried $?
fi
# Its tests plant a dependency that starts running a program and opening a
# socket, with the real capslock (9 s): only the check itself can break them.
if in_group security && section 'dependency capability tooling' security tooling; then
gate_try; (set -e
python3 scripts/test_check_go_capabilities.py
); gate_tried $?
fi
# The dynamic scan's contracts that need no scanner (scripts/dast-scan.py):
# its verdict over planted reports, its exceptions format, the three changes
# it makes to the shipped configuration and the pinned images. Offline, a
# tenth of a second; the scan itself runs in the last stage of full and
# release.
if in_group security && section 'dynamic scan contracts' security tooling api go deploy; then
gate_try; (set -e
python3 scripts/test_dast_scan.py
); gate_tried $?
fi
if in_group checks && section 'Go static checks' go console tooling; then
gate_try; (set -e
# The host build never compiles Windows-only files: type-check them and their
# tests, so the Windows mounted-file reader cannot rot unseen.
GOOS=windows GOARCH=amd64 go vet ./internal/securefile/ ./internal/config/
# The listener's integer bounds compile on 32-bit targets too: an
# untyped constant above MaxInt32 compared with an int does not.
GOOS=windows GOARCH=386 go vet ./internal/netlisten/
GOOS=linux GOARCH=386 go vet ./internal/netlisten/
go run ./cmd/parameters -check
# Reviewed error ownership: no new silent server failure or nil-cause helper.
go run ./cmd/loggingcheck
# Test hygiene, static and about a second: a time.Sleep budget per test file
# that only shrinks (scripts/test-sleep-budget.json), no skip on an unset
# service of the owned fixture outside internal/testservices, no Test
# function without an assertion. Its tests plant each violation.
go run ./cmd/testhygiene
unformatted=$(gofmt -l cmd internal api web scripts)
if [ -n "$unformatted" ]; then
  echo "Go files need gofmt: $unformatted" >&2
  echo "fix: gofmt -w cmd internal api web scripts" >&2
  exit 1
fi
); gate_tried $?
fi
if in_group checks && section 'OpenAPI contract' api go tooling; then
gate_try; (set -e
if [ -n "${OPENAPI_PYTHON:-}" ]; then
  "$OPENAPI_PYTHON" scripts/verify-openapi.py api/openapi.yaml
else
  echo 'SKIP complete OpenAPI semantic validation: no locked environment at ~/.cache/m7gtw-tooling/openapi and OPENAPI_PYTHON is unset (scripts/openapi-validation-requirements.lock); required for release.' >&2
fi
); gate_tried $?
fi
if in_group checks && section 'deployment manifests' deploy go tooling; then
gate_try; (set -e
python3 scripts/render-quota-development.py --check
python3 -m json.tool deploy/observability/gateway.json >/dev/null
kubectl kustomize . >/dev/null
kubectl kustomize deploy/observability >/dev/null
kubectl kustomize deploy/datastore >/dev/null
scripts/verify-kustomize-database.sh
scripts/verify-helm-chart.sh
); gate_tried $?
fi
if in_group security && section 'Compose rules' deploy security go tooling; then
gate_try; (set -e
# Compose misconfiguration: Trivy has no Compose checks, so the
# project's own rules (internal/composecheck, tested in the Go rounds) over
# every Compose file and the one the offline bundle writes, minus
# .compose-exceptions.yaml. Static, offline and under a second once built;
# the release replay runs it again for the publication's verdict. Its test
# proves the gate checks the offline document the preparer really writes.
python3 scripts/check-compose.py
); gate_tried $?
fi
if [ ! -d web/node_modules ] && section 'console dependencies' always; then
  npm --prefix web ci --ignore-scripts --no-audit --no-fund
fi
if in_group checks && section 'console format' console; then
gate_try; (set -e
npm --prefix web run format:check
); gate_tried $?
fi
# Build before the unit tests: the preview-wrapper tests run the real wrapper,
# which refuses a missing or stale web/dist, so a fresh checkout failed.
# Every group compiles the gateway or serves the console, so each builds it.
if section 'console build' console go go-unit go-postgres deploy tooling design docs docs-site api site; then
gate_console_build
fi
# Fixed timeouts: no literal-duration timeout or deadline in
# internal/gateway, internal/store or ee/ outside a named helper or a
# reviewed timeout-policy annotation, against a baseline of the debt
# (scripts/timeout-baseline.txt) that only shrinks: a new fixed bound fails,
# and so does an entry no longer found. A Go change under those trees or a
# change to the baseline can break it. After the console build: the check
# type-checks the gateway, which imports the package that embeds web/dist,
# so on a fresh checkout it cannot run before the build. About a second warm.
if in_group checks && section 'timeout policy' go tooling; then
gate_try; (set -e
go run ./cmd/timeoutcheck
); gate_tried $?
fi
# No dead code: deadcode and staticcheck U1000, the
# release scan's own check, in every mode, so unused code fails the change
# that leaves it instead of piling up until a release. After the console
# build: packages that embed web/dist do not compile without it. About seven
# seconds with warm caches, thirty with empty ones. The tools are the pinned ones or the step
# fails naming scripts/install-security-tools.sh; it never skips.
if in_group security && section 'dead code' go tooling; then
gate_try; (set -e
python3 scripts/test_dead_code.py
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only deadcode --only staticcheck
scripts/dead-code.sh
); gate_tried $?
fi
# No deprecated API: staticcheck SA1019 over every Go module, tests
# included, each file analysed by a build that compiles it (windows, the
# other unix and wasip1 for the files the host leaves out), exceptions only
# in scripts/deprecated-api-allow.txt with their reason. A Go change or a
# change to the scripts can break it. After the dead code section, whose
# staticcheck run warms the cache it shares: about four seconds warm, forty
# more with an empty staticcheck cache. The race build (one constant file of
# internal/gateway, half a minute cold) runs in full and release only; the
# fast gate names the file it leaves. The tool is the pinned one; it never
# skips.
if in_group security && section 'deprecated API' go tooling; then
gate_try; (set -e
python3 scripts/test_deprecated_api.py
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only staticcheck
if [ "$mode" = fast ]; then
python3 scripts/deprecated-api.py --fast
else
python3 scripts/deprecated-api.py
fi
); gate_tried $?
fi

stage unit
if in_group checks && section 'gate runner and fixtures' tooling; then
python3 -m unittest discover -s scripts -p test_test_services.py
python3 -m unittest discover -s scripts -p test_go_test_shards.py
# The Go rounds run every go test with outbound network denied, loopback
# and the owned fixture's services excepted (cmd/denynet, proven on this host
# before each round); a planted test that dials a public address fails here.
python3 -m unittest discover -s scripts -p test_deny_network.py
python3 -m unittest discover -s scripts -p test_gateway_postgres_tests.py
# The public CI's file times for Go's test cache (scripts/normalize-mtimes.py)
# on a scratch repository, and a real go test hitting its cache after a
# fresh clone; about two seconds.
python3 scripts/test_normalize_mtimes.py
fi
# The gate's own decisions: what a diff selects, which passes are reused,
# what the public profile and each stage run, and the fixers. A change to
# the selection script runs these and the always-run map check, not the
# whole gate.
if in_group checks && section 'gate selection, records and fixers' tooling selection; then
python3 -m unittest discover -s scripts -p test_gate_select.py
python3 scripts/test_gate_records.py
python3 scripts/test_public_gate.py
# The fixers of scripts/quality-gate.sh fix: every check with a write mode
# has one, and the runner fixes a planted file. Half a second.
python3 scripts/test_gate_fix.py
fi
if in_group checks && section 'release and certification tooling' tooling deploy clients console; then
python3 -m unittest discover -s scripts -p test_console_preview.py
python3 -m unittest discover -s scripts -p test_release_build_flags.py
python3 -m unittest discover -s scripts -p test_release_trust_keys.py
python3 scripts/test_quota_live.py
python3 scripts/test_certify_npx.py
python3 scripts/test_certify_runtime.py
python3 scripts/test_sdk_compat_harness.py
python3 scripts/test_certify_prompt_sdk.py
# The CI helpers: coverage merge, Semgrep exceptions and verdict, the
# release tag/version check, the per-platform image split, the privacy
# probe, its visibility switch, the release signature's wiring, the
# release page (notes, change log entry, digests) and the release files
# (archives, checksums, SBOM, signatures, and the release workflow's digest
# handoff between jobs).
# The workflows themselves
# run only on GitHub.
python3 scripts/test_go_coverage.py
python3 scripts/test_semgrep_scan.py
python3 scripts/test_release_image.py
python3 scripts/test_backport.py
python3 scripts/test_new_ee_module.py
python3 scripts/test_sign_release_image.py
python3 scripts/test_publish_release_image.py
python3 scripts/test_publish_release_chart.py
python3 scripts/test_github_release.py
python3 scripts/test_release_assets.py
# The tag's release evidence: every release job of the push run on the
# tagged commit passed (planted matrices and API answers; half a second).
python3 scripts/test_release_evidence.py
python3 scripts/test_edition_build.py
python3 scripts/test_inspect_image.py
fi
if in_group checks && section 'repository check tooling' tooling; then
python3 scripts/test_check_private_data.py
python3 scripts/test_check_public_tree.py
python3 scripts/test_check_product_name.py
python3 scripts/test_check_engine_names.py
python3 scripts/test_bootstrap_local_secrets.py
python3 scripts/test_check_tracked_artifacts.py
python3 scripts/test_check_pinned_deps.py
fi
if in_group checks && section 'deployment tooling' deploy docs-site tooling; then
python3 scripts/test_render_quota_development.py
python3 scripts/test_offline_bundle.py
python3 scripts/test_offline_bundle_regression.py
python3 scripts/test_offline_bundle_v2.py
python3 scripts/test_offline_bundle_cli.py
fi
if in_group checks && section 'OpenAPI validator tests' api tooling; then
if [ -n "${OPENAPI_PYTHON:-}" ]; then
  "$OPENAPI_PYTHON" scripts/test_verify_openapi.py
fi
fi
if in_group security && section 'security tooling' security tooling deploy; then
# Real pinned-scanner regressions are mandatory in full/release. Fast can
# exercise pure contracts without an installed release tool (explicit SKIP).
if [ "$mode" = fast ]; then
  python3 scripts/test_security_secrets.py
else
  SECURITY_SECRET_TEST_REQUIRE_TOOL=1 python3 scripts/test_security_secrets.py
fi
# Advisory capture fixtures stay offline; real npm uses only a private loopback
# registry. Trivy corrupt-DB controls use the pinned local reader, no refresh.
if [ "$mode" = fast ]; then
  python3 -m unittest discover -s scripts -p 'test_security_capture*.py'
else
  SECURITY_CAPTURE_REQUIRE_REAL_TOOL=1 python3 -m unittest discover -s scripts -p 'test_security_capture*.py'
fi
# Offline replay contracts use fake scanners; full/release
# also require the host to prove the network denial of a descendant.
if [ "$mode" = fast ]; then
  python3 -m unittest discover -s scripts -p 'test_security_replay.py'
else
  SECURITY_REPLAY_REQUIRE_DENIAL=1 python3 -m unittest discover -s scripts -p 'test_security_replay.py'
fi
python3 scripts/test_check_compose.py
# Every security gate input (scanners, module checksums, archive digests,
# rule sets, advisory sources) is pinned; full/release also prove the
# installed scanners are the pinned ones.
if [ "$mode" = fast ]; then
  python3 scripts/test_check_security_inputs.py
else
  SECURITY_INPUTS_REQUIRE_TOOLS=1 python3 scripts/test_check_security_inputs.py
fi
fi
if in_group checks && section 'clients' clients tooling; then
python3 -m unittest discover -s clients/python/tests
# The TypeScript and Go prompt clients: loopback tests, no network.
node --test clients/typescript/test/*.test.mjs
(cd clients/go && GOPROXY=off go vet ./...)
python3 scripts/deny_network.py -- sh -c 'cd clients/go && GOPROXY=off GOTOOLCHAIN=local exec "$DENYNET" go test -count=1 ./...'
fi
if in_group checks && section 'console unit tests' console go api design docs docs-site site deploy tooling; then
npm --prefix web test
fi
if [ "$mode" = fast ] && section 'deployment modes' deploy tooling; then
  scripts/verify-deployment-modes.sh
fi
# Fuzzing: every Go fuzz target for a fixed 20 s in full and release (the
# last stage). The step's own tests (inventory, a planted crash found by the
# real fuzzer and replayed) run in every mode.
if in_group checks && section 'fuzz target inventory' go tooling; then
python3 scripts/test_fuzz_targets.py
fi

# The Go round, a stage of its own: the public CI splits it over parallel
# jobs (GATEWAY_GATE_STAGES=go with GATEWAY_GATE_SHARD=K/N; shard 1 runs
# every package but the gateway, the others the gateway's groups).
stage go
# Each go test invocation of the complete rounds gets an explicit bound
# instead of Go's 10-minute default: on a 2-CPU Linux container the
# store package's PostgreSQL tests take 9.4 minutes (13 with -race), and
# the first 2-vCPU GitHub runner cut them at 10. Sixty minutes leaves more
# than twice the runner estimate and fits the go and go-race jobs and the
# gate's 240-minute budget; the fast round keeps Go's default.
go_timeout=60m
# The shard selector is one argument (empty without a shard), so the Go
# rounds below run unchanged when it is unset.
set -- ${shard:+--shard "$shard"}
# The selected round (changed) takes its packages from the plan; Go's test
# cache still skips any whose inputs are unchanged.
if in_group go && public_ci && section 'Go round' go-unit; then
  if [ "$mode" = release ]; then
    python3 scripts/go-test-shards.py --deny-network --count=1 --timeout="$go_timeout" "$@"
  elif [ "$mode" = full ]; then
    python3 scripts/go-test-shards.py --deny-network --timeout="$go_timeout"
  else
    python3 scripts/go-test-shards.py --deny-network ${gate_plan:+--plan "$gate_plan"} "$@"
  fi
fi

stage postgres
# The fast Go round above has no database, so every PostgreSQL test of the
# gateway package skips in it; they rotted between two full runs.
# The fast gate runs the package once more against its own owned
# PostgreSQL, in parallel parts. Full and release already run every group
# above against their fixtures. The nested runner's grace (4 s) and cleanup
# (10 s) fit the 30 s shutdown budget this gate's runner hands its child.
# The section runs in the background, beside the browser-export
# stage: they share no state (the PostgreSQL tests use the services on the
# runner's loopback, the browser specs a built site and a loopback port of
# their own) and were the two longest steps of a broad batch, one after the
# other (481 s and 442 s on a batch of 96 files). Its lines carry the prefix
# "postgres | "; the gate waits for it after the browser-export stage, or
# as soon as anything fails, and records its own time and result. Where the
# browser-export stage has nothing to run, the wait comes at once.
if [ "$mode" = fast ] && section 'PostgreSQL and analytics store' go-postgres; then
  gate_bg_dir=${gate_state:-$(mktemp -d "${TMPDIR:-/tmp}/m7gtw-gate-postgres.XXXXXX")}
  GATEWAY_TEST_CLEANUP_OWED_FILE="$gate_bg_dir/cleanup-owed.$$"
  export GATEWAY_TEST_CLEANUP_OWED_FILE
  rm -f "$GATEWAY_TEST_CLEANUP_OWED_FILE" "$gate_bg_dir/postgres.status"
  gate_try
  { (set -e
  python3 scripts/with-test-services.py --shutdown-grace-seconds 4 --cleanup-timeout-seconds 10 -- python3 scripts/gateway-postgres-tests.py --deny-network ${gate_plan:+--plan "$gate_plan"} ${shard:+--shard "$shard"}
  ); gate_bg_exit=$?; gate_clock; echo "$gate_bg_exit $gate_now" > "$gate_bg_dir/postgres.status"; } 2>&1 \
    | while IFS= read -r gate_line || [ -n "$gate_line" ]; do printf 'postgres | %s\n' "$gate_line"; done &
  gate_bg_pid=$!
  set -e
  gate_bg_section=$section_name
  gate_bg_start=$section_start
  # The main shell no longer owns the section: gate_join_postgres closes it.
  section_name=
  echo "gate: postgres: $gate_bg_section runs in the background beside the browser-export stage; its lines start with 'postgres | '"
fi
if [ "$mode" = full ] || [ "$mode" = release ]; then
  if in_group package && public_ci && section 'module checksums' go; then go mod verify; fi
  if in_group go-race && public_ci && section 'Go race round' go-unit; then
    if [ "$mode" = release ]; then
      python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout="$go_timeout" "$@"
    else
      python3 scripts/go-test-shards.py --deny-network --race --timeout="$go_timeout"
    fi
  fi
  if in_group package && public_ci && section 'go vet' go; then go vet ./...; fi
fi
# Hot-path guards of the chat request path: allocation ceilings, linear
# growth with the body and zero allocations for a feature that is off,
# plus the overhead over a zero-delay upstream (reported, not gated).
# Allocation counts are process-wide, so the guards run alone in a fresh
# test binary without the race detector; the Go rounds above skip them.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && public_ci && section 'hot-path guards' go; then
  GATEWAY_HOT_PATH_GUARDS=1 go test -count=1 -v -run '^TestHotPath' ./internal/gateway/
fi
# Load profile: an open-model run (gwbench's engine: steady, ramp, spike and
# recovery, latency from the scheduled send time) through the real handler,
# a listener and PostgreSQL against the simulated provider. It fails on a
# lost request, a queue the spike leaves behind, a missing usage record or a
# goroutine leak; its latency bounds are whole seconds, so machine load does
# not decide it. Trigger: Go source (area go). Cost: about 2.5 minutes, 100 s
# of them the schedule. Mode: full and release only, alone in its own test
# binary because it is timed; the Go rounds skip it.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && public_ci && section 'load profile' go; then
  GATEWAY_LOAD_PROFILE=1 go test -count=1 -v -run '^TestLoadProfile' ./internal/gateway/
fi

stage browser-export
# The public tree as the export builds it from HEAD, with every public check.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group browser && public_ci && section 'browser suite' console; then
  # Downloads are an explicit setup step, never an implicit gate operation.
  PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-$PWD/web/.playwright-browsers}"
  export PLAYWRIGHT_BROWSERS_PATH
  node web/scripts/check-browser.mjs
  if [ -n "$shard" ]; then
    npm --prefix web run test:browser -- --shard="$shard"
  else
    npm --prefix web run test:browser
  fi
fi
# The package group takes the release-only packaging and Go
# checks out of checks, which took 15 minutes alone on a 2-vCPU runner.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && public_ci && section 'packages' deploy; then
  scripts/verify-deployment-modes.sh package
  sh scripts/verify-prompt-sdk.sh
fi
# A failing fuzz input is written under the package's testdata/fuzz,
# printed, and fails the step; fixed, it is committed and every Go round
# replays it.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && public_ci && section 'fuzzing' go; then
  python3 scripts/fuzz-targets.py --fuzztime 20s
fi

# Vulnerabilities, static analysis, secrets and the SBOM. A
# release is a new publication: it captures current advisory data into an
# immutable bundle, then the offline replay of that bundle is the verdict.
# Set SECURITY_PUBLICATION to name it.
# The dynamic scan (scripts/dast-scan.py): the pinned OWASP ZAP image attacks
# every operation of the contract on the binary built from this tree, with
# the shipped configuration, a database of its own on the owned PostgreSQL
# and a stand-in provider; an alert of risk low or higher fails unless
# scripts/dast-exceptions.yaml accepts it. The self-test first proves the
# scanner reports a planted SQL injection. The gateway's code, the contract,
# the shipped configuration or the exceptions can break it. Six to ten
# minutes when measured (the self-test 16 s), so full and release
# only, in a group of its own: next to the security group's scanners it was
# the longest job of the release. Needs Docker and the owned
# PostgreSQL; neither is ever skipped.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group dynamic-scan && public_ci && section 'dynamic scan' go api security tooling deploy; then
  python3 scripts/dast-scan.py --self-test
  python3 scripts/dast-scan.py --profile shipped --report test-results/dast/shipped
  python3 scripts/dast-scan.py --profile all-flags --report test-results/dast/all-flags
fi
if [ "$mode" = release ] && in_group security && section 'security scan' security; then
  scripts/security-scan.sh --publication "${SECURITY_PUBLICATION:-release-$(git rev-parse --short=12 HEAD)-$(date -u +%Y%m%d%H%M%S)}"
fi
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && public_ci && section 'official SDK compatibility' clients; then
  if [ -n "${SDK_PYTHON:-}" ]; then
    "$SDK_PYTHON" scripts/verify-sdk-compat.py
  else
    echo 'SKIP official SDK compatibility: set SDK_PYTHON to an isolated Python with the hashed test lock installed.'
  fi
fi
# The PostgreSQL section, if it ran in the background, ends before the gate
# does; the last foreground section is closed first, so the wait is not
# counted in its time.
close_section
gate_join_postgres || exit $?
stage ''
