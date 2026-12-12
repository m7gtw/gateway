#!/bin/sh
# Job "static": what can be judged without running the product. One argument:
#   checks  the tree, documentation, release, supply-chain and deployment rules
#   go      the Go analyses, which compile (vet, formatting, timeouts, dead
#           code)
#   deprecated  the deprecated API check; with --all-builds as a second argument the
#           deprecated-API check also analyses the builds a pull request
#           leaves to main (race, other systems: about eight more minutes)
# Every check runs and every failure is listed before the job fails.
. "$(dirname "$0")/lib.sh"
part=${1:?usage: static.sh checks|go|deprecated [--all-builds]}
ci_go_toolchain
case "$part" in
checks)
  # The tree's rules. Personal data and other products' names are checked
  # against lists that are secrets, in the private-lists job.
  try python3 scripts/check-public-tree.py
  try python3 scripts/check-product-name.py
  try python3 scripts/check-engine-names.py
  try go run ./scripts/check-tracked-artifacts
  try python3 scripts/check-pinned-deps.py
  try python3 scripts/check-security-inputs.py
  try go run ./scripts/check-no-local-gate
  try go run ./scripts/check-release-version
  # Documentation: every parameter and flag documented, YAML, API and console
  # in parity, generated pages current.
  try python3 scripts/verify-docs.py
  try go run ./scripts/check-paragraph-length
  try python3 scripts/design-tokens.py check
  try python3 scripts/render-performance.py --check
  try go run ./scripts/render-performance-table --check guardrail-latency judge-guardrails trajectory-routing
  try python3 scripts/render-feature-flags.py --check
  try python3 scripts/bench-analytics-store.py render docs/benchmarks/analytics-store.json --page docs/benchmarks/analytics-store.md --check
  try python3 scripts/bench-gateway-store.py render docs/benchmarks/gateway-store.json --page docs/benchmarks/analytics-store.md --check
  try python3 scripts/check-docs-coverage.py
  try python3 scripts/check-config-parity.py
  try python3 scripts/check-feature-flags.py
  try python3 scripts/run-quickstart.py check
  try go run ./scripts/check-security-proofs
  # The change log links its docs pages and posts; the declared version's
  # section and posts are complete (a tag publishes this commit).
  try python3 scripts/check-release-content.py --release-gate
  # Workflows: the pinned zizmor, offline.
  try python3 scripts/check-security-inputs.py --tools "$tools" --only zizmor
  try python3 scripts/check-workflows.py
  # Supply chain, in the form a release requires: known malicious packages
  # against a recent snapshot, the reviewed capabilities of every Go
  # dependency (which loads package web, so the console is built first) and
  # the health of every direct dependency.
  try python3 scripts/check-security-inputs.py --tools "$tools" --only osvscanner --only capslock
  try python3 scripts/check-malicious-packages.py --release
  ci_console
  try python3 scripts/check-go-capabilities.py --verify
  try python3 scripts/check-dependency-health.py --release
  # The contract: OpenAPI 3.1 semantics with the locked validator. Without
  # the interpreter this fails; it never skips.
  try "${OPENAPI_PYTHON:?the locked environment of scripts/openapi-validation-requirements.lock}" scripts/verify-openapi.py api/openapi.yaml
  # Deployment files.
  try python3 scripts/render-quota-development.py --check
  try python3 -m json.tool deploy/observability/gateway.json
  try kubectl kustomize .
  try kubectl kustomize deploy/observability
  try kubectl kustomize deploy/datastore
  try scripts/verify-kustomize-database.sh
  try scripts/verify-helm-chart.sh
  try scripts/verify-deployment-modes.sh
  try python3 scripts/check-compose.py
  try npm --prefix web run format:check
  ;;
go)
  ci_console
  try env GOOS=windows GOARCH=amd64 go vet ./internal/securefile/ ./internal/config/
  try env GOOS=windows GOARCH=386 go vet ./internal/netlisten/
  try env GOOS=linux GOARCH=386 go vet ./internal/netlisten/
  try go run ./cmd/parameters -check
  try go run ./cmd/loggingcheck
  try go run ./cmd/testhygiene
  try go run ./cmd/timeoutcheck
  try go run ./scripts/check-sleep-budget-growth
  gofmt_clean() {
    unformatted=$(gofmt -l cmd internal api web scripts)
    [ -z "$unformatted" ] || { echo "Go files need gofmt (fix: gofmt -w cmd internal api web scripts): $unformatted" >&2; return 1; }
  }
  try gofmt_clean
  try python3 scripts/check-security-inputs.py --tools "$tools" --only deadcode --only staticcheck
  try scripts/dead-code.sh
  ;;
deprecated)
  # Stop before executing a binary whose embedded identity did not verify.
  python3 scripts/check-security-inputs.py --tools "$tools" --only staticcheck
  # SA1019 inspects Go source, including tests. web/ui.go needs a file
  # for go:embed even though staticcheck never serves the embedded bytes.
  # Keep a real console build if this checkout already has one.
  if [ -L web ] || [ -L web/dist ]; then
    echo 'staticcheck: expected a local web/dist directory' >&2
    exit 1
  fi
  if [ ! -f web/dist/index.html ]; then
    created_dist=false
    placeholder=
    cleanup_embed() {
      if [ -n "$placeholder" ]; then rm -f "$placeholder"; fi
      if [ "$created_dist" = true ]; then rmdir web/dist 2>/dev/null || :; fi
    }
    trap cleanup_embed EXIT
    if [ ! -d web/dist ]; then
      mkdir web/dist
      created_dist=true
      placeholder=web/dist/staticcheck-embed
      touch "$placeholder"
    else
      placeholder=$(mktemp web/dist/staticcheck-XXXXXXXX)
    fi
  fi
  if [ "${2:-}" = --all-builds ]; then
    try python3 scripts/deprecated-api.py
  else
    try python3 scripts/deprecated-api.py --fast
  fi
  ;;
*) echo 'usage: static.sh checks|go|deprecated [--all-builds]' >&2; exit 2 ;;
esac
ci_verdict
