#!/bin/sh
# Security scanners and SBOM of the release gate. Any finding fails:
#   govulncheck  Go vulnerabilities the code actually reaches
#   gosec        static analysis, medium severity and up; a false positive is
#                annotated in place with #nosec and the reason
#   golangci     the same gosec rules (golangci-lint's gosec 2.29.0) loaded
#                per package, so the large packages are analysed whole
#   deadcode     functions no binary (cmd/, scripts/) reaches; a helper only
#                tests call lives in a _test.go file
#   staticcheck  U1000 without tests: unused constants, variables, types and
#                fields, which deadcode does not see (both through
#                scripts/dead-code.sh, which every gate mode also runs)
#   npm audit    the console and the documentation site, minus the advisories
#                .npm-audit-exceptions.yaml accepts (scripts/npm_audit.py)
#   gitleaks     secrets in this project's git history and uncommitted changes
#   govulncheck and gosec again for the shipped windows/amd64, darwin/arm64
#                and darwin/amd64 binaries
#   trivy        HIGH/CRITICAL vulnerabilities in every lockfile and
#                misconfiguration in the Dockerfile, Kubernetes and Helm, the
#                chart also rendered with every opt-in template (the
#                validation and benchmark tooling never ships: skipped)
#   compose      the project's own Compose rules (scripts/check-compose.py;
#                Trivy has no Compose checks), minus .compose-exceptions.yaml
#   syft         CycloneDX SBOM of the source, in test-results/security/,
#                and the license policy over it (scripts/check-licenses)
#   zizmor       GitHub Actions security lint of every workflow
#                (scripts/check-workflows.py, which every gate mode also runs)
# Tools come from scripts/install-security-tools.sh. Every scanner, rule set
# and policy is pinned in scripts/security-inputs.lock.json and checked
# below before any scan.
#
# Ship verdicts:
#   --publication <id> [--artifacts-only] [--image-archive <tar> --image-sha256 <hex>]
#                 [--release-assets <dir> --release-assets-sha256 <hex> --release-arch <arch>]
#       a new publication: capture current public advisory data into the
#       immutable bundle test-results/security-inputs/<id> (network), then
#       replay every scanner against exactly that bundle with the network
#       denied (scripts/replay-security-inputs.py). --artifacts-only replays
#       only the source SBOM and its licence policy, the image and the
#       binaries, and needs both: the release workflow's scan job, beside a
#       CI run on the same commit whose Security scan job ran every source
#       check (security_replay.py, the artifacts scope).
#   --replay <bundle dir> [--modcache <dir>] [--image-archive ... --image-sha256 ...]
#       historical replay of an existing bundle; it reproduces that verdict
#       and never authorizes a new publication. --modcache replays on an
#       existing module cache instead of downloading one (a replay with no
#       network cannot download); go mod verify still checks it against
#       go.sum with the network denied.
# Without arguments (or "image <ref>") the scanners fetch live data: a
# developer intelligence check, never a ship verdict.
# SECURITY_SCAN_PART splits the live scan into two parallel CI jobs that
# together run all of it: 1/2 the Go scanners for linux and every other
# scanner, 2/2 the Go scanners for the shipped windows/amd64, darwin/arm64 and
# darwin/amd64 binaries (about five minutes each, nine to twelve as one job).
# Unset runs both.
set -eu
cd "$(dirname "$0")/.."
tools="${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}"
for tool in govulncheck gosec golangci deadcode staticcheck gitleaks osvscanner capslock trivy syft zizmor; do
  if [ ! -x "$tools/$tool" ]; then
    echo "missing $tool in $tools; run scripts/install-security-tools.sh" >&2
    exit 2
  fi
