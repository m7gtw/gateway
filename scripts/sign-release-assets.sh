#!/bin/sh
# Sign the files a release attaches to its page: each of the six archives and
# SHA256SUMS, which lists them with the OpenAPI document and the SBOM. One
# Sigstore bundle per signed file, <file>.sigstore.json, next to it. The
# publish job runs it for public releases,
# after scripts/release_assets.py has checked every file
# against the digest the build job recorded.
# usage: scripts/sign-release-assets.sh MODE ASSETS_DIR VERSION SUMS_SHA256
#   MODE        keyless, in the release workflow: signed with the job's OIDC
#               token (Fulcio certifies the workflow's identity, Rekor v2
#               logs the signature, each write retried:
#               scripts/release-signing.sh). CERTIFICATE_IDENTITY must name
#               deliver.yml on main. A key is refused, so a published
#               file has one kind of signature only.
#               rehearsal, on a developer's machine: signed with COSIGN_KEY
#               and verified with COSIGN_PUBLIC_KEY (a throw-away pair,
#               COSIGN_PASSWORD in the environment), without the transparency
#               log: nothing leaves the machine.
#   ASSETS_DIR  the final assets (scripts/release_assets.py finalize)
#   VERSION     the version without the leading v
#   SUMS_SHA256 the SHA-256 of the final SHA256SUMS, as finalize printed it:
#               a directory that changed since then is refused before any
#               signature is made, so nothing else enters the public log
# Every signature is verified, as a reader verifies it, before the script
# succeeds. A file that already has a bundle that verifies is not signed
# again; a bundle that does not verify fails. Needs cosign on PATH
# (scripts/ci-tools.lock.json).
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -ne 4 ]; then echo 'usage: scripts/sign-release-assets.sh keyless|rehearsal ASSETS_DIR VERSION SUMS_SHA256' >&2; exit 2; fi
mode=$1 dir=$2 version=$3 sums=$4
if ! printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[1-9][0-9]*)?$'; then echo "invalid version" >&2; exit 2; fi
issuer=https://token.actions.githubusercontent.com
. scripts/release-signing.sh
signing_config=
# The trap keeps the script's own status: with bash 3.2 as sh, a trap that
# ends in a successful command turns a failed parameter check into exit 0.
cleanup() {
  status=$?
  if [ -n "$signing_config" ]; then rm -f "$signing_config"; fi
  exit "$status"
}
trap cleanup EXIT
need() {
  eval "value=\${$1:-}"
  if [ -z "$value" ]; then echo "set $1 to $2" >&2; exit 2; fi
}
case "$mode" in
  keyless)
    if [ -n "${COSIGN_KEY:-}" ]; then echo "a release is signed keyless; unset COSIGN_KEY" >&2; exit 2; fi
    need CERTIFICATE_IDENTITY 'the delivery workflow identity'
    # The bundle verifies against this exact workflow identity and file.
    case "$CERTIFICATE_IDENTITY" in
      https://github.com/*/.github/workflows/deliver.yml@refs/heads/main) ;;
      *) echo "CERTIFICATE_IDENTITY must be deliver.yml on main" >&2; exit 2 ;;
    esac
    # Written once every input is checked, so a refusal reaches no service.
    signing_config=$(mktemp)
    keyless=1
    set -- --yes --signing-config "$signing_config"
    verify_blob() { cosign verify-blob --certificate-identity "$CERTIFICATE_IDENTITY" --certificate-oidc-issuer "$issuer" "$@"; }
    ;;
  rehearsal)
    need COSIGN_KEY 'the rehearsal private key'
    need COSIGN_PUBLIC_KEY 'the rehearsal public key'
    # A signing configuration with no service at all: the rehearsal never
    # writes to the public transparency log. It keeps cosign's default
    # format (Sigstore bundles), the one the keyless release writes.
    signing_config=$(mktemp)
    cosign signing-config create --out "$signing_config" >/dev/null
    set -- --yes --key "$COSIGN_KEY" --signing-config "$signing_config"
    verify_blob() { cosign verify-blob --key "$COSIGN_PUBLIC_KEY" --insecure-ignore-tlog=true "$@"; }
    ;;
  *) echo 'the mode is keyless or rehearsal' >&2; exit 2 ;;
esac
# Exactly the release's files, each matching SHA256SUMS, the SBOM included,
# and SHA256SUMS the one finalize wrote.
python3 -I scripts/release_assets.py verify --assets "$dir" --version "$version" --sums-sha256 "$sums" --final
names=$(python3 -I scripts/release_assets.py signed --version "$version")
configured=
signed=0 kept=0 pids= unsigned=
# Every signature already there is checked before any signing starts.
for name in $names; do
  bundle="$dir/$name.sigstore.json"
  if [ -e "$bundle" ]; then
    verify_blob --bundle "$bundle" "$dir/$name" >/dev/null 2>&1 || { echo "$name has a signature that does not verify" >&2; exit 1; }
    kept=$((kept + 1))
  else
    unsigned="$unsigned $name"
  fi
done
for name in $unsigned; do
  # Only when a file needs a signature: a second run reaches no service.
  if [ -n "${keyless:-}" ] && [ -z "$configured" ]; then keyless_signing_config "$signing_config"; configured=1; fi
  # Each file's bundle is its own: the files are signed at once, and any
  # failure fails the script once every signing has ended.
  with_retries cosign sign-blob "$@" --bundle "$dir/$name.sigstore.json" "$dir/$name" >/dev/null &
  pids="$pids $!"
  signed=$((signed + 1))
done
failed=0
for pid in $pids; do wait "$pid" || { status=$?; [ "$failed" != 0 ] || failed=$status; }; done
if [ "$failed" != 0 ]; then echo "a release file could not be signed" >&2; exit "$failed"; fi
# Verified as a reader verifies a download (https://m7gtw.com/docs/start/install-binary/).
last=
for name in $names; do
  verify_blob --bundle "$dir/$name.sigstore.json" "$dir/$name" >/dev/null 2>&1 || { echo "the signature of $name does not verify" >&2; exit 1; }
  last=$name
done
# The inverse control: a signature never verifies another file.
other=$(python3 -I scripts/release_assets.py openapi --version "$version")
if verify_blob --bundle "$dir/$last.sigstore.json" "$dir/$other" >/dev/null 2>&1; then
  echo "a signature verified a file it was not made for" >&2
  exit 1
fi
echo "release assets of $version: $signed signed, $kept already signed, all verified"
