#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mode="${1:-fast}"
if [ "${GATEWAY_GATE_RUNNER:-}" != "$mode" ]; then
  echo "Use scripts/quality-gate.sh; checks require the owned runner." >&2
  exit 2
fi
if [ "$mode" != fast ] && [ "$mode" != full ] && [ "$mode" != release ]; then
  echo 'usage: scripts/quality-gate.sh [fast|full|release]' >&2
  exit 2
fi
# Nothing of m7gtw runs on the development machine itself (AGENTS.md rule
# 16): the checks run only on a GitHub-hosted runner or in the isolated
# runner (scripts/sandbox.py), whose container sets CI_SANDBOX and mounts
# its harness at /harness. scripts/quality-gate.sh starts the runner from
# this machine; reaching this script any other way is refused, never run.
# macOS is refused whatever its variables say; uname and the harness are
# named by absolute path, so no variable or PATH entry stands in for them
# (the stub tests rewrite their copy of this file).
if [ "$(/usr/bin/uname -s)" = Darwin ] || { [ "${GITHUB_ACTIONS:-}" != true ] \
    && ! { [ "${CI_SANDBOX:-}" = 1 ] && [ -f "/harness/runner.sh" ]; }; }; then
  echo "gate: refused on this machine's host: the gate runs in CI only. Commit the change on a branch and run python3 scripts/integration-pipeline.py --title TITLE; the pull request's CI is the gate." >&2
  exit 2
fi
gate_requested=$mode
# GATEWAY_GATE_GROUP splits the release gate into parallel parts for CI
# (.github/workflows/ci.yml, the release jobs). Each step below belongs to a
# group, and the groups' union is exactly the whole gate; unset or "all" runs
# everything in the original order. scripts/test_gate_groups.py checks that
# the workflow runs every group.
group="${GATEWAY_GATE_GROUP:-all}"
case "$group" in
  all | checks | package | fuzz | security | dynamic-scan | browser | go | go-race) ;;
  *) echo 'GATEWAY_GATE_GROUP must be all, checks, package, fuzz, security, dynamic-scan, browser, go or go-race' >&2; exit 2 ;;
esac
if [ "$group" != all ] && [ "$mode" != release ]; then
  echo 'GATEWAY_GATE_GROUP splits only the release gate' >&2
  exit 2
fi
# GATEWAY_GATE_SHARD=K/N splits one group further into N parallel CI jobs:
# the browser suite through Playwright's --shard, the Go rounds
# through go-test-shards.py --shard, whose own tests prove its shards cover
# the plan exactly once, the fuzzing through fuzz-targets.py --shard (each
# target in one shard), the dynamic scan by pass (1/3 the self-test and
# both profiles' inference passes, 2/3 the shipped profile's admin pass, 3/3
# the all-flags one) and the package group by section (package_shard_wanted,
# below). Only those six groups of the
# release gate take it,
# and the static, go and postgres stages of the fast gate, one stage per job
# (GATEWAY_GATE_STAGES, below): the public CI splits the Go round with
# go-test-shards.py --shard, the PostgreSQL step with
# gateway-postgres-tests.py --shard, whose tests prove the same, and the
# static stage in two by section (static_shard_wanted, below).
shard="${GATEWAY_GATE_SHARD:-}"
if [ -n "$shard" ]; then
  if [ "$mode" = release ]; then
    case "$group" in
      browser | go | go-race | fuzz) ;;
      package)
        case "$shard" in
          1/2 | 2/2) ;;
          *) echo 'GATEWAY_GATE_SHARD splits the package group in two: 1/2 or 2/2' >&2; exit 2 ;;
        esac
        ;;
      dynamic-scan)
        case "$shard" in
          1/3 | 2/3 | 3/3) ;;
          *) echo 'GATEWAY_GATE_SHARD splits the dynamic-scan group in three: 1/3 to 3/3' >&2; exit 2 ;;
        esac
        ;;
      *) echo 'GATEWAY_GATE_SHARD splits only the browser, go, go-race, fuzz, package and dynamic-scan groups of the release gate' >&2; exit 2 ;;
    esac
  elif [ "$mode" != fast ]; then
    echo 'GATEWAY_GATE_SHARD splits only the release gate and the fast gate' >&2
    exit 2
  else
    case "${GATEWAY_GATE_STAGES:-}" in
      go | postgres) ;;
      static)
        case "$shard" in
          1/2 | 2/2) ;;
          *) echo 'GATEWAY_GATE_SHARD splits the static stage in two: 1/2 or 2/2' >&2; exit 2 ;;
        esac
        ;;
      *) echo 'GATEWAY_GATE_SHARD splits the fast gate only with GATEWAY_GATE_STAGES=static, go or postgres' >&2; exit 2 ;;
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
# public CI runs on every pull request and on a manual run, one job per group
# or shard), never of full.
# In the development repository the default profile also runs the steps whose
# inputs never leave it (the documentation, the docs site, the landing, the
# benchmark pages, the qualification campaigns and their tooling), each marked
# private_tree below.
profile="${GATEWAY_GATE_PROFILE:-private}"
case "$profile" in
  private | public) ;;
  *) echo 'GATEWAY_GATE_PROFILE must be private or public' >&2; exit 2 ;;
