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
# GATEWAY_GATE_GROUP splits the release gate into parallel parts for CI
# (.github/workflows/full.yml). Each step below belongs to a
# group, and the groups' union is exactly the whole gate; unset or "all" runs
# everything in the original order. scripts/test_gate_groups.py checks that
# the workflow runs every group.
group="${GATEWAY_GATE_GROUP:-all}"
case "$group" in
  all | checks | package | security | browser | go | go-race) ;;
  *) echo 'GATEWAY_GATE_GROUP must be all, checks, package, security, browser, go or go-race' >&2; exit 2 ;;
esac
if [ "$group" != all ] && [ "$mode" != release ]; then
  echo 'GATEWAY_GATE_GROUP splits only the release gate' >&2
  exit 2
fi
# GATEWAY_GATE_SHARD=K/N splits one group further into N parallel CI jobs:
# the browser suite through Playwright's --shard and the Go rounds
# through go-test-shards.py --shard, whose own tests prove its shards cover
# the plan exactly once. Only those three groups take it.
shard="${GATEWAY_GATE_SHARD:-}"
if [ -n "$shard" ]; then
  case "$group" in
    browser | go | go-race) ;;
    *) echo 'GATEWAY_GATE_SHARD splits only the browser, go and go-race groups' >&2; exit 2 ;;
  esac
  if ! printf '%s\n' "$shard" | grep -Eq '^[1-9][0-9]?/[1-9][0-9]?$' \
      || [ "${shard%/*}" -gt "${shard#*/}" ]; then
    echo 'GATEWAY_GATE_SHARD must be K/N with 1 <= K <= N, such as 2/4' >&2
    exit 2
  fi
fi
# GATEWAY_GATE_PROFILE=public (scripts/quality-gate.sh public) is the gate of
# the public repository, a profile of fast, never of full or release.
profile="${GATEWAY_GATE_PROFILE:-private}"
case "$profile" in
  private | public) ;;
  *) echo 'GATEWAY_GATE_PROFILE must be private or public' >&2; exit 2 ;;
esac
if [ "$profile" = public ] && [ "$mode" != fast ]; then
  echo 'the public profile is a profile of the fast gate' >&2
  exit 2
