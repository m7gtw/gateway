#!/bin/sh
# Sign the pushed release index and attest its SBOMs. The publish job
# runs it for public releases,
# after scripts/publish-release-image.sh has checked the pushed digest, so
# only that verified digest is ever signed.
# usage: scripts/sign-release-image.sh IMAGE_DIR REPOSITORY VERSION REVISION SBOM_DIR
#   IMAGE_DIR   the output of scripts/build-release-image.sh (image.json)
#   REPOSITORY  ghcr.io/<owner>/gateway, or localhost:<port>/<name> for the
#               local rehearsal (scripts/rehearse-release-signing.sh)
#   VERSION     the version without the leading v
#   REVISION    the full commit the image was built from
#   SBOM_DIR    sbom-linux-amd64.cdx.json and sbom-linux-arm64.cdx.json, the
#               CycloneDX SBOMs the scan jobs wrote
# SBOM_AMD64_SHA256 and SBOM_ARM64_SHA256 are required: the SHA-256 each scan
# job stated for its SBOM (a job output in the release workflow). A file that
# differs is refused before anything is signed or attested.
# ghcr.io is signed keyless, with the job's OIDC token: Fulcio certifies the
# workflow's identity and Rekor v2 logs the signature, each write retried
# (scripts/release-signing.sh). CERTIFICATE_IDENTITY (the
# delivery workflow on main) is required, and every signature
# and attestation is verified with it before the script succeeds.
# localhost is signed with COSIGN_KEY and verified with COSIGN_PUBLIC_KEY (a
# throw-away pair, COSIGN_PASSWORD in the environment), without the
# transparency log: nothing leaves the machine. A key is refused for ghcr.io,
# so the published image has one kind of signature only.
# Needs cosign on PATH (scripts/ci-tools.lock.json) and registry credentials
# in the Docker config.
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -ne 5 ]; then echo 'usage: scripts/sign-release-image.sh IMAGE_DIR REPOSITORY VERSION REVISION SBOM_DIR' >&2; exit 2; fi
dir=$1 repository=$2 version=$3 revision=$4 sboms=$5
if ! printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[1-9][0-9]*)?$'; then echo "invalid version" >&2; exit 2; fi
if ! printf '%s' "$revision" | grep -Eq '^[0-9a-f]{40}$'; then echo "invalid revision: a full commit" >&2; exit 2; fi
issuer=https://token.actions.githubusercontent.com
. scripts/release-signing.sh
signing_config=
# The trap keeps the script's own status (see scripts/sign-release-assets.sh).
cleanup() {
  status=$?
  if [ -n "$signing_config" ]; then rm -f "$signing_config"; fi
  exit "$status"
}
trap cleanup EXIT
case "$repository" in
  ghcr.io/*)
    if [ -n "${COSIGN_KEY:-}" ]; then echo "a release on ghcr.io is signed keyless; unset COSIGN_KEY" >&2; exit 2; fi
    if [ -z "${CERTIFICATE_IDENTITY:-}" ]; then echo "set CERTIFICATE_IDENTITY to the delivery workflow identity" >&2; exit 2; fi
    # Verify the exact identity, version and source revision.
    case "$CERTIFICATE_IDENTITY" in
      https://github.com/*/.github/workflows/deliver.yml@refs/heads/main) ;;
      *) echo "CERTIFICATE_IDENTITY must be deliver.yml on main" >&2; exit 2 ;;
    esac
    # Written once every input is checked, so a refusal reaches no service.
    signing_config=$(mktemp)
    keyless=1
    set -- --yes --signing-config "$signing_config"
    verify_with() { cosign "$@" --certificate-identity "$CERTIFICATE_IDENTITY" --certificate-oidc-issuer "$issuer"; }
    ;;
  localhost:*/*)
    if [ -z "${COSIGN_KEY:-}" ]; then echo "set COSIGN_KEY to the rehearsal private key" >&2; exit 2; fi
    if [ -z "${COSIGN_PUBLIC_KEY:-}" ]; then echo "set COSIGN_PUBLIC_KEY to the rehearsal public key" >&2; exit 2; fi
    # The rehearsal never writes to the public transparency log: a signing
    # configuration with no service at all. It keeps cosign's default
    # format (Sigstore bundles), the one the keyless release writes.
    signing_config=$(mktemp)
    cosign signing-config create --out "$signing_config" >/dev/null
    set -- --yes --key "$COSIGN_KEY" --signing-config "$signing_config"
    verify_with() { cosign "$@" --key "$COSIGN_PUBLIC_KEY" --insecure-ignore-tlog=true; }
    ;;
  *) echo "the release image is signed on ghcr.io (or a localhost rehearsal registry)" >&2; exit 2 ;;
esac
field() { python3 -I -c 'import json, sys; d = json.load(open(sys.argv[1])); print(d["index_digest"] if sys.argv[2] == "index" else d["platforms"][sys.argv[2]]["manifest_digest"])' "$dir/image.json" "$1"; }
index=$(field index)
case "$index" in sha256:*) ;; *) echo "image.json has no index digest" >&2; exit 1 ;; esac
for arch in amd64 arm64; do
  [ -s "$sboms/sbom-linux-$arch.cdx.json" ] || { echo "missing $sboms/sbom-linux-$arch.cdx.json" >&2; exit 1; }
  case "$arch" in amd64) name=SBOM_AMD64_SHA256 stated=${SBOM_AMD64_SHA256:-} ;; *) name=SBOM_ARM64_SHA256 stated=${SBOM_ARM64_SHA256:-} ;; esac
  if [ -z "$stated" ]; then echo "set $name to the SHA-256 the scan job stated for sbom-linux-$arch.cdx.json" >&2; exit 2; fi
  found=$(python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$sboms/sbom-linux-$arch.cdx.json")
  if [ "$found" != "$stated" ]; then echo "sbom-linux-$arch.cdx.json differs from the digest its scan job stated" >&2; exit 1; fi
done
# By digest, never by tag: the tag can move, the digest cannot. --recursive
# also signs each platform manifest, for clients and admission policies that
# resolve a platform digest. The annotations bind the version and the commit
# into the signed payload, so an older signed image under a moved tag fails a
# verification that asks for this version.
if [ -n "${keyless:-}" ]; then keyless_signing_config "$signing_config"; fi
# The signature first and alone: --recursive also writes to each platform
# manifest's tag index, which GHCR (no referrers API) updates by read and
# write, so a concurrent attestation there could drop an entry; and nothing
# is attested without a signature. The two attestations then run at once,
# each on its own platform digest, and any failure fails the script once
# both have ended.
with_retries cosign sign "$@" --recursive \
  -a "org.opencontainers.image.version=$version" \
  -a "org.opencontainers.image.revision=$revision" \
  "$repository@$index"
pids=
for arch in amd64 arm64; do
  with_retries cosign attest "$@" --type cyclonedx --predicate "$sboms/sbom-linux-$arch.cdx.json" \
    "$repository@$(field "linux/$arch")" &
  pids="$pids $!"
done
failed=0
for pid in $pids; do wait "$pid" || { status=$?; [ "$failed" != 0 ] || failed=$status; }; done
if [ "$failed" != 0 ]; then echo "signing or attesting $repository@$index failed" >&2; exit "$failed"; fi
# Verified as an operator verifies it (https://m7gtw.com/docs/operate/operations/, "Verifying a
# release image"): the index and each platform manifest carry the version
# and commit annotations, and each platform has its CycloneDX attestation.
for ref in "$repository@$index" "$repository@$(field linux/amd64)" "$repository@$(field linux/arm64)"; do
  verify_with verify -a "org.opencontainers.image.version=$version" \
    -a "org.opencontainers.image.revision=$revision" "$ref" >/dev/null
done
for arch in amd64 arm64; do
  verify_with verify-attestation --type cyclonedx "$repository@$(field "linux/$arch")" >/dev/null
done
echo "signed $repository@$index ($version, $revision) and attested both platform SBOMs"