esac
if [ "$profile" = public ] && [ "$mode" = full ]; then
  echo 'the public profile is a profile of the fast and release gates' >&2
  exit 2
fi
private_tree() {
  [ "$profile" != public ]
}
# The public release gate (scripts/quality-gate.sh public-release, the release
# jobs of .github/workflows/ci.yml) runs on every pull request, in the same
# CI run as the public fast gate's jobs, the Security scan jobs and the
# release build, on the same commit, which main is fast-forwarded to; a tag
# publishes what that run built (scripts/release-evidence.py accepts a commit
# only when that whole run passed). The race round and the fuzzing run once a
# day on main (.github/workflows/daily.yml) instead; a red daily run refuses
# the next tag. What they already run is not run twice:
#   checks  every section of the group runs in the public fast gate with the
#           same commands (its static and unit jobs)
#   go      the Go round without the race detector: the fast gate's Go jobs
#           run every package (a test that needs a service skips there), its
#           PostgreSQL jobs run the gateway package, the Enterprise modules
#           that drive a gateway and the analytics store with every service,
#           and the go-race group runs every test with every service under
#           the race detector (the only race-tagged file, in internal/gateway,
#           loosens one time bound that the PostgreSQL jobs hold without it)
#   and, of the security group, the sections fast_covered names below.
# scripts/test_gate_groups.py proves that every command the public release
# gate leaves out is one the public fast gate runs, or one of the two whose
# coverage is stated here (the Go round and the security scan).
public_release_groups="go-race package fuzz security dynamic-scan"
# The console's browser suite, the race round and the fuzzing run once a
# day on main (.github/workflows/daily.yml, by group and shard), not on the
# pull request: a red daily run refuses the next tag. The browser suite is no
# public release group the pull request runs; the daily run names it.
public_pull_request_groups="browser"
if [ "$profile" = public ] && [ "$mode" = release ] && [ "$group" != all ]; then
  case " $public_release_groups $public_pull_request_groups " in
    *" $group "*) ;;
    *) echo "GATEWAY_GATE_GROUP=$group: the public release gate runs $public_release_groups; the CI run's Gate jobs run the rest" >&2; exit 2 ;;
  esac