done
# A stale, replaced or unpinned tool or rule set cannot produce a verdict.
python3 scripts/check-security-inputs.py --tools "$tools"
# Only the image and release-assets options pass through, in this order: the
# bundle, root, tools and network of a ship verdict are fixed here.
image_args() {
  if [ "$#" -ge 4 ] && [ "$1" = --image-archive ] && [ "$3" = --image-sha256 ]; then shift 4; fi
  if [ "$#" -eq 6 ] && [ "$1" = --release-assets ] && [ "$3" = --release-assets-sha256 ] && [ "$5" = --release-arch ]; then shift 6; fi
  if [ "$#" -ne 0 ]; then
    echo "only --image-archive <tar> --image-sha256 <hex> and --release-assets <dir> --release-assets-sha256 <hex> --release-arch <arch> may follow" >&2
    exit 2
  fi
}
case "${1:-}" in
  --publication)
    [ -n "${2:-}" ] || { echo "usage: security-scan.sh --publication <id> [--artifacts-only] [--image-archive <tar> --image-sha256 <hex>] [--release-assets <dir> --release-assets-sha256 <hex> --release-arch <arch>]" >&2; exit 2; }
    publication=$2
    shift 2
    scope=all
    if [ "${1:-}" = --artifacts-only ]; then
      scope=artifacts
      shift
    fi
    image_args "$@"
    python3 scripts/refresh-security-inputs.py --publication "$publication" --tools "$tools"
    exec python3 scripts/replay-security-inputs.py --bundle "test-results/security-inputs/$publication" --tools "$tools" --scope "$scope" "$@"
    ;;
  --replay)
    [ -n "${2:-}" ] || { echo "usage: security-scan.sh --replay <bundle dir> [--modcache <dir>] [--image-archive <tar> --image-sha256 <hex>] [--release-assets <dir> --release-assets-sha256 <hex> --release-arch <arch>]" >&2; exit 2; }
    bundle=$2
    shift 2
    modcache=
    if [ "${1:-}" = --modcache ]; then
      [ -n "${2:-}" ] || { echo "--modcache needs a directory" >&2; exit 2; }
      modcache=$2
      shift 2
    fi
    image_args "$@"
    exec python3 scripts/replay-security-inputs.py --bundle "$bundle" --tools "$tools" ${modcache:+--modcache "$modcache"} "$@"
    ;;
esac
echo "live intelligence scan: scanners fetch current data; not a ship verdict (use --publication)" >&2
part=${SECURITY_SCAN_PART:-}
case "$part" in
  '' | 1/2 | 2/2) ;;
  *) echo 'SECURITY_SCAN_PART must be 1/2 or 2/2 (unset: the whole scan)' >&2; exit 2 ;;
esac
in_part() {
  [ -z "$part" ] || [ "$part" = "$1" ]
}
# Ambient settings must not change the verdict: Trivy and npm read TRIVY_*
# and npm_config_* variables, and the go command reads GOFLAGS and the go env
# file. Implicit config files in the tree are pinned by the check above.
for name in $(env | sed -n -E 's/^(TRIVY_[A-Za-z0-9_]*|[Nn][Pp][Mm]_[Cc][Oo][Nn][Ff][Ii][Gg]_[A-Za-z0-9_]*)=.*/\1/p'); do
  unset "$name"
