#!/bin/sh
# Sign the pushed release index and attest its SBOMs. The publish job
# runs it only when the repository is public (a private repository signs nothing),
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
# workflow at this tag, refs/tags/v<VERSION>) is required, and every signature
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
private_inputs=$(mktemp -d)
signing_config=$private_inputs/signing-config.json
# The trap keeps the script's own status (see scripts/sign-release-assets.sh).
cleanup() {
  status=$?
  rm -rf "$private_inputs"
  exit "$status"
}
trap cleanup EXIT
case "$repository" in
  ghcr.io/*)
    if [ -n "${COSIGN_KEY:-}" ]; then echo "a release on ghcr.io is signed keyless; unset COSIGN_KEY" >&2; exit 2; fi
    : "${CERTIFICATE_IDENTITY:?set CERTIFICATE_IDENTITY to the workflow identity at this tag}"
    # The identity names this exact tag: a signature made for another
    # version, a branch or a fork does not verify.
    case "$CERTIFICATE_IDENTITY" in
      https://github.com/*/.github/workflows/release.yml@refs/tags/v"$version") ;;
      *) echo "CERTIFICATE_IDENTITY must be the release workflow at refs/tags/v$version" >&2; exit 2 ;;
    esac
    if [ -n "${GITHUB_REPOSITORY:-}" ] && [ "$CERTIFICATE_IDENTITY" != "https://github.com/$GITHUB_REPOSITORY/.github/workflows/release.yml@refs/tags/v$version" ]; then
      echo "CERTIFICATE_IDENTITY must identify the release repository" >&2; exit 2
    fi
    # Written once every input is checked, so a refusal reaches no service.
    keyless=1
    set -- --yes --signing-config "$signing_config"
    verify_with() { cosign "$@" --certificate-identity "$CERTIFICATE_IDENTITY" --certificate-oidc-issuer "$issuer"; }
    ;;
  localhost:*/*)
    : "${COSIGN_KEY:?set COSIGN_KEY to the rehearsal private key}"
    : "${COSIGN_PUBLIC_KEY:?set COSIGN_PUBLIC_KEY to the rehearsal public key}"
    # The rehearsal never writes to the public transparency log: a signing
    # configuration with no service at all. It keeps cosign's default
    # format (Sigstore bundles), the one the keyless release writes.
    set -- --yes --key "$COSIGN_KEY" --signing-config "$signing_config"
    verify_with() { cosign "$@" --key "$COSIGN_PUBLIC_KEY" --insecure-ignore-tlog=true; }
    ;;
  *) echo "the release image is signed on ghcr.io (or a localhost rehearsal registry)" >&2; exit 2 ;;
esac
digests=$(go run ./scripts/release-image signing-inputs "$dir" "$sboms" "$private_inputs" \
  "${SBOM_AMD64_SHA256:-}" "${SBOM_ARM64_SHA256:-}")
read -r index amd64 arm64 <<EOF
$digests
EOF
if [ -n "${keyless:-}" ] && [ "${GITHUB_ACTIONS:-}" = true ] && [ -z "${INDEX_DIGEST:-}" ]; then
  echo "missing approved INDEX_DIGEST" >&2; exit 1
fi
if [ -n "${INDEX_DIGEST:-}" ] && [ "$index" != "$INDEX_DIGEST" ]; then
  echo "image index differs from the approved INDEX_DIGEST" >&2; exit 1
fi
platform_digest() {
  case "$1" in amd64) printf '%s\n' "$amd64";; arm64) printf '%s\n' "$arm64";; *) return 2;; esac
}
# By digest, never by tag: the tag can move, the digest cannot. --recursive
# also signs each platform manifest, for clients and admission policies that
# resolve a platform digest. The annotations bind the version and the commit
# into the signed payload, so an older signed image under a moved tag fails a
# verification that asks for this version.
if [ -n "${keyless:-}" ]; then
  keyless_signing_config "$signing_config"
else
  cosign signing-config create --out "$signing_config" >/dev/null
fi
with_retries cosign sign "$@" --recursive \
  -a "org.opencontainers.image.version=$version" \
  -a "org.opencontainers.image.revision=$revision" \
  "$repository@$index"
for arch in amd64 arm64; do
  with_retries cosign attest "$@" --type cyclonedx --predicate "$private_inputs/sbom-linux-$arch.cdx.json" \
    "$repository@$(platform_digest "$arch")"
done
# Verified as an operator verifies it (https://m7gtw.com/docs/operate/operations/, "Verifying a
# release image"): the index and each platform manifest carry the version
# and commit annotations, and each platform has its CycloneDX attestation.
for ref in "$repository@$index" "$repository@$amd64" "$repository@$arm64"; do
  verify_with verify -a "org.opencontainers.image.version=$version" \
    -a "org.opencontainers.image.revision=$revision" "$ref" >/dev/null
done
for arch in amd64 arm64; do
  verify_with verify-attestation --type cyclonedx "$repository@$(platform_digest "$arch")" >/dev/null
done
echo "signed $repository@$index ($version, $revision) and attested both platform SBOMs"
