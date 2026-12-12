#!/bin/sh
# Jobs that run the product's Go tests. The first argument names the round:
#   unit [--coverage DIR | --shard K/N]   every package without a database (a test that
#                           needs a service skips here and runs in postgres)
#   postgres K/N            the gateway package, the Enterprise modules that
#                           drive a gateway, the store's money-path invariants
#                           and the analytics store, against owned PostgreSQL,
#                           Redis, Memcached and ClickHouse
#   race K/N                every package with every service under the race
#                           detector, one of N parts
#   race-changed PACKAGE... the same for the named import paths only (a pull
#                           request that changed a few small packages)
#   fuzz K/N                every fuzz target for 20 seconds, one of N parts
#   guards 1|2              1: module checksums, go vet, the hot-path
#                           allocation guards and the official SDKs against a
#                           local gateway; 2: the load profile and the packages
# The tests run with the network denied (--deny-network), and a round that
# needs services starts its own and removes them (scripts/with-test-services.py).
. "$(dirname "$0")/lib.sh"
round=${1:?usage: go.sh unit|postgres|race|race-changed|fuzz|guards ...}
case "$round" in
unit) ci_services fast "$@" ;;
postgres) ;;
*) ci_services release "$@" ;;
esac
shift
ci_go_toolchain
case "$round" in
unit|postgres|race|race-changed|race-critical)
  command -v helm >/dev/null && command -v kubectl >/dev/null || { echo "missing pinned helm or kubectl" >&2; exit 1; }
  ;;
esac
ci_console
case "$round" in
unit)
  case "$#:${1:-}" in
  0:|2:--shard) ;;
  2:--coverage)
    GATEWAY_GO_COVERAGE_DIR=${2:?--coverage DIR}
    export GATEWAY_GO_COVERAGE_DIR
    shift 2
    ;;
  *) echo "expected --coverage DIR or --shard K/N" >&2; exit 2 ;;
  esac
  python3 scripts/go-test-shards.py --deny-network "$@"
  ;;
postgres)
  python3 scripts/with-test-services.py --shutdown-grace-seconds 4 --cleanup-timeout-seconds 10 -- \
    python3 scripts/gateway-postgres-tests.py --deny-network --shard "${1:?postgres K/N}"
  ;;
race)
  python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout=60m --shard "${1:?race K/N}"
  ;;
race-critical)
  # Prove each selected invariant still exists before running it under race
  # with the same owned databases and network isolation as the full round.
  required='TestAuthorizedRequestPreservesScopeAcrossConcurrentRevocationWithPostgres TestQuotaReviewConcurrentCumulativeAdmissionAcrossPoolsWithPostgres TestQuotaReviewLateSettlementUsesCapturedWindowWithPostgres TestCacheBackendConcurrentApplyBuildsOnce TestRealtimeLeaseConcurrentAcquirePostgres TestConcurrentChecksReadAStreamWindowTogether TestWeightedRoutingConcurrentSubsets TestQuotaAuthorConcurrentReservationsAndImmutableRatesPostgres'
  inventory=$(go test -race -list '^Test' ./internal/gateway)
  for name in $required; do printf '%s\n' "$inventory" | grep -Fx "$name" >/dev/null || exit 1; done
  pattern=$(printf '%s' "$required" | tr ' ' '|')
  python3 scripts/deny_network.py -- sh -c 'exec "$DENYNET" go test -race -count=1 -run "$1" ./internal/gateway' sh "^($pattern)$"
  ;;
race-changed)
  [ "$#" -gt 0 ] || { echo 'go.sh race-changed: name at least one package' >&2; exit 2; }
  plan=$(mktemp "${TMPDIR:-/tmp}/race-plan.XXXXXX")
  graph=$(mktemp "${TMPDIR:-/tmp}/race-graph.XXXXXX")
  trap 'rm -f "$plan" "$graph"' EXIT
  go list -race -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... > "$graph"
  go run ./scripts/ci-changes --race-graph "$graph" --packages "$@" > "$plan"
  python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout=60m --plan "$plan"
  ;;
fuzz)
  python3 scripts/fuzz-targets.py --fuzztime 20s --shard "${1:?fuzz K/N}"
  ;;
guards)
  case "${1:?guards 1|2}" in
  1)
    go mod verify
    go vet ./...
    GATEWAY_HOT_PATH_GUARDS=1 go test -count=1 -v -run '^TestHotPath' ./internal/gateway/
    "${SDK_PYTHON:?an isolated Python with scripts/sdk-compat-requirements.lock installed}" scripts/verify-sdk-compat.py
    ;;
  2)
    GATEWAY_LOAD_PROFILE=1 go test -count=1 -v -run '^TestLoadProfile' ./internal/gateway/
    scripts/verify-deployment-modes.sh package
    sh scripts/verify-prompt-sdk.sh
    ;;
  *) echo 'usage: go.sh guards 1|2' >&2; exit 2 ;;
  esac
  ;;
*) echo 'usage: go.sh unit|postgres|race|race-changed|fuzz|guards ...' >&2; exit 2 ;;
esac