fi
# fast_covered NAME: a security section the public release gate leaves to
# the same run's jobs: the public fast gate runs it with the same commands,
# or (the security scan) the Security scan job runs the same scanners, rules
# and policies over the same commit (scripts/security-scan.sh with live
# advisory data instead of a captured bundle; the release workflow's scan
# job still captures a bundle and replays the shipped artifacts' checks with
# the network denied).
fast_covered() {
  [ "$profile" = public ] && [ "$mode" = release ] || return 1
  case "$1" in
    'workflow lint' | 'dependency capability tooling' | 'dynamic scan contracts' | 'Compose rules' | 'dead code' | 'security scan') return 0 ;;
  esac
  return 1
}
# GATEWAY_GATE_STAGES runs only the named stages of the fast gate (static,
# unit, go, postgres, browser-export; unset or "all" runs every one), so CI can
# give each stage a job of its own and a failed stage reruns alone
# (gh run rerun --failed). The sections every stage builds on (the console's
# dependencies and build) run in every job. scripts/test_public_gate.py
# proves the stages' union is the whole gate and that the public workflow
# runs every stage that has a step.
stages="${GATEWAY_GATE_STAGES:-all}"
if [ "$stages" != all ]; then
  if [ "$mode" != fast ]; then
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
  case "$1" in 'console dependencies' | 'console build') return 0 ;; esac
  case " $stages " in *" $stage_name "*) return 0 ;; esac
  return 1
}
# The static stage in two CI jobs (GATEWAY_GATE_STAGES=static with
# GATEWAY_GATE_SHARD 1/2 or 2/2): 2/2 runs the Go analyses, which compile
# (Go static checks, timeout policy, dead code, deprecated API: about eight
# of the stage's thirteen minutes on a cold cache), 1/2 every other section.
# Each section runs in one shard, whole, so both still record and reuse.
# The package group in two CI jobs: 1/2 the module checksums, go vet, the
# hot-path guards and the SDK compatibility (about three minutes), 2/2 the
# load profile and the packages (about four). Each section runs whole in one.
package_shard_wanted() {
  [ "$group" = package ] && [ -n "$shard" ] || return 0
  case "$1" in
    'console dependencies' | 'console build') return 0 ;;
    'load profile' | 'packages') [ "$shard" = 2/2 ] ;;
    *) [ "$shard" = 1/2 ] ;;
  esac
}
static_shard_wanted() {
  [ "$stages" = static ] && [ -n "$shard" ] || return 0
  case "$1" in
    'console dependencies' | 'console build') return 0 ;;
    'Go static checks' | 'timeout policy' | 'dead code' | 'deprecated API') [ "$shard" = 2/2 ] ;;
    *) [ "$shard" = 1/2 ] ;;
  esac
}
in_group() {
  for name in "$@"; do
    if [ "$group" = all ] || [ "$name" = "$group" ]; then
      # The public release gate runs only its own groups (above), and a
      # pull request's browser jobs name theirs.
      if [ "$profile" != public ] || [ "$mode" != release ]; then return 0; fi
      case " $public_release_groups " in *" $name "*) return 0 ;; esac
      if [ "$group" != all ]; then
        case " $public_pull_request_groups " in *" $name "*) return 0 ;; esac
      fi
    fi
  done
  return 1
}
# Stages and sections. The gate runs in five stages, cheapest first,
# and stops at the first failure (set -e), apart from the static stage, which
# runs all its sections and lists every failure at its end: static checks, the unit tests of
# the tooling, the console and the clients, the Go round, the PostgreSQL and
# analytics-store tests, then the browser suite, the export and the
# packaging. Each section names the areas whose change can break what it
# guards (scripts/gate_select.py lists them; the gate records use them to
# reuse a pass on identical inputs); every mode runs every area. Every section prints its
# time and every stage a summary, so a slow step is visible in any log.
selected_areas=all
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
gate_documentation_site() {
  if [ ! -d docs-site/node_modules ]; then
    npm --prefix docs-site ci --offline --no-audit --no-fund || return
  fi
  npm --prefix docs-site run build || return
  # The search index is the same bytes however the file system lists the
  # pages: two index builds of a few pages compared, about a second.
  node --test docs-site/test/*.test.mjs || return
  npm --prefix docs-site run check
}
gate_producer() {
  case "$1" in
    'console build') echo gate_console_build ;;
    'documentation site') echo gate_documentation_site ;;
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
  if affects "$@"; then
    if fast_covered "$gate_section"; then
      echo "gate: $stage_name: $gate_section runs in this CI run's Gate and Security scan jobs, not again here"
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (run by this CI run's Gate and Security scan jobs)"
      return 1
    fi
    if ! stage_wanted "$gate_section"; then
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (another stage's job: GATEWAY_GATE_STAGES=$stages)"
      return 1
    fi
    if ! package_shard_wanted "$gate_section"; then
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (the other package job: GATEWAY_GATE_SHARD=$shard)"
      return 1
    fi
    if ! static_shard_wanted "$gate_section"; then
      gate_skipped="$gate_skipped
  $stage_name: $gate_section (the other static job: GATEWAY_GATE_SHARD=$shard)"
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
# The public fast gate runs only in CI, whose gate jobs all install it, and
# the public release gate leaves the OpenAPI sections to it: there it may not
# skip them either.
if { { [ "$mode" = release ] && in_group checks; } || { [ "$profile" = public ] && [ "$mode" = fast ]; }; } && [ -z "${OPENAPI_PYTHON:-}" ]; then
  echo 'the release gate and the public gate require OPENAPI_PYTHON with locked semantic-validation tools from scripts/openapi-validation-requirements.lock' >&2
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
# A CI shard runs part of a section: it neither records nor reuses. A
# static shard runs whole sections, so it does both.
if [ -z "$shard" ] || [ "$stages" = static ]; then
  gate_state=$(mktemp -d "${TMPDIR:-/tmp}/m7gtw-gate.XXXXXX")
  python3 scripts/gate_records.py prepare --state "$gate_state" --mode "$gate_requested"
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
if private_tree; then
python3 scripts/check-private-data.py
python3 scripts/check-neutral-names.py
# AGENTS.md brings every area guide below it: each is linted and must be
# linked from it.
python3 scripts/check-public-tree.py --agents-only AGENTS.md skills/gateway-change/SKILL.md skills/frontend-performance/SKILL.md skills/provider-change/SKILL.md skills/migration-change/SKILL.md skills/change-review/SKILL.md
else
python3 scripts/check-public-tree.py
fi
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
# The gate runs in CI only: nothing offers or instructs a local gate run.
python3 scripts/check-no-local-gate.py
); gate_tried $?
fi
# They read every Markdown file, the Go configuration, the console and the
# docs site's styles, about ten seconds in all: every change runs them.
# The guide documents every parameter, YAML/API/console stay in parity and
# every flag has its entry and console control: static, under a
# second each, and their tests prove each gate fails on a reintroduced gap.
# Parity holds the gaps still open in a ratchet that only shrinks
# (scripts/config-parity-baseline.json).
if in_group checks && private_tree && section 'documentation checks' always; then
gate_try; (set -e
python3 scripts/verify-docs.py
# No wall of text on a published docs page: every prose paragraph and
# list item stays within 90 words, apart from the reviewed allow list; static,
# under a second, and its test plants a long paragraph and sees it fail.
python3 scripts/check-paragraph-length.py
# One design system for the console and the site: generated token CSS
# and docs current, every declared contrast pair passing, consumers on tokens.
python3 scripts/design-tokens.py check
python3 scripts/render-performance.py --check
# The guardrail latency page's table is its recorded probe run
# (docs/performance/guardrail-latency.json): static, well under a second.
python3 scripts/render-guardrail-latency.py --check
# Every feature flag has one docs block that matches the code, and
# https://m7gtw.com/docs/reference/variables/ lists them all.
# The same run renders the edition comparison of docs/editions.md and
# docs/edition-comparison.json and fails when either is stale.
python3 scripts/render-feature-flags.py --check
python3 scripts/bench-analytics-store.py render docs/benchmarks/analytics-store.json --page docs/benchmarks/analytics-store.md --check
python3 scripts/bench-gateway-store.py render docs/benchmarks/gateway-store.json --page docs/benchmarks/analytics-store.md --check
python3 scripts/check-docs-coverage.py
python3 scripts/check-config-parity.py
python3 scripts/check-feature-flags.py
# The Quickstart's run markers: static and well under a second; CI
# runs the page itself in its own job (scripts/run-quickstart.py run).
python3 scripts/run-quickstart.py check
); gate_tried $?
fi
# Docs and blog never lag a release: every user-facing change-log entry
# links its docs page (changed since the last release), every new feature and
# flag its post, and a recorded release has published its posts; the release
# gate also holds the declared version's section and posts. It reads the
# change logs, the docs copies, the blog, the flag catalog and the npx
# package, and runs git diff: 0.1 s.
if in_group checks && private_tree && section 'release content' release docs docs-site site go deploy tooling; then
gate_try; (set -e
if [ "$mode" = release ]; then
python3 scripts/check-release-content.py --release-gate
else
python3 scripts/check-release-content.py
fi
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
# A test a security page cites as proof must exist: the threat model, the
# security assessment and the OWASP Top 10 for LLM applications page, which
# must also keep its ten risks, each with proofs and its limits
# (scripts/check-security-proofs.py). A renamed test or an edited page can
# break it; offline, half a second.
if in_group security && private_tree && section 'security proofs' docs go console tooling; then
gate_try; (set -e
python3 scripts/test_check_security_proofs.py
python3 scripts/check-security-proofs.py
); gate_tried $?
fi
# Dependency health: every direct dependency's OpenSSF Scorecard result from
# the pinned snapshot, failing on the documented rule (no result, archived,
# dangerous workflow, score under the floor) unless accepted with a reason
# (scripts/check-dependency-health.py). A manifest, the snapshot or the allow
# list can break it; offline, under a second with its tests. The snapshot
# covers this repository's manifests, the site's included, so the public
# tree's gate does not run it. The release also requires a recent snapshot.
if in_group security && private_tree && section 'dependency health' security tooling console docs-site site clients go; then
gate_try; (set -e
python3 scripts/test_check_dependency_health.py
if [ "$mode" = release ]; then
  python3 scripts/check-dependency-health.py --release
else
  python3 scripts/check-dependency-health.py
fi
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
# The budget itself only shrinks across commits: an entry raised since the
# base (the parity ratchet's, which needs this repository's history) needs a
# Sleep-Budget-Growth trailer.
if private_tree; then
python3 scripts/check-sleep-budget-growth.py
fi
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
# The fixers of scripts/gate_fix.py: every check with a write mode
# has one, and the runner fixes a planted file. Half a second.
python3 scripts/test_gate_fix.py
if private_tree; then
python3 scripts/test_gate_groups.py
# Nothing runs on the development machine itself (AGENTS.md rule 15): the
# entry point's hand-off, the checks' host guard (each planted missing), the
# fixers' copy-back and the site build's outputs; about two seconds.
python3 scripts/test_host_isolation.py
# The clean-Linux reproduction of the public CI: its records, the refusal
# of a push without one, the prepared rule of the public repository, and
# what keeps its container on the workflow's steps and pins (stand-in Docker
# and GitHub CLI; about twenty seconds, half of it building the public tree
# twice to prove its hash is stable).
python3 scripts/test_ci_local.py
# The isolated runner offline: every isolation flag of a runner, the
# image context, the seccomp profile against the pinned default, the
# allowlist proxy on loopback, the services moved into the runner's
# namespace, the prepare step on a scratch /src; about two seconds.
python3 scripts/test_sandbox.py
# The resumable integration pipeline with stand-in steps; instant.
python3 scripts/test_integration_pipeline.py
fi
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
python3 scripts/test_check_no_local_gate.py
if private_tree; then
python3 scripts/test_check_neutral_names.py
python3 scripts/test_check_sleep_budget_growth.py
fi
fi
# The release-content check's tests build scratch Git repositories (about
# 4 s).
if in_group checks && private_tree && section 'release content tooling' release site tooling; then
python3 scripts/test_check_release_content.py
fi
# The design-token tests copy the files the check reads (the tokens, the
# console's and the docs site's styles, branding.go, the brand images) and
# break each: over a minute, so only a change to those inputs runs them.
if in_group checks && private_tree && section 'design token tests' design console docs-site tooling; then
python3 scripts/test_design_tokens.py
fi
if in_group checks && private_tree && section 'documentation tooling' tooling docs console go api; then
python3 scripts/test_verify_docs.py
python3 scripts/test_check_paragraph_length.py
python3 scripts/test_import_bench_snapshot.py
python3 scripts/test_check_benchmark_site.py
python3 scripts/test_parameter_sources.py
python3 scripts/test_check_docs_coverage.py
python3 scripts/test_check_config_parity.py
python3 scripts/test_console_fields.py
python3 scripts/test_check_feature_flags.py
# The edition comparison of docs/editions.md and its data: a stale row,
# count or data file, a flag in no capability row or in two, and a
# highlight of the wrong edition fail --check (offline, under a second).
python3 scripts/test_render_feature_flags.py
python3 scripts/test_run_quickstart.py
fi
if in_group checks && section 'deployment tooling' deploy docs-site tooling; then
# The Terraform local install: its zip (built by the docs site), Secret keys,
# defaults, pins and format, statically; scripts/check-terraform-local.py
# proves it in k3d.
if private_tree; then
python3 scripts/test_terraform_local.py
fi
python3 scripts/test_render_quota_development.py
python3 scripts/test_offline_bundle.py
python3 scripts/test_offline_bundle_regression.py
python3 scripts/test_offline_bundle_v2.py
python3 scripts/test_offline_bundle_cli.py
# The reference detection service (deploy/pii-detector): its operator labels,
# the entities filter and the analyzer contract, with a stand-in for the
# model (standard library only, about a second).
python3 -m unittest discover -s deploy/pii-detector -p 'test_*.py'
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
# The npm audit verdict and its exceptions, on planted reports; offline.
python3 scripts/test_npm_audit.py
# Every security gate input (scanners, module checksums, archive digests,
# rule sets, advisory sources) is pinned; full/release also prove the
# installed scanners are the pinned ones.
if [ "$mode" = fast ]; then
  python3 scripts/test_check_security_inputs.py
else
  SECURITY_INPUTS_REQUIRE_TOOLS=1 python3 scripts/test_check_security_inputs.py
fi
# Semgrep CE over both trees the CIs scan (scripts/semgrep-gate.py): its
# offline tests here, the scan itself in the last stage of full and release.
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
if in_group checks && private_tree && section 'site tests' site design; then
# The m7gtw.com analytics client and Worker: fake DOM and loopback only.
node --test site/analytics/test/*.test.ts site/analytics/test/*.test.mjs
# The m7gtw.com Functions: m7 ai's red-team suite and both handlers on
# the real schema in in-memory SQLite, with a stand-in model and Turnstile.
node --test site/test/*.test.ts
# The analytics client is plain TypeScript; the console's pinned compiler checks it.
node web/node_modules/typescript/bin/tsc -p site/analytics/tsconfig.json
node web/node_modules/typescript/bin/tsc -p site/tsconfig.json
fi
# The documentation site is published apart from the gateway; every
# mode still builds and link-checks it. Dependency downloads remain an explicit setup.
if in_group checks && private_tree && section 'documentation site' docs docs-site design api guides site; then
gate_documentation_site
fi
# The m7gtw.com landing pages and the blog: the blog's build
# rules (front matter, drafts, renderer, feeds, scaffold), then the build, then
# SEO, links into the docs build above, inline scripts, drafts and first-view
# budgets checked offline.
if in_group checks && private_tree && section 'landing and blog' site docs docs-site design; then
if [ ! -d site/landing/node_modules ]; then
  npm --prefix site/landing ci --offline --ignore-scripts --no-audit --no-fund
fi
npm --prefix site/landing test
npm --prefix site/landing run build
node site/scripts/check-site.mjs --gate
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
# Go's test cache skips any package whose inputs are unchanged.
if in_group go && section 'Go round' go-unit; then
  if [ "$mode" = release ]; then
    python3 scripts/go-test-shards.py --deny-network --count=1 --timeout="$go_timeout" "$@"
  elif [ "$mode" = full ]; then
    python3 scripts/go-test-shards.py --deny-network --timeout="$go_timeout"
  else
    python3 scripts/go-test-shards.py --deny-network "$@"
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
  python3 scripts/with-test-services.py --shutdown-grace-seconds 4 --cleanup-timeout-seconds 10 -- python3 scripts/gateway-postgres-tests.py --deny-network ${shard:+--shard "$shard"}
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
  if in_group package && section 'module checksums' go; then go mod verify; fi
  if in_group go-race && section 'Go race round' go-unit; then
    if [ "$mode" = release ]; then
      python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout="$go_timeout" "$@"
    else
      python3 scripts/go-test-shards.py --deny-network --race --timeout="$go_timeout"
    fi
  fi
  if in_group package && section 'go vet' go; then go vet ./...; fi
fi
# Hot-path guards of the chat request path: allocation ceilings, linear
# growth with the body and zero allocations for a feature that is off,
# plus the overhead over a zero-delay upstream (reported, not gated).
# Allocation counts are process-wide, so the guards run alone in a fresh
# test binary without the race detector; the Go rounds above skip them.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && section 'hot-path guards' go; then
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
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && section 'load profile' go; then
  GATEWAY_LOAD_PROFILE=1 go test -count=1 -v -run '^TestLoadProfile' ./internal/gateway/
fi

stage browser-export
# The public tree as the export builds it from HEAD, with every public check.
# m7gtw.com in real browsers: the landing, legal, blog and docs pages as
# Cloudflare Pages serves them (site/dist/, built here from the tree with its
# offline checks), in Chromium and, for the phone checks, in WebKit on two
# iPhone profiles (web/playwright.docs.config.mjs). Full and release run it;
# fast does not, to keep its budget (about 5.7 minutes; rule 4). These specs once ran in no gate,
# and 31 of their 101 tests failed unseen. Browsers are an explicit setup;
# a missing one fails here.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group browser && private_tree && section 'site browser specs' site docs docs-site design; then
  PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-$PWD/web/.playwright-browsers}"
  export PLAYWRIGHT_BROWSERS_PATH
  node web/scripts/check-browser.mjs chromium webkit
  sh scripts/build-site.sh --offline
  # A free loopback port of its own, so two checkouts' gates never meet on
  # the configuration's default one.
  DOCS_HOSTED_PORT=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  export DOCS_HOSTED_PORT
  if [ -n "$shard" ]; then
    npm --prefix web run test:docs-hosted -- --shard="$shard"
  else
    npm --prefix web run test:docs-hosted
  fi
fi
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group browser && section 'browser suite' console; then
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
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group checks && private_tree && section 'benchmark page' docs; then
  # Every number on the benchmark reproduction page against its JSON.
  python3 scripts/check-benchmark-site.py
fi
# Semgrep CE over both trees the CIs scan, this repository and the public
# tree the export builds, from one snapshot of the working tree, with the
# pinned image and rules (scripts/semgrep-gate.py). It never downloads: no
# Docker, image or rules checkout fails the step (python3
# scripts/semgrep-gate.py install provides the last two). Full and release
# only: about 2.5 minutes on a quiet host and over 10 under load, beyond
# the fast gate's budget; on a push, CI's own Semgrep job scans this tree.
# The public repository's CI runs the scan in a job of its own.
if [ "$mode" != fast ] && in_group security && private_tree && section 'Semgrep over both trees' security; then
python3 scripts/semgrep-gate.py
fi
# The package group takes the release-only packaging and Go
# checks out of checks, which took 15 minutes alone on a 2-vCPU runner.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && section 'packages' deploy; then
  scripts/verify-deployment-modes.sh package
  sh scripts/verify-prompt-sdk.sh
fi
# A failing fuzz input is written under the package's testdata/fuzz,
# printed, and fails the step; fixed, it is committed and every Go round
# replays it. A group of its own: 20 s per target is about ten minutes,
# which made the package group the longest release job (18 minutes).
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group fuzz && section 'fuzzing' go; then
  python3 scripts/fuzz-targets.py --fuzztime 20s ${shard:+--shard "$shard"}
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
# PostgreSQL; neither is ever skipped. Each profile scans for eight to
# thirteen minutes in two passes (inference, then admin, each on a gateway
# and database of its own), so the release jobs run them in three shards,
# the two admin passes alone; unsharded, everything runs here.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group dynamic-scan && section 'dynamic scan' go api security tooling deploy; then
  case "$shard" in
    '')
      python3 scripts/dast-scan.py --self-test
      python3 scripts/dast-scan.py --profile shipped --report test-results/dast/shipped
      python3 scripts/dast-scan.py --profile all-flags --report test-results/dast/all-flags
      ;;
    # One or two passes each: each profile's floors are judged over its two
    # passes' reports by the CI job that reads them (dast-scan.py --judge).
    1/3)
      python3 scripts/dast-scan.py --self-test
      python3 scripts/dast-scan.py --profile shipped --pass inference --report test-results/dast/shipped-inference
      python3 scripts/dast-scan.py --profile all-flags --pass inference --report test-results/dast/all-flags-inference
      ;;
    2/3) python3 scripts/dast-scan.py --profile shipped --pass admin --report test-results/dast/shipped-admin ;;
    3/3) python3 scripts/dast-scan.py --profile all-flags --pass admin --report test-results/dast/all-flags-admin ;;
  esac
fi
if [ "$mode" = release ] && in_group security && section 'security scan' security; then
  scripts/security-scan.sh --publication "${SECURITY_PUBLICATION:-release-$(git rev-parse --short=12 HEAD)-$(date -u +%Y%m%d%H%M%S)}"
fi
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package && section 'official SDK compatibility' clients; then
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