done
unset GOFLAGS
export GOENV=off
out=test-results/security
mkdir -p "$out"
if in_part 1/2; then
"$tools/govulncheck" ./...
"$tools/gosec" -quiet -severity medium -confidence medium ./...
fi
# The shipped Windows and macOS binaries: govulncheck over the whole
# module, gosec and its per-package rules over the packages with
# platform-specific files and cmd/gateway (security_replay.platform_packages).
if in_part 2/2; then
python3 -I -c 'import sys; sys.path.insert(0, "scripts"); import security_replay; print(security_replay.GOLANGCI_CONFIG, end="")' >"$out/golangci.yaml"
for target in windows/amd64 darwin/arm64 darwin/amd64; do
  packages=$(python3 -I -c 'import os, sys; sys.path.insert(0, "scripts"); import security_replay as r
print(" ".join(r.platform_packages(r.Runner(r.ROOT, dict(os.environ), r.Cancellation(), "allow"), *sys.argv[1].split("/"))))' "$target")
  # shellcheck disable=SC2086 # package directories that go list described
  GOOS=${target%/*} GOARCH=${target#*/} "$tools/govulncheck" ./...
  # shellcheck disable=SC2086
  GOOS=${target%/*} GOARCH=${target#*/} "$tools/gosec" -quiet -severity medium -confidence medium $packages
  # shellcheck disable=SC2086
  GOOS=${target%/*} GOARCH=${target#*/} "$tools/golangci" run -c "$out/golangci.yaml" $packages
done
fi
if ! in_part 1/2; then
  echo "security scan part $part passed"
  exit 0
fi
# The same rules over every package: gosec type-checks from file lists that
# go/packages splits, so the large packages are only partly analysed by it.
# golangci-lint loads by package; its config is the replay's.
python3 -I -c 'import sys; sys.path.insert(0, "scripts"); import security_replay; print(security_replay.GOLANGCI_CONFIG, end="")' >"$out/golangci.yaml"
"$tools/golangci" run -c "$out/golangci.yaml" ./...
# Dead code fails the gate: the same check every gate mode runs, with
# its accepted findings (scripts/dead-code-allow.txt) and the test-support
# packages it skips (scripts/test-support-packages.txt).
SECURITY_TOOLS="$tools" scripts/dead-code.sh
# The documentation site is built here, so its dependencies are audited here.
python3 scripts/npm_audit.py web docs-site
python3 scripts/security_secrets.py --tool "$tools/gitleaks"
"$tools/trivy" fs --quiet --scanners vuln --severity HIGH,CRITICAL --exit-code 1 \
  --skip-dirs web/node_modules --skip-dirs docs-site/node_modules --skip-dirs docs-site/dist --skip-dirs docs-site/dist-hosted --skip-dirs site/landing/node_modules --skip-dirs site/landing/dist --skip-dirs site/dist --skip-dirs site/build .
# Misconfiguration in the deploy files Trivy has checks for (Dockerfile,
# Kubernetes manifests, the Helm chart; none exist for Compose); accepted
# findings are listed with their reason in
# .trivyignore.yaml. The skipped directories are the replay's
# (security_replay.live_config_skips): the dependencies and outputs, and
# test-results/, where a previous run rendered the chart below, so a rerun
# does not scan that copy under the wrong paths; and the validation and
# benchmark tooling, which never ships (CONFIG_TOOLING_EXCLUDED, with
# reasons).
config_skips=$(python3 -I -c 'import sys; sys.path.insert(0, "scripts"); import security_replay; print(" ".join(security_replay.live_config_skips()))')
# shellcheck disable=SC2086 # exact directory names, validated by the replay
"$tools/trivy" config --quiet --severity MEDIUM,HIGH,CRITICAL --exit-code 1 --ignorefile .trivyignore.yaml \
  $config_skips .
# The chart again with every opt-in template: helm renders it, hooks
# included (Trivy's own Helm renderer drops them), and Trivy scans the output
# under the chart's own paths, so .trivyignore.yaml applies unchanged. The
# profiles are the replay's, and together they must render every template.
profiles=$(python3 -I -c 'import sys; sys.path.insert(0, "scripts"); import security_replay; print(" ".join(security_replay.HELM_PROFILES))')
rendered_dirs=
for profile in $profiles; do
  rendered="$out/helm-$(basename "$profile" .yaml)"
  rm -rf "$rendered"
  mkdir -p "$rendered/deploy/helm"
  helm template gateway deploy/helm/gateway --namespace m7gtw \
    --values "$profile" --output-dir "$rendered/deploy/helm" >/dev/null
  "$tools/trivy" config --quiet --severity MEDIUM,HIGH,CRITICAL --exit-code 1 --ignorefile .trivyignore.yaml "$rendered"
  rendered_dirs="$rendered_dirs $rendered"
done
# shellcheck disable=SC2086 # the directories written just above
python3 -I -c 'import sys; sys.path.insert(0, "scripts"); import security_replay
never = security_replay.unrendered_templates(".", sys.argv[1:])
sys.exit("no opt-in Helm profile renders: " + ", ".join(never) if never else 0)' $rendered_dirs
# Compose has no Trivy checks: the project's own rules.
python3 scripts/check-compose.py
SECURITY_TOOLS="$tools" python3 scripts/check-workflows.py --tools "$tools"
"$tools/syft" scan dir:. --quiet \
  --exclude ./web/node_modules --exclude ./docs-site/node_modules --exclude ./docs-site/dist --exclude ./docs-site/dist-hosted --exclude ./site/landing/node_modules --exclude ./site/landing/dist --exclude ./site/dist --exclude ./site/build --exclude ./test-results \
  -o "cyclonedx-json=$out/sbom-source.cdx.json"
GO111MODULE=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS= go run scripts/check-licenses/main.go "$out/sbom-source.cdx.json"
if [ "${1:-}" = image ]; then
  "$tools/trivy" image --quiet --scanners vuln --severity HIGH,CRITICAL --exit-code 1 "$2"
  "$tools/syft" scan "$2" --quiet -o "cyclonedx-json=$out/sbom-image.cdx.json"
fi
echo "security scan passed; SBOM in $out"
