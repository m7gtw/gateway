#!/bin/sh
# Build the gateway image, stating the source commit the Docker context cannot see.
# usage: scripts/build-image.sh [tag] [platform]   (default gateway:local, the host platform)
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -gt 2 ]; then echo 'usage: scripts/build-image.sh [tag] [platform]' >&2; exit 2; fi
tag="${1:-gateway:local}"
platform="${2:-}"
revision=$(git rev-parse HEAD)
# The same scope as the Go toolchain's stamp for a native build: the whole Git
# working tree, untracked files included, ignored files not. A failing status
# stops the build instead of reading as clean.
status=$(git status --porcelain --untracked-files=all)
if [ -z "$status" ]; then modified=false; else modified=true; fi
set -- --build-arg "GATEWAY_REVISION=$revision" --build-arg "GATEWAY_MODIFIED=$modified" -t "$tag"
if [ -n "$platform" ]; then set -- "$@" --platform "$platform"; fi
docker build "$@" .