fi
in_group() {
  [ "$group" = all ] && return 0
  for name in "$@"; do [ "$name" = "$group" ] && return 0; done
  return 1
}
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
if in_group checks; then
python3 -m unittest discover -s scripts -p test_test_services.py
python3 -m unittest discover -s scripts -p test_go_test_shards.py
# The Go rounds run every go test with outbound network denied, loopback
# and the owned fixture's services excepted (cmd/denynet, proven on this host
# before each round); a planted test that dials a public address fails here.
python3 -m unittest discover -s scripts -p test_deny_network.py
python3 -m unittest discover -s scripts -p test_gateway_postgres_tests.py
python3 -m unittest discover -s scripts -p test_console_preview.py
python3 -m unittest discover -s scripts -p test_release_build_flags.py
python3 -m unittest discover -s scripts -p test_release_trust_keys.py
python3 scripts/test_quota_live.py
python3 scripts/test_certify_npx.py
python3 scripts/test_certify_runtime.py
python3 scripts/test_sdk_compat_harness.py
python3 scripts/test_certify_prompt_sdk.py
python3 -m unittest discover -s clients/python/tests
# The TypeScript and Go prompt clients: loopback tests, no network.
node --test clients/typescript/test/*.test.mjs
(cd clients/go && GOPROXY=off go vet ./...)
python3 scripts/deny_network.py -- sh -c 'cd clients/go && GOPROXY=off GOTOOLCHAIN=local exec "$DENYNET" go test -count=1 ./...'
fi
if in_group security; then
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
# Compose misconfiguration: Trivy has no Compose checks, so the
# project's own rules (internal/composecheck, tested in the Go rounds) over
# every Compose file and the one the offline bundle writes, minus
# .compose-exceptions.yaml. Static, offline and under a second once built;
# the release replay runs it again for the publication's verdict. Its test
# proves the gate checks the offline document the preparer really writes.
python3 scripts/test_check_compose.py
python3 scripts/check-compose.py
fi
if in_group checks; then
# What may leave this repository: personal data, other products' names
# and the public tree's rules. Each check fails closed under CI without its
# private list (secrets PRIVATE_DATA_VALUES and NEUTRAL_NAMES_LIST).
python3 scripts/test_check_private_data.py
python3 scripts/test_check_public_tree.py
python3 scripts/test_public_gate.py
# The private lists are secrets: in the public repository a job of its own
# holds them (ci.yml, private-lists) and runs these checks there.
python3 scripts/check-public-tree.py
fi
if in_group checks; then
# The product is called m7gtw: no versioned text carries the old name,
# apart from the history its allow list names; the test plants one and fails.
python3 scripts/test_check_product_name.py
python3 scripts/check-product-name.py
# Infrastructure parameters are named by function, not engine: static,
# well under a second, and its test proves a reintroduced engine name fails.
python3 scripts/test_check_engine_names.py
python3 scripts/check-engine-names.py
fi
if in_group checks; then
python3 scripts/test_bootstrap_local_secrets.py
# No build output (executable or oversized file) is versioned.
python3 scripts/test_check_tracked_artifacts.py
python3 scripts/check-tracked-artifacts.py
python3 scripts/test_check_pinned_deps.py
python3 scripts/check-pinned-deps.py
# The CI helpers: coverage merge, Semgrep exceptions and verdict, the
# release tag/version check, the per-platform image split, the privacy
# probe, its visibility switch and the release signature's wiring.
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
fi
# Every security gate input (scanners, module checksums, archive digests,
# rule sets, advisory sources) is pinned; full/release also prove the
# installed scanners are the pinned ones.
if in_group security; then
if [ "$mode" = fast ]; then
  python3 scripts/test_check_security_inputs.py
else
  SECURITY_INPUTS_REQUIRE_TOOLS=1 python3 scripts/test_check_security_inputs.py
fi
fi
if in_group checks; then
python3 scripts/check-security-inputs.py
# The host build never compiles Windows-only files: type-check them and their
# tests, so the Windows mounted-file reader cannot rot unseen.
GOOS=windows GOARCH=amd64 go vet ./internal/securefile/ ./internal/config/
# The listener's integer bounds compile on 32-bit targets too: an
# untyped constant above MaxInt32 compared with an int does not.
GOOS=windows GOARCH=386 go vet ./internal/netlisten/
GOOS=linux GOARCH=386 go vet ./internal/netlisten/
python3 scripts/test_render_quota_development.py
python3 scripts/render-quota-development.py --check
python3 scripts/test_offline_bundle.py
python3 scripts/test_offline_bundle_regression.py
python3 scripts/test_offline_bundle_v2.py
python3 scripts/test_offline_bundle_cli.py
python3 scripts/test_edition_build.py
python3 scripts/test_inspect_image.py
go run ./cmd/parameters -check
# Reviewed error ownership: no new silent server failure or nil-cause helper.
go run ./cmd/loggingcheck
# Test hygiene, static and about a second: a time.Sleep budget per test file
# that only shrinks (scripts/test-sleep-budget.json), no skip on an unset
# service of the owned fixture outside internal/testservices, no Test
# function without an assertion. Its tests plant each violation.
go run ./cmd/testhygiene
if [ -n "${OPENAPI_PYTHON:-}" ]; then
  "$OPENAPI_PYTHON" scripts/verify-openapi.py api/openapi.yaml
  "$OPENAPI_PYTHON" scripts/test_verify_openapi.py
else
  echo 'SKIP complete OpenAPI semantic validation: no locked environment at ~/.cache/m7gtw-tooling/openapi and OPENAPI_PYTHON is unset (scripts/openapi-validation-requirements.lock); required for release.' >&2
fi
unformatted=$(gofmt -l cmd internal api web scripts)
if [ -n "$unformatted" ]; then
  echo "Go files need gofmt: $unformatted" >&2
  exit 1
fi
python3 -m json.tool deploy/observability/gateway.json >/dev/null
kubectl kustomize . >/dev/null
kubectl kustomize deploy/observability >/dev/null
kubectl kustomize deploy/datastore >/dev/null
scripts/verify-kustomize-database.sh
scripts/verify-helm-chart.sh
fi
if [ ! -d web/node_modules ]; then
  npm --prefix web ci --no-audit --no-fund
fi
if in_group browser && { [ "$mode" = full ] || [ "$mode" = release ]; }; then
  # Downloads are an explicit setup step, never an implicit gate operation.
  PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-$PWD/web/.playwright-browsers}"
  export PLAYWRIGHT_BROWSERS_PATH
  node web/scripts/check-browser.mjs
fi
if in_group checks; then
npm --prefix web run format:check
fi
# Build before the unit tests: the preview-wrapper tests run the real wrapper,
# which refuses a missing or stale web/dist, so a fresh checkout failed.
# Every group compiles the gateway or serves the console, so each builds it.
npm --prefix web run build
# No dead code: deadcode and staticcheck U1000, the
# release scan's own check, in every mode, so unused code fails the change
# that leaves it instead of piling up until a release. After the console
# build: packages that embed web/dist do not compile without it. About seven
# seconds with warm caches, thirty with empty ones. The tools are the pinned ones or the step
# fails naming scripts/install-security-tools.sh; it never skips.
if in_group security; then
python3 scripts/test_dead_code.py
python3 scripts/check-security-inputs.py --tools "${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}" --only deadcode --only staticcheck
scripts/dead-code.sh
fi
if in_group checks; then
npm --prefix web test
fi
if [ "$mode" = full ] || [ "$mode" = release ]; then
  if in_group browser; then
    if [ -n "$shard" ]; then
      npm --prefix web run test:browser -- --shard="$shard"
    else
      npm --prefix web run test:browser
    fi
  fi
  # The package group takes the release-only packaging and Go
  # checks out of checks, which took 15 minutes alone on a 2-vCPU runner.
  if in_group package; then
    scripts/verify-deployment-modes.sh package
    sh scripts/verify-prompt-sdk.sh
  fi
else
  scripts/verify-deployment-modes.sh
fi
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
if in_group go; then
  if [ "$mode" = release ]; then
    python3 scripts/go-test-shards.py --deny-network --count=1 --timeout="$go_timeout" "$@"
  elif [ "$mode" = full ]; then
    python3 scripts/go-test-shards.py --deny-network --timeout="$go_timeout"
  else
    python3 scripts/go-test-shards.py --deny-network
  fi
fi
# The fast Go round above has no database, so every PostgreSQL test of the
# gateway package skips in it; they rotted between two full runs.
# The fast gate runs the package once more against its own owned
# PostgreSQL, in parallel parts. Full and release already run every group
# above against their fixtures. The nested runner's grace (4 s) and cleanup
# (10 s) fit the 30 s shutdown budget this gate's runner hands its child.
if [ "$mode" = fast ]; then
  python3 scripts/with-test-services.py --shutdown-grace-seconds 4 --cleanup-timeout-seconds 10 -- python3 scripts/gateway-postgres-tests.py --deny-network
fi
if [ "$mode" = full ] || [ "$mode" = release ]; then
  if in_group package; then go mod verify; fi
  if in_group go-race; then
    if [ "$mode" = release ]; then
      python3 scripts/go-test-shards.py --deny-network --race --count=1 --timeout="$go_timeout" "$@"
    else
      python3 scripts/go-test-shards.py --deny-network --race --timeout="$go_timeout"
    fi
  fi
  if in_group package; then go vet ./...; fi
fi
# Hot-path guards of the chat request path: allocation ceilings, linear
# growth with the body and zero allocations for a feature that is off,
# plus the overhead over a zero-delay upstream (reported, not gated).
# Allocation counts are process-wide, so the guards run alone in a fresh
# test binary without the race detector; the Go rounds above skip them.
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package; then
  GATEWAY_HOT_PATH_GUARDS=1 go test -count=1 -v -run '^TestHotPath' ./internal/gateway/
fi
# Fuzzing: every Go fuzz target for a fixed 20 s, its checked-in corpus
# first. A failing input is written under the package's testdata/fuzz,
# printed, and fails the step; fixed, it is committed and every Go round
# replays it. The step's own tests (inventory, a planted crash found by the
# real fuzzer and replayed) run in every mode.
if in_group checks; then
python3 scripts/test_fuzz_targets.py
fi
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package; then
  python3 scripts/fuzz-targets.py --fuzztime 20s
fi

# Vulnerabilities, static analysis, secrets and the SBOM. A
# release is a new publication: it captures current advisory data into an
# immutable bundle, then the offline replay of that bundle is the verdict.
# Set SECURITY_PUBLICATION to name it.
if [ "$mode" = release ] && in_group security; then
  scripts/security-scan.sh --publication "${SECURITY_PUBLICATION:-release-$(git rev-parse --short=12 HEAD)-$(date -u +%Y%m%d%H%M%S)}"
fi
if { [ "$mode" = full ] || [ "$mode" = release ]; } && in_group package; then
  if [ -n "${SDK_PYTHON:-}" ]; then
    "$SDK_PYTHON" scripts/verify-sdk-compat.py
  else
    echo 'SKIP official SDK compatibility: set SDK_PYTHON to an isolated Python with the hashed test lock installed.'
  fi
fi
