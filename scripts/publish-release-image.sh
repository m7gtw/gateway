#!/bin/sh
# Push the scanned release image to its registry, refusing anything that would
# publish a different digest or a public package.
# usage: scripts/publish-release-image.sh IMAGE_DIR REPOSITORY VERSION INDEX_DIGEST
#   IMAGE_DIR     the output of scripts/build-release-image.sh (image.json and
#                 image.oci.tar), as the image job scanned it
#   REPOSITORY    e.g. ghcr.io/<owner>/gateway; a localhost:<port>/<name>
#                 registry is accepted for a local rehearsal (plain HTTP)
#   VERSION       the tag without the leading v, checked by release-image.py
#   INDEX_DIGEST  the index digest the image job reported
# Needs crane on PATH and registry credentials in the Docker config.
# REPOSITORY_VISIBILITY (ghcr.io only) is private or public, the repository's
# visibility as the workflow's switch read it (the push event and the live API
# must both say public): private keeps the package-privacy guard,
# public expects and allows a public package. Anything else stops.
# Prints the pushed index digest on the last line.
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -ne 4 ]; then echo 'usage: scripts/publish-release-image.sh IMAGE_DIR REPOSITORY VERSION INDEX_DIGEST' >&2; exit 2; fi
dir=$1 repository=$2 version=$3 expected=$4
case "$version" in *[!0-9A-Za-z.-]* | "") echo "invalid version" >&2; exit 2 ;; esac
case "$expected" in sha256:*) ;; *) echo "invalid index digest" >&2; exit 2 ;; esac
insecure=
case "$repository" in
  ghcr.io/*) ;;
  localhost:*/*) insecure=--insecure ;;
  *) echo "the release image goes to ghcr.io (or a localhost rehearsal registry)" >&2; exit 2 ;;
esac
# Stop before reading anything when the visibility is not known.
case "$repository" in
  ghcr.io/*)
    case "${REPOSITORY_VISIBILITY:-}" in
      private | public) ;;
      *) echo "set REPOSITORY_VISIBILITY to private or public (the repository's visibility)" >&2; exit 2 ;;
    esac
    ;;
esac
field() { python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$dir/image.json" "$1"; }
sha256() { python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"; }
# The archive is the one the image job scanned: same file, same index. The
# expected digest is the image job's output, not a file of the artifact, and
# the archive's own index must carry it (every blob checked) before any push.
if [ "$(field index_digest)" != "$expected" ]; then echo "image.json names another index than the image job" >&2; exit 1; fi
if [ "$(sha256 "$dir/image.oci.tar")" != "$(field archive_sha256)" ]; then echo "image.oci.tar differs from the scanned archive" >&2; exit 1; fi
python3 scripts/release-image.py verify "$dir/image.oci.tar" "$expected" --record "$dir/image.json"
registry=${repository%%/*}
path=${repository#*/}
private_check() {
  # While the repository is private, a public package is never pushed to:
  # making a GHCR package public cannot be undone, and a new version would be
  # public at once. Once the repository is public its package is meant to be
  # public too (the owner makes it so with the first public release), so the
  # guard no longer applies.
  if [ "$registry" = ghcr.io ] && [ "$REPOSITORY_VISIBILITY" = private ]; then
    python3 scripts/release-image.py private --registry "$registry" --repository "$path"
  fi
}
private_check
ref="$repository:$version"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# A version is published once. A rerun of the same build may find its own
# digest there; anything else stops.
# shellcheck disable=SC2086 # $insecure is empty or one flag
if existing=$(crane digest $insecure "$ref" 2>"$work/digest.err"); then
  if [ "$existing" != "$expected" ]; then
    echo "$ref already exists with $existing; versions are immutable" >&2
    exit 1
  fi
  echo "$ref already holds $expected; nothing to push"
else
  # Only the registry's own "unknown" codes on crane's final error line mean
  # absent; a denial, a rate limit or a network error is not proof.
  if ! grep -Eq '^Error: GET [^ ]+: (MANIFEST_UNKNOWN|NAME_UNKNOWN): ' "$work/digest.err"; then
    echo "cannot tell whether $ref exists; refusing to push" >&2
    exit 1
  fi
  layout="$work/layout"
  mkdir "$layout"
  tar -xf "$dir/image.oci.tar" -C "$layout"
  # Without --index, crane pushes the layout's single entry: the image index
  # buildx wrote, with its digest unchanged.
  # shellcheck disable=SC2086
  pushed=$(crane push $insecure "$layout" "$ref")
  if [ "${pushed##*@}" != "$expected" ]; then
    echo "pushed ${pushed##*@}, expected $expected" >&2
    exit 1
  fi
fi
# shellcheck disable=SC2086
have=$(crane digest $insecure "$ref")
if [ "$have" != "$expected" ]; then echo "$ref resolves to $have, expected $expected" >&2; exit 1; fi
# Delivery adds the v-prefixed tag while the Helm chart and existing
# installation channels continue to use the numeric tag.
if [ "${RELEASE_IMAGE_V_TAG:-0}" = 1 ]; then
  alias="$repository:v$version"
  if alias_digest=$(crane digest "$alias" 2>"$work/alias.err"); then
    if [ "$alias_digest" != "$expected" ]; then
      echo "$alias already exists with $alias_digest; versions are immutable" >&2
      exit 1
    fi
  elif grep -Eq '^Error: GET [^ ]+: (MANIFEST_UNKNOWN|NAME_UNKNOWN): ' "$work/alias.err"; then
    crane tag "$repository@$expected" "v$version"
    [ "$(crane digest "$alias")" = "$expected" ] || { echo "$alias does not resolve to $expected" >&2; exit 1; }
  else
    echo "cannot tell whether $alias exists; refusing to tag" >&2
    exit 1
  fi
fi
private_check
echo "$expected"
