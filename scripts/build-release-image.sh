#!/bin/sh
# Build the release image for linux/amd64 and linux/arm64 into an OCI archive
# and split it per platform. Nothing is pushed: the tag workflow scans
# the per-platform archives and then pushes the same blobs.
# usage: scripts/build-release-image.sh OUT_DIR [SOURCE_URL]
#
# RELEASE_VERSION is the release's version (release/next-version's), which
# the image's binary reports; unset, the NPX package's (rehearsals).
#
# RELEASE_TRUST_KEYS names the vendor's public licence keys for an official
# build: the tree must be clean first, then the file is placed for the build
# and restored after, so the image still records an unmodified commit.
#
# No emulation: both Dockerfile build stages run on the builder's platform
# and Go cross-compiles the binary; the final stage only copies files.
# Needs a docker-container buildx builder (BUILDX_BUILDER), because the
# default docker driver cannot export a multi-platform OCI archive.
# RELEASE_IMAGE_PLATFORM selects one native candidate leg. The default
# remains the tag workflow's multi-platform build.
# SOURCE_DATE_EPOCH (the commit time) fixes the image timestamps, so a rebuild
# of the same commit with the same builder gives the same digests.
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then echo 'usage: scripts/build-release-image.sh OUT_DIR [SOURCE_URL]' >&2; exit 2; fi
out=$1
source_url="${2:-}"
: "${BUILDX_BUILDER:?set BUILDX_BUILDER to a docker-container buildx builder}"
revision=$(git rev-parse HEAD)
status=$(git status --porcelain --untracked-files=all)
if [ -n "$status" ]; then
  # Only a local rehearsal may build a modified tree; the image says so.
  if [ "${RELEASE_IMAGE_ALLOW_MODIFIED:-}" != 1 ]; then
    echo 'the working tree has changes; a release image is built from a clean commit' >&2
    exit 1
  fi
  modified=true
else
  modified=false
fi
if [ -n "${RELEASE_TRUST_KEYS:-}" ]; then
  [ -f "$RELEASE_TRUST_KEYS" ] || { echo "RELEASE_TRUST_KEYS: $RELEASE_TRUST_KEYS not found" >&2; exit 1; }
  cp "$RELEASE_TRUST_KEYS" internal/license/trust-keys.json
  trap 'git checkout -- internal/license/trust-keys.json' EXIT
fi
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct HEAD)
export SOURCE_DATE_EPOCH
mkdir -p "$out"
platform=${RELEASE_IMAGE_PLATFORM:-linux/amd64,linux/arm64}
case "$platform" in linux/amd64 | linux/arm64 | linux/amd64,linux/arm64) ;; *) echo 'unsupported release platform' >&2; exit 2 ;; esac
set -- --builder "$BUILDX_BUILDER" --platform "$platform" \
  --provenance=false --sbom=false \
  --build-arg "GATEWAY_VERSION=${RELEASE_VERSION:-}" \
  --build-arg "GATEWAY_REVISION=$revision" --build-arg "GATEWAY_MODIFIED=$modified" \
  --output "type=oci,dest=$out/image.oci.tar,rewrite-timestamp=true"
# The source label links a new GHCR package to its repository before the
# first push, so the package takes the repository's access list.
if [ -n "$source_url" ]; then set -- "$@" --label "org.opencontainers.image.source=$source_url"; fi
docker buildx build "$@" .
case "$platform" in
  linux/amd64,linux/arm64) python3 scripts/release-image.py split "$out/image.oci.tar" "$out" ;;
  *) python3 scripts/release-image.py platform "$out/image.oci.tar" "$platform" "$out/linux-${platform#linux/}.oci.tar" ;;
esac
